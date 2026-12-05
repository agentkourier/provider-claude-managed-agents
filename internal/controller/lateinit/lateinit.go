// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Package lateinit makes adoption keep what the adopted object holds.
//
// Upjet's Observe plans the change from the spec it was given, then
// late-initializes that spec from the observed state, and reports the plan's
// diff. crossplane-runtime persists the late-initialized spec only when Observe
// says it changed, and then, when the observation is not up to date, calls
// Update, which applies the plan made before late-init. Three things go wrong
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
//
// Connecter fixes all three for an object whose management policies let it be
// late-initialized. When Observe changed spec.forProvider, it copies every
// empty object the observation holds under an object late-init created, and
// reports the observation as late-initialized and up to date: crossplane-runtime
// persists the spec and does not update, and the write reconciles again at
// once, planning from the persisted spec.
package lateinit

import (
	"context"
	"fmt"
	"reflect"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/runtime"
)

// Connecter wraps c so that its clients persist a late-initialized spec,
// empty variants included, before they update anything. The generated
// controllers call it; cmd/generator's controller template adds the call.
func Connecter(c managed.ExternalConnector) managed.ExternalConnector {
	return connector{c}
}

type connector struct {
	managed.ExternalConnector
}

func (c connector) Connect(ctx context.Context, mg resource.Managed) (managed.ExternalClient, error) {
	ec, err := c.ExternalConnector.Connect(ctx, mg)
	if err != nil {
		// Returned as it is: the wrapper adds nothing a reader needs.
		return nil, err
	}
	return client{ec}, nil
}

type client struct {
	managed.ExternalClient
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
	observed, _ := nested(after, "status", "atProvider")
	if fillEmpty(was, now, observed) {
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

// fillEmpty copies into now, the late-initialized value, every empty object
// observed holds under an object that was, the value before late-init, did not
// have: an object late-init created. It reports whether it copied any. It
// leaves alone what was already held, so it never changes what a person set.
func fillEmpty(was any, now, observed any) bool {
	switch n := now.(type) {
	case map[string]any:
		w, _ := was.(map[string]any)
		o, _ := observed.(map[string]any)
		filled := false
		for k, ov := range o {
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
				filled = fillEmpty(wv, nv, ov) || filled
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
			filled = fillEmpty(nil, n[i], o[i]) || filled
		}
		return filled
	}
	return false
}

func isEmptyObject(v any) bool {
	m, ok := v.(map[string]any)
	return ok && len(m) == 0
}
