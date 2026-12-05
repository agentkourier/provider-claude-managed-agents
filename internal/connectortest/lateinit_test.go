// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

func newEnvironment(name string) *v1alpha1.Environment {
	e := &v1alpha1.Environment{}
	e.Name, e.Namespace, e.UID = name, "default", types.UID("uid-"+name)
	e.Spec.ForProvider.Name = new(name)
	e.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	return e
}

// TestAdoptedEmptyVariantsSettle adopts objects whose API value holds an
// optional+computed attribute set to a variant with no fields (an agent's
// multiagent_20261001 switches, each disabled; a self-hosted environment's
// config), with a spec that leaves it out. Late-init must not copy an empty
// object into spec, which plans a change on every poll: the resource settles
// within a few polls, then three more write nothing, and the object keeps
// its value.
//
// The agent's settling takes two updates. Upjet applies the plan it made
// before late-init, in which the spec has no multiagent, so the first poll
// clears it; the next applies the late-initialized spec and sets it again.
// That is Upjet's order on adoption, not a loop.
func TestAdoptedEmptyVariantsSettle(t *testing.T) {
	for _, tc := range []struct {
		name     string
		resource string
		kind     fakeapi.Kind
		field    string
		seed     map[string]any
		mg       func(name string) xpresource.Managed
	}{
		{
			name: "agent multiagent_20261001 disabled switches", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
			field: "multiagent",
			// The fake fills advisor, subagents and workflows with disabled.
			seed: map[string]any{"name": "coordinator", "model": "claude-fake-model",
				"multiagent": map[string]any{"type": "multiagent_20261001"}},
			mg: func(name string) xpresource.Managed { return newAgent(name) },
		},
		{
			name: "self-hosted environment", resource: "anthropic_beta_environment", kind: fakeapi.Environments,
			field: "config",
			seed:  map[string]any{"name": "runner", "config": map[string]any{"type": "self_hosted"}},
			mg:    func(name string) xpresource.Managed { return newEnvironment(name) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, url := newFakeAPI(t)
			id, err := api.Seed(tc.kind, "", tc.seed)
			if err != nil {
				t.Fatal(err)
			}
			seeded, _ := api.Get(id)
			mg := tc.mg(tc.seed["name"].(string))
			meta.SetExternalName(mg, id)
			h := newHarness(t, mg, config.GetProviderNamespaced().Resources[tc.resource], url)

			settled := false
			for range 3 {
				if h.poll() == "none" {
					settled = true
					break
				}
			}
			if !settled {
				b, _ := json.Marshal(mg)
				t.Fatalf("still updating after 3 polls: %s", b)
			}
			writes := api.Writes(tc.kind)
			for i := range 3 {
				if got := h.poll(); got != "none" {
					t.Fatalf("poll %d after settling: %s, want none", i, got)
				}
			}
			if got := api.Writes(tc.kind) - writes; got != 0 {
				t.Errorf("%d API writes after settling, want 0", got)
			}
			t.Logf("%d API writes to settle", writes)
			if got, _ := api.Get(id); !reflect.DeepEqual(got[tc.field], seeded[tc.field]) {
				t.Errorf("%s = %v after settling, want the adopted %v", tc.field, got[tc.field], seeded[tc.field])
			}
		})
	}
}
