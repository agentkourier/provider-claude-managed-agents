// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Package lateinit makes late-init keep what the external object holds, or
// refuse before anything is written.
//
// Upjet's Observe plans the change from the spec it was given, then
// late-initializes that spec from the observed state, and reports the plan's
// diff. crossplane-runtime persists the late-initialized spec only when Observe
// says it changed, and then, when the observation is not up to date, calls
// Update, which applies the plan made before late-init. Four things go wrong,
// on adoption above all:
//
//   - The plan made before late-init has null for an optional attribute that
//     is not computed (an Agent's multiagent, say), so Update clears what the
//     object holds: an enabled advisor comes back disabled, or gone.
//   - Late-init allocates a parent object before it fills its fields, and does
//     not count the parent as a change when every field is skipped, so the
//     parent is planned against but never persisted.
//   - Late-init skips a pointer to an empty struct, so a variant with no
//     fields (a coordinator's {"type": "self"} agent) is copied as an object
//     with no variant set, which plans a null in its place.
//   - Late-init cannot copy a sensitive attribute: the API's value never
//     reaches status.atProvider, and the spec reads it from a Secret
//     reference (an Agent MCP server's url, from urlSecretRef). Copying its
//     parent without the reference would have the next update remove the
//     value, so the resource's late-init ignores such a parent (an Agent's
//     mcp_servers, a VaultCredential's auth). An ignored parent that is
//     optional and not computed, left out of both spec.forProvider and
//     spec.initProvider, is planned null, and the next update removes what
//     the object holds there.
//
// Connecter lets an object being deleted through untouched: crossplane-runtime
// observes before it deletes, and a refusal would keep the resource from
// being deleted. For any other object whose management policies let it be
// created or updated, it first refuses, before Upjet observes, a list at such
// an ignored path that spec.forProvider and spec.initProvider both hold: Upjet
// merges the two by position, and once the object exists takes the elements
// only initProvider holds from state by position too, so a create or update
// could drop, repeat or swap elements and still report Synced=True. The error
// says to declare the list in one of the two.
//
// Connecter handles the four problems above for an object whose management
// policies let it be late-initialized. First, when the policies
// also let it be updated, it refuses if the observation holds a value at an
// ignored path above a Secret reference of the resource's connection details
// mapping, and neither spec.forProvider nor spec.initProvider holds one
// there: Observe returns an error naming the path and the ways out (declare
// it in one of the two, set management policies without LateInitialize and
// let the update remove it, or delete the resource), and puts the spec back as
// it was. A resource refused from its first Observe never gets the managed
// finalizer, which crossplane-runtime adds only after a successful Observe, so
// deleting it removes only the resource and leaves the external object as it
// was. crossplane-runtime reports either error as Synced=False and persists
// and writes nothing. Under policies that never update (Observe and
// LateInitialize) nothing would be removed, so it does not refuse. A path the
// spec declares only in initProvider is planned from state, so declaring it
// there keeps what the object holds. All of this relies on management policies
// being enabled, which the provider always runs with: with them off, Upjet
// neither merges initProvider nor plans its paths from state.
//
// Then, when Observe changed spec.forProvider, it copies every empty object
// the observation holds under an object late-init created, except at a path
// the resource's late-init ignores, and reports the observation as
// late-initialized and up to date: crossplane-runtime persists the spec and
// does not update, and the write reconciles again at once, planning from the
// persisted spec.
//
// That late-init never creates an object that should hold a Secret reference
// is checked against the provider's schema by a test in
// internal/connectortest.
//
// The late-init ignores in config and the copying of empty objects here cover
// different parents. An optional and computed parent (execution_identity, a
// multiagent_20261001 switch, an Environment's config) is ignored so that the
// API keeps owning it: left out of the spec, Terraform keeps the API's value,
// and the spec does not pin a default the console may change. A parent that
// is not computed (a coordinator's agents, web_fetch's url sources) cannot be
// left to the API: left out of a spec that holds its parent, Terraform plans
// it null, so late-init must copy it whole, empty variants included.
package lateinit

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/crossplane/upjet/v2/pkg/types/name"
	"k8s.io/apimachinery/pkg/runtime"
)

// Connecter wraps c, the connector of the resource r configures, so that its
// clients persist a late-initialized spec, empty variants included, before
// they update anything, and refuse to adopt an object whose Secret-backed
// values late-init cannot copy. The generated controllers call it;
// cmd/generator's controller template adds the call.
func Connecter(r *ujconfig.Resource, c managed.ExternalConnector) managed.ExternalConnector {
	var ignored [][]string
	if r != nil {
		for _, f := range r.LateInitializer.IgnoredFields {
			ignored = append(ignored, jsonPath(f))
		}
	}
	return connector{ExternalConnector: c, ignored: ignored}
}

// jsonPath turns a Terraform attribute path (multiagent.multiagent_20261001)
// into the spec's JSON path segments (multiagent, multiagent20261001).
func jsonPath(tf string) []string {
	segs := strings.Split(tf, ".")
	for i, s := range segs {
		segs[i] = name.NewFromSnake(s).LowerCamelComputed
	}
	return segs
}

type connector struct {
	managed.ExternalConnector
	ignored [][]string
}

func (c connector) Connect(ctx context.Context, mg resource.Managed) (managed.ExternalClient, error) {
	ec, err := c.ExternalConnector.Connect(ctx, mg)
	if err != nil {
		// Returned as it is: the wrapper adds nothing a reader needs.
		return nil, err
	}
	return client{ExternalClient: ec, ignored: c.ignored}, nil
}

type client struct {
	managed.ExternalClient
	ignored [][]string
}

// secretMapper is a managed resource that maps its sensitive Terraform
// attributes to the spec's Secret references (every Upjet resource does).
type secretMapper interface {
	GetConnectionDetailsMapping() map[string]string
}

func (c client) Observe(ctx context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
	if meta.WasDeleted(mg) {
		return c.ExternalClient.Observe(ctx, mg)
	}
	before, err := object(mg)
	if err != nil {
		return managed.ExternalObservation{}, err
	}
	if sm, ok := mg.(secretMapper); ok && writes(mg) {
		if err := c.refuseDeclaredTwice(sm.GetConnectionDetailsMapping(), before); err != nil {
			return managed.ExternalObservation{}, err
		}
	}
	if !lateInitializes(mg) {
		return c.ExternalClient.Observe(ctx, mg)
	}
	o, err := c.ExternalClient.Observe(ctx, mg)
	if err != nil || !o.ResourceExists {
		// Returned as it is: the wrapper adds nothing a reader needs.
		return o, err
	}
	after, err := object(mg)
	if err != nil {
		return managed.ExternalObservation{}, err
	}
	if sm, ok := mg.(secretMapper); ok && updates(mg) {
		if err := c.refuseUndeclared(sm.GetConnectionDetailsMapping(), after); err != nil {
			// Put the spec back, so nothing that reads mg after the error
			// sees what late-init did.
			after["spec"] = before["spec"]
			if cerr := runtime.DefaultUnstructuredConverter.FromUnstructured(after, mg); cerr != nil {
				return managed.ExternalObservation{}, errors.Join(err, fmt.Errorf("cannot restore the spec: %w", cerr))
			}
			return managed.ExternalObservation{}, err
		}
	}
	was, _ := nested(before, "spec", "forProvider")
	now, ok := nested(after, "spec", "forProvider")
	if !ok || reflect.DeepEqual(was, now) {
		return o, nil
	}
	observed, _ := nested(after, "status", "atProvider")
	if c.fillEmpty(nil, was, now, observed) {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(after, mg); err != nil {
			return managed.ExternalObservation{}, fmt.Errorf("cannot copy empty variants into the late-initialized spec: %w", err)
		}
	}
	o.ResourceLateInitialized = true
	o.ResourceUpToDate = true
	o.Diff = ""
	return o, nil
}

// lateInitializes reports whether mg's management policies let Upjet
// late-initialize it and crossplane-runtime persist the result: Upjet checks
// the same policies before it late-initializes.
func lateInitializes(mg resource.Managed) bool {
	for _, a := range mg.GetManagementPolicies() {
		if a == xpv2.ManagementActionAll || a == xpv2.ManagementActionLateInitialize {
			return true
		}
	}
	return false
}

// writes reports whether mg's management policies let crossplane-runtime
// create or update the external object.
func writes(mg resource.Managed) bool {
	for _, a := range mg.GetManagementPolicies() {
		if a == xpv2.ManagementActionAll || a == xpv2.ManagementActionCreate || a == xpv2.ManagementActionUpdate {
			return true
		}
	}
	return false
}

// updates reports whether mg's management policies let crossplane-runtime
// update the external object.
func updates(mg resource.Managed) bool {
	for _, a := range mg.GetManagementPolicies() {
		if a == xpv2.ManagementActionAll || a == xpv2.ManagementActionUpdate {
			return true
		}
	}
	return false
}

func object(mg resource.Managed) (map[string]any, error) {
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(mg)
	if err != nil {
		return nil, fmt.Errorf("cannot read the managed resource: %w", err)
	}
	return u, nil
}

func nested(m map[string]any, path ...string) (map[string]any, bool) {
	for _, k := range path {
		v, ok := m[k].(map[string]any)
		if !ok {
			return nil, false
		}
		m = v
	}
	return m, true
}

// isIgnored reports whether path, or an attribute above it, is one the
// resource's late-init ignores.
func (c client) isIgnored(path []string) bool {
	for _, ig := range c.ignored {
		if len(ig) <= len(path) && slices.Equal(ig, path[:len(ig)]) {
			return true
		}
	}
	return false
}

// fillEmpty copies into now, the late-initialized value at path, every empty
// object observed holds under an object that was, the value before late-init,
// did not have: an object late-init created. It skips a path late-init
// ignores, and leaves alone what was already held, so it never changes what a
// person set. It reports whether it copied any.
func (c client) fillEmpty(path []string, was, now, observed any) bool {
	switch n := now.(type) {
	case map[string]any:
		w, _ := was.(map[string]any)
		o, _ := observed.(map[string]any)
		filled := false
		for k, ov := range o {
			p := append(slices.Clone(path), k)
			if c.isIgnored(p) {
				continue
			}
			// A typed field without omitempty (a required object) is held as
			// null when late-init left it out: null is not set either.
			if n[k] == nil && was == nil && isEmptyObject(ov) {
				n[k] = map[string]any{}
				filled = true
				continue
			}
			if nv, ok := n[k]; ok {
				var wv any
				if w != nil {
					wv = w[k]
				}
				filled = c.fillEmpty(p, wv, nv, ov) || filled
			}
		}
		return filled
	case []any:
		if was != nil {
			return false
		}
		o, _ := observed.([]any)
		if len(o) != len(n) {
			return false
		}
		filled := false
		for i := range n {
			filled = c.fillEmpty(path, nil, n[i], o[i]) || filled
		}
		return filled
	}
	return false
}

func isEmptyObject(v any) bool {
	m, ok := v.(map[string]any)
	return ok && len(m) == 0
}

// refuseUndeclared returns an error naming each path the resource's late-init
// ignores that is above a Secret reference of mapping, where the observation
// in u, the managed resource, holds a value and neither spec.forProvider nor
// spec.initProvider holds one. mapping is the resource's connection details
// mapping: Terraform attribute paths to the references' paths under
// forProvider, a list's elements written [*] (mcpServers[*].url.urlSecretRef).
func (c client) refuseUndeclared(mapping map[string]string, u map[string]any) error {
	type undeclared struct{ refs, attrs []string }
	found := map[string]*undeclared{}
	for _, tf := range slices.Sorted(maps.Keys(mapping)) {
		ref := mapping[tf]
		segs := strings.Split(strings.ReplaceAll(ref, "[*]", ""), ".")
		for _, ig := range c.ignored {
			if len(ig) >= len(segs) || !slices.Equal(ig, segs[:len(ig)]) {
				continue
			}
			if !holds(u, append([]string{"status", "atProvider"}, ig...)) ||
				holds(u, append([]string{"spec", "forProvider"}, ig...)) ||
				holds(u, append([]string{"spec", "initProvider"}, ig...)) {
				continue
			}
			at := strings.Join(ig, ".")
			if found[at] == nil {
				found[at] = &undeclared{}
			}
			found[at].refs = append(found[at].refs, ref)
			found[at].attrs = append(found[at].attrs, tf[strings.LastIndex(tf, ".")+1:])
		}
	}
	if len(found) == 0 {
		return nil
	}
	var msgs []string
	for _, at := range slices.Sorted(maps.Keys(found)) {
		f := found[at]
		attrs := strings.Join(slices.Compact(slices.Sorted(slices.Values(f.attrs))), ", ")
		msgs = append(msgs, fmt.Sprintf("the external object has %s, holding %s, which upstream marks sensitive: such a "+
			"value never reaches status.atProvider, and the spec takes it only from a Secret reference, which late-init "+
			"cannot fill, so late-init cannot copy %s; with %s in neither spec.forProvider nor spec.initProvider, an "+
			"update would remove it. "+
			"Declare %s, setting %s, in one of spec.forProvider (to manage it) and spec.initProvider (to keep what "+
			"the object holds), not both; or leave LateInitialize out of spec.managementPolicies and let the update "+
			"remove it; or delete the resource",
			at, attrs, at, at, at, strings.Join(f.refs, ", ")))
	}
	return errors.New("refusing to late-initialize: " + strings.Join(msgs, "; "))
}

// refuseDeclaredTwice returns an error naming each path the resource's
// late-init ignores, above a Secret reference of mapping, where u, the
// managed resource, holds a list in both spec.forProvider and
// spec.initProvider. Upjet merges the two lists by position, and once the
// object exists keeps the elements only initProvider holds from state, by
// position too: a create or update could drop, repeat or swap elements, and
// the resource would still report Synced=True.
func (c client) refuseDeclaredTwice(mapping map[string]string, u map[string]any) error {
	var twice []string
	for _, ig := range c.ignoredAboveRefs(mapping) {
		f, _ := at(u, append([]string{"spec", "forProvider"}, ig...)).([]any)
		i, _ := at(u, append([]string{"spec", "initProvider"}, ig...)).([]any)
		if len(f) > 0 && len(i) > 0 {
			twice = append(twice, strings.Join(ig, "."))
		}
	}
	if len(twice) == 0 {
		return nil
	}
	return fmt.Errorf("refusing to merge %[1]s: the spec declares %[1]s in both spec.forProvider and spec.initProvider, "+
		"which Upjet merges element by element in order, so a create or update could drop, repeat or swap them; declare them "+
		"in one of the two: move them from spec.initProvider to spec.forProvider to manage them", strings.Join(twice, ", "))
}

// ignoredAboveRefs lists the paths the resource's late-init ignores that are
// above a Secret reference of mapping, once each.
func (c client) ignoredAboveRefs(mapping map[string]string) [][]string {
	var out [][]string
	for _, ref := range slices.Sorted(maps.Values(mapping)) {
		segs := strings.Split(strings.ReplaceAll(ref, "[*]", ""), ".")
		for _, ig := range c.ignored {
			if len(ig) < len(segs) && slices.Equal(ig, segs[:len(ig)]) &&
				!slices.ContainsFunc(out, func(o []string) bool { return slices.Equal(o, ig) }) {
				out = append(out, ig)
			}
		}
	}
	return out
}

// at returns the value m holds at path, following objects, or nil.
func at(m map[string]any, path []string) any {
	var v any = m
	for _, k := range path {
		o, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = o[k]
	}
	return v
}

// holds reports whether m holds a value at path, following objects: not
// null, and not an empty list or object.
func holds(m map[string]any, path []string) bool {
	switch x := at(m, path).(type) {
	case nil:
		return false
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}
