// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Package lateinit makes adoption keep what the adopted object holds, or
// refuse it before it writes anything.
//
// Upjet's Observe plans the change from the spec it was given, then
// late-initializes that spec from the observed state, and reports the plan's
// diff. crossplane-runtime persists the late-initialized spec only when Observe
// says it changed, and then, when the observation is not up to date, calls
// Update, which applies the plan made before late-init. Four things go wrong
// on adoption:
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
//     reference (an Agent MCP server's url, from urlSecretRef). An object it
//     creates that should hold one is copied without it, and the next update
//     sends the object without the value, which removes it.
//
// Connecter handles all four for an object whose management policies let it
// be late-initialized. When Observe changed spec.forProvider, it looks at each
// object late-init created that should hold a Secret reference (the
// resource's connection details mapping lists them). When spec.initProvider
// holds the reference at the same path, it copies it. When it does not, it
// refuses, with an error naming the object and its Secret reference, and puts
// the spec back as it was: crossplane-runtime reports the error as
// Synced=False and persists and writes nothing. Else it copies every empty
// object the observation holds under an object late-init created, except at a
// path the resource's late-init ignores, and reports the observation as
// late-initialized and up to date: crossplane-runtime persists the spec and
// does not update, and the write reconciles again at once, planning from the
// persisted spec.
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
	if !lateInitializes(mg) {
		return c.ExternalClient.Observe(ctx, mg)
	}
	before, err := object(mg)
	if err != nil {
		return managed.ExternalObservation{}, err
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
	was, _ := nested(before, "spec", "forProvider")
	now, ok := nested(after, "spec", "forProvider")
	if !ok || reflect.DeepEqual(was, now) {
		return o, nil
	}
	copied := false
	if sm, ok := mg.(secretMapper); ok {
		initProvider, _ := nested(after, "spec", "initProvider")
		var err error
		if copied, err = fillSecretRefs(sm.GetConnectionDetailsMapping(), was, now, initProvider); err != nil {
			// Put the spec back, so nothing that reads mg after the error
			// sees what late-init did.
			after["spec"] = before["spec"]
			if cerr := runtime.DefaultUnstructuredConverter.FromUnstructured(after, mg); cerr != nil {
				return managed.ExternalObservation{}, errors.Join(err, fmt.Errorf("cannot restore the spec: %w", cerr))
			}
			return managed.ExternalObservation{}, err
		}
	}
	observed, _ := nested(after, "status", "atProvider")
	if c.fillEmpty(nil, was, now, observed) || copied {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(after, mg); err != nil {
			return managed.ExternalObservation{}, fmt.Errorf("cannot copy into the late-initialized spec: %w", err)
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
			if _, set := n[k]; !set && was == nil && isEmptyObject(ov) {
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

// fillSecretRefs looks at each object late-init created in now, the
// late-initialized spec.forProvider, that should hold a Secret reference it
// does not hold. When initProvider holds the reference at the same path, it
// copies it into now, and reports that it did. Else it returns an error naming
// every such object. The mapping's values are the references' paths under
// forProvider, a list's elements written [*] (mcpServers[*].url.urlSecretRef).
func fillSecretRefs(mapping map[string]string, was, now, initProvider map[string]any) (bool, error) {
	copied := false
	var msgs []string
	for _, ref := range slices.Sorted(maps.Values(mapping)) {
		segs := strings.Split(ref, ".")
		key := segs[len(segs)-1]
		var found []string
		walkRef(segs[:len(segs)-1], "", was, now, initProvider, func(at string, created bool, obj, init map[string]any) {
			if !created || isSecretRef(obj[key]) {
				return
			}
			if isSecretRef(init[key]) {
				obj[key] = runtime.DeepCopyJSONValue(init[key])
				copied = true
				return
			}
			found = append(found, at)
		})
		if len(found) > 0 {
			top := strings.TrimSuffix(segs[0], "[*]")
			msgs = append(msgs, fmt.Sprintf("the external object has %s, which holds a value the API never returns: "+
				"late-init would copy it without %s, and the next update would remove the value; "+
				"declare %s in spec.forProvider, setting %s", strings.Join(found, ", "), key, top, ref))
		}
	}
	if len(msgs) > 0 {
		return false, errors.New("refusing to adopt: " + strings.Join(msgs, "; "))
	}
	return copied, nil
}

// isSecretRef reports whether v is a Secret reference that names a Secret. A
// required reference is a struct, not a pointer, in Upjet's types, so an
// object late-init creates holds it with an empty name.
func isSecretRef(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	n, _ := m["name"].(string)
	return n != ""
}

// walkRef follows segs from now, with was and init alongside, and calls fn
// with each object it reaches, its path, and whether late-init created it
// (was has nothing there).
func walkRef(segs []string, at string, was, now, init any, fn func(at string, created bool, obj, init map[string]any)) {
	if len(segs) == 0 {
		obj, ok := now.(map[string]any)
		if !ok {
			return
		}
		i, _ := init.(map[string]any)
		fn(at, was == nil, obj, i)
		return
	}
	key, list := strings.CutSuffix(segs[0], "[*]")
	n, _ := now.(map[string]any)
	w, _ := was.(map[string]any)
	i, _ := init.(map[string]any)
	p := key
	if at != "" {
		p = at + "." + key
	}
	nv, wv, iv := n[key], index(w, key), index(i, key)
	if !list {
		walkRef(segs[1:], p, wv, nv, iv, fn)
		return
	}
	nl, _ := nv.([]any)
	wl, _ := wv.([]any)
	il, _ := iv.([]any)
	for j := range nl {
		walkRef(segs[1:], fmt.Sprintf("%s[%d]", p, j), elem(wl, j), nl[j], elem(il, j), fn)
	}
}

func index(m map[string]any, k string) any {
	if m == nil {
		return nil
	}
	return m[k]
}

func elem(l []any, i int) any {
	if i < len(l) {
		return l[i]
	}
	return nil
}
