// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	ujresource "github.com/crossplane/upjet/v2/pkg/resource"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// secretRef is a Secret, and optionally one of its keys, that a field of a
// managed resource names.
type secretRef struct {
	field string // the field path, such as spec.forProvider.auth.staticBearer.tokenWoSecretRef
	name  string
	key   string
	whole bool // the reference has no key: it takes the whole Secret
}

// checkSecretRefs returns an error naming every reference whose Secret or key
// is missing. Its messages name fields, Secrets and keys, never values. The
// caller skips a resource being deleted.
func checkSecretRefs(ctx context.Context, c client.Reader, mg resource.Managed) error {
	tr, ok := mg.(ujresource.Terraformed)
	if !ok {
		return nil
	}
	refs, err := secretRefs(tr, created(tr))
	if err != nil {
		return fmt.Errorf("cannot list the Secrets %s/%s references: %w", mg.GetNamespace(), mg.GetName(), err)
	}
	secrets := map[string]*corev1.Secret{}
	var missing []string
	for _, r := range refs {
		s, seen := secrets[r.name]
		if !seen {
			s = &corev1.Secret{}
			err := c.Get(ctx, types.NamespacedName{Namespace: mg.GetNamespace(), Name: r.name}, s)
			switch {
			case kerrors.IsNotFound(err):
				s = nil
			case err != nil:
				return fmt.Errorf("cannot get Secret %q, which %s names: %w", r.name, r.field, err)
			}
			secrets[r.name] = s
		}
		switch {
		case s == nil:
			missing = append(missing, fmt.Sprintf("%s names Secret %q, which does not exist", r.field, r.name))
		case !r.whole:
			if _, ok := s.Data[r.key]; !ok {
				missing = append(missing, fmt.Sprintf("%s names key %q of Secret %q, which has no such key", r.field, r.key, r.name))
			}
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing Secret values for %s/%s; nothing is sent to the API until they exist (a delete still runs): %s",
			mg.GetNamespace(), mg.GetName(), strings.Join(missing, "; "))
	}
	return nil
}

// created reports whether the resource's object has been created or adopted:
// whether it has an external name. With IdentifierFromProvider that is the
// API's ID, which Upjet records once a create has succeeded, or the ID a user
// gave to adopt an object. The crossplane.io/external-create-succeeded
// annotation is not used: the managed reconciler sets it when Create returns,
// and the async connector's Create returns before the create has run, so the
// annotation stays after a create that failed.
//
// This fails closed while a create is in flight: initProvider references are
// still checked until an Observe records the ID. If an initProvider-only
// Secret is deleted in that window, Connect is refused, so no Observe runs to
// record the ID, and the resource stays refused until the Secret is restored
// (a delete still runs). It fails open in one case: an external name, set by a user or left from an object deleted
// out of band, for an object that no longer exists. The resource counts as
// created, Upjet recreates the object, and a missing initProvider-only Secret
// is sent as "". spec.forProvider references are still checked.
func created(mg resource.Managed) bool {
	return meta.GetExternalName(mg) != ""
}

// secretRefs lists the Secret references tr's spec declares, found the way
// Upjet's resource.GetSensitiveParameters finds them: through the generated
// connection details mapping (one entry for each argument upstream marks
// sensitive), in spec.initProvider and spec.forProvider, with wildcards
// expanded. A reference the spec leaves out is not listed.
//
// A reference in spec.initProvider is listed only while the object is not
// created, and only when spec.forProvider has no reference for the same
// attribute: Upjet reads the forProvider one in its place, and once the
// object exists it takes the attributes only initProvider sets from state
// (preserveInitProviderExclusiveParams), so their Secrets are never sent.
func secretRefs(tr ujresource.Terraformed, created bool) ([]secretRef, error) {
	mapping := tr.GetConnectionDetailsMapping()
	if len(mapping) == 0 {
		return nil, nil
	}
	paved, err := fieldpath.PaveObject(tr)
	if err != nil {
		return nil, fmt.Errorf("cannot pave the resource: %w", err)
	}
	jsonPaths := make([]string, 0, len(mapping))
	for _, p := range mapping {
		jsonPaths = append(jsonPaths, p)
	}
	// Sorted, so a message lists the same references in the same order on
	// every reconcile.
	slices.Sort(jsonPaths)

	const initPrefix, forPrefix = "spec.initProvider.", "spec.forProvider."
	var refs []secretRef
	for _, jp := range jsonPaths {
		var paths []string
		switch {
		case strings.HasPrefix(jp, forPrefix) || strings.HasPrefix(jp, initPrefix):
			_, rest, _ := strings.Cut(strings.TrimPrefix(jp, "spec."), ".")
			paths = []string{initPrefix + rest, forPrefix + rest}
		case strings.HasPrefix(jp, "status.atProvider."):
			paths = []string{jp}
		default:
			paths = []string{initPrefix + jp, forPrefix + jp}
		}
		for _, p := range paths {
			isInit := strings.HasPrefix(p, initPrefix)
			if isInit && created {
				continue
			}
			expanded, err := paved.ExpandWildcards(p)
			if err != nil {
				return nil, fmt.Errorf("cannot expand %s: %w", p, err)
			}
			for _, e := range expanded {
				if isInit {
					v, err := paved.GetValue(forPrefix + strings.TrimPrefix(e, initPrefix))
					if err == nil && v != nil {
						continue
					}
				}
				v, err := paved.GetValue(e)
				if err != nil {
					return nil, fmt.Errorf("cannot read %s: %w", e, err)
				}
				refs = append(refs, selectorRefs(e, v)...)
			}
		}
	}
	return refs, nil
}

// selectorRefs reads the Secret references in v, the value at field: a
// selector (name and key), a reference to a whole Secret (name only), or a
// list of selectors.
func selectorRefs(field string, v any) []secretRef {
	switch t := v.(type) {
	case map[string]any:
		name, _ := t["name"].(string)
		// Upjet takes a reference with a key field, even an empty one, as
		// a key of the Secret, and one without as the whole Secret.
		key, hasKey := t["key"]
		if !hasKey {
			return []secretRef{{field: field, name: name, whole: true}}
		}
		k, _ := key.(string)
		return []secretRef{{field: field, name: name, key: k}}
	case []any:
		var out []secretRef
		for i, e := range t {
			out = append(out, selectorRefs(fmt.Sprintf("%s[%d]", field, i), e)...)
		}
		return out
	}
	return nil
}
