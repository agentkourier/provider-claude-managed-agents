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

// adoptionWriteBudget is how many API writes adopting an object may make. The
// generated controllers wrap Upjet's connector in lateinit.Connecter, so the
// reconcile that late-initializes the spec writes nothing and the next one
// plans from the late-initialized spec, which matches the object.
const adoptionWriteBudget = 0

// TestAdoptionKeepsTheObject adopts objects, with a spec that leaves the
// field out, whose API value holds a shape late-init has trouble with: a
// variant with no fields, under a parent that is optional and computed or one
// that is only optional, and a field that only an update plan made before
// late-init would clear. Adoption must write at most adoptionWriteBudget times,
// settle within three polls, write nothing across three more, and leave each
// field as it was.
func TestAdoptionKeepsTheObject(t *testing.T) {
	agent := func(name string) xpresource.Managed { return newAgent(name) }
	webFetch := func(client, server string) map[string]any {
		return map[string]any{"name": "web_fetch", "type": "web_fetch", "url_sources": map[string]any{
			"client_tool_results": map[string]any{"type": client},
			"server_tool_results": map[string]any{"type": server},
		}}
	}
	for _, tc := range []struct {
		name     string
		resource string
		kind     fakeapi.Kind
		fields   []string
		seed     map[string]any
		mg       func(name string) xpresource.Managed
	}{
		{
			name: "multiagent_20261001 with every switch disabled", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
			fields: []string{"multiagent"},
			// The fake fills advisor, subagents and workflows with disabled.
			seed: map[string]any{"name": "coordinator", "model": "claude-fake-model",
				"multiagent": map[string]any{"type": "multiagent_20261001"}},
			mg: agent,
		},
		{
			name: "multiagent_20261001 with an enabled advisor and a description", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
			fields: []string{"multiagent", "description"},
			seed: map[string]any{"name": "coordinator", "model": "claude-fake-model", "description": "console",
				"multiagent": map[string]any{"type": "multiagent_20261001",
					"advisor": map[string]any{"type": "enabled", "model": "claude-fake-advisor"}}},
			mg: agent,
		},
		{
			name: "multiagent_20261001 with subagents that hold self", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
			fields: []string{"multiagent"},
			seed: map[string]any{"name": "coordinator", "model": "claude-fake-model",
				"multiagent": map[string]any{"type": "multiagent_20261001", "subagents": map[string]any{"type": "enabled",
					"predefined_agents": []any{map[string]any{"type": "self"}}}}},
			mg: agent,
		},
		{
			name: "coordinator whose agents hold self", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
			fields: []string{"multiagent"},
			seed: map[string]any{"name": "coordinator", "model": "claude-fake-model",
				"multiagent": map[string]any{"type": "coordinator", "agents": []any{map[string]any{"type": "self"}}}},
			mg: agent,
		},
		{
			name: "web_fetch url_sources all and none", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
			fields: []string{"tools"},
			seed: map[string]any{"name": "fetcher", "model": "claude-fake-model",
				"tools": []any{map[string]any{"type": "agent_toolset_20260401",
					"configs": []any{webFetch("all", "none")}}}},
			mg: agent,
		},
		{
			name: "web_fetch url_sources none and all", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
			fields: []string{"tools"},
			seed: map[string]any{"name": "fetcher", "model": "claude-fake-model",
				"tools": []any{map[string]any{"type": "agent_toolset_20260401",
					"configs": []any{webFetch("none", "all")}}}},
			mg: agent,
		},
		{
			name: "self-hosted environment", resource: "anthropic_beta_environment", kind: fakeapi.Environments,
			fields: []string{"config"},
			seed:   map[string]any{"name": "runner", "config": map[string]any{"type": "self_hosted"}},
			mg:     func(name string) xpresource.Managed { return newEnvironment(name) },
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
			if writes > adoptionWriteBudget {
				t.Errorf("adoption made %d API writes, want at most %d", writes, adoptionWriteBudget)
			}
			for i := range 3 {
				if got := h.poll(); got != "none" {
					t.Fatalf("poll %d after settling: %s, want none", i, got)
				}
			}
			if got := api.Writes(tc.kind) - writes; got != 0 {
				t.Errorf("%d API writes after settling, want 0", got)
			}
			got, _ := api.Get(id)
			for _, f := range tc.fields {
				if !reflect.DeepEqual(got[f], seeded[f]) {
					g, _ := json.Marshal(got[f])
					s, _ := json.Marshal(seeded[f])
					t.Errorf("%s = %s after adoption, want the adopted %s", f, g, s)
				}
			}
		})
	}
}
