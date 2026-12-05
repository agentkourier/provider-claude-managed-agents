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
	"github.com/crossplane/upjet/v2/pkg/terraform"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// WithSecretRefCheck returns a terraform.SetupFn that runs setup and then
// refuses a managed resource that is not being deleted when a Secret one of
// its ...SecretRef fields names does not exist, or lacks the key it names.
//
// Upjet reads a missing Secret, or a missing key, as an empty string and sends
// that to the API, so that a resource whose Secret went first can still be
// deleted. Upjet calls the setup function from Connect, before it reads any
// Secret value and before Observe, Create, Update or Delete, so an error here
// fails the reconcile with Synced=False and no API call; that stops Observe as
// well as Create and Update until the Secret is back. A resource being deleted
// is not checked, so a deleted Secret never blocks removing it.
//
// Only a missing Secret or key is refused: a key that is present but empty is
// sent as the empty string it holds.
func WithSecretRefCheck(setup terraform.SetupFn) terraform.SetupFn {
	return func(ctx context.Context, c client.Client, mg resource.Managed) (terraform.Setup, error) {
		ts, err := setup(ctx, c, mg)
		if err != nil {
			return terraform.Setup{}, err
		}
		if err := checkSecretRefs(ctx, c, mg); err != nil {
			return terraform.Setup{}, err
		}
		return ts, nil
	}
}

// secretRef is a Secret, and optionally one of its keys, that a field of a
// managed resource names.
type secretRef struct {
	field string // the field path, such as spec.forProvider.auth.staticBearer.tokenWoSecretRef
	name  string
	key   string // empty when the reference takes the whole Secret
	whole bool
}

// checkSecretRefs returns an error naming every reference whose Secret or key
// is missing. Its messages name fields, Secrets and keys, never values.
func checkSecretRefs(ctx context.Context, c client.Reader, mg resource.Managed) error {
	if meta.WasDeleted(mg) {
		return nil
	}
	tr, ok := mg.(ujresource.Terraformed)
	if !ok {
		return nil
	}
	refs, err := secretRefs(tr)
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

// secretRefs lists the Secret references tr's spec declares, found the way
// Upjet's resource.GetSensitiveParameters finds them: through the generated
// connection details mapping (one entry for each argument upstream marks
// sensitive), in spec.initProvider and spec.forProvider, with wildcards
// expanded. A reference the spec leaves out is not listed.
func secretRefs(tr ujresource.Terraformed) ([]secretRef, error) {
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

	var refs []secretRef
	for _, jp := range jsonPaths {
		var paths []string
		switch {
		case strings.HasPrefix(jp, "spec.forProvider.") || strings.HasPrefix(jp, "spec.initProvider."):
			_, rest, _ := strings.Cut(strings.TrimPrefix(jp, "spec."), ".")
			paths = []string{"spec.initProvider." + rest, "spec.forProvider." + rest}
		case strings.HasPrefix(jp, "status.atProvider."):
			paths = []string{jp}
		default:
			paths = []string{"spec.initProvider." + jp, "spec.forProvider." + jp}
		}
		for _, p := range paths {
			expanded, err := paved.ExpandWildcards(p)
			if err != nil {
				return nil, fmt.Errorf("cannot expand %s: %w", p, err)
			}
			for _, e := range expanded {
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
