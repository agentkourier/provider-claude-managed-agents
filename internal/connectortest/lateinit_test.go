// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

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

// newAdoptedCredential is a credential in vault whose auth, which the CRD
// requires in forProvider or initProvider, is only in initProvider: late-init
// reaches under it as under an optional attribute.
func newAdoptedCredential(vault string, auth *v1alpha1.AuthInitParameters) *v1alpha1.VaultCredential {
	c := &v1alpha1.VaultCredential{}
	c.Name, c.Namespace, c.UID = "adopted", "default", types.UID("uid-adopted")
	c.Spec.ForProvider.VaultID = new(vault)
	c.Spec.ForProvider.DisplayName = new("adopted")
	c.Spec.InitProvider.Auth = auth
	c.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	return c
}

// adoptionWriteBudget is how many API writes adopting an object may make. The
// generated controllers wrap Upjet's connector in lateinit.Connecter, so the
// reconcile that late-initializes the spec writes nothing and the next one
// plans from the late-initialized spec, which matches the object.
const adoptionWriteBudget = 0

// adoptionCase adopts an object whose API value holds a shape late-init has
// trouble with.
type adoptionCase struct {
	name     string
	resource string
	kind     fakeapi.Kind
	// covers lists the schema paths (resource, then the Terraform path) with
	// an empty variant that the case adopts. TestLateInitEmptyVariantsCovered
	// requires one case to cover each path it finds that is not ignored.
	covers []string
	// fields are the top-level API fields that must survive adoption.
	fields []string
	// vault, when set, seeds a vault and the object in it.
	vault bool
	seed  map[string]any
	// mg builds the managed resource; vault is the seeded vault's ID.
	mg      func(vault string) xpresource.Managed
	secrets []client.Object
}

func webFetch(client, server string) map[string]any {
	return map[string]any{"name": "web_fetch", "type": "web_fetch", "url_sources": map[string]any{
		"client_tool_results": map[string]any{"type": client},
		"server_tool_results": map[string]any{"type": server},
	}}
}

// adoptionCases is the table TestAdoptionKeepsTheObject runs and
// TestLateInitEmptyVariantsCovered checks the schema against.
var adoptionCases = []adoptionCase{
	{
		name: "multiagent_20261001 with every switch disabled", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
		fields: []string{"multiagent"},
		// The fake fills advisor, subagents and workflows with disabled.
		seed: map[string]any{"name": "coordinator", "model": "claude-fake-model",
			"multiagent": map[string]any{"type": "multiagent_20261001"}},
		mg: func(string) xpresource.Managed { return newAgent("coordinator") },
	},
	{
		name: "multiagent_20261001 with an enabled advisor and a description", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
		fields: []string{"multiagent", "description"},
		seed: map[string]any{"name": "coordinator", "model": "claude-fake-model", "description": "console",
			"multiagent": map[string]any{"type": "multiagent_20261001",
				"advisor": map[string]any{"type": "enabled", "model": "claude-fake-advisor"}}},
		mg: func(string) xpresource.Managed { return newAgent("coordinator") },
	},
	{
		name: "multiagent_20261001 with subagents that hold self", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
		fields: []string{"multiagent"},
		seed: map[string]any{"name": "coordinator", "model": "claude-fake-model",
			"multiagent": map[string]any{"type": "multiagent_20261001", "subagents": map[string]any{"type": "enabled",
				"predefined_agents": []any{map[string]any{"type": "self"}}}}},
		mg: func(string) xpresource.Managed { return newAgent("coordinator") },
	},
	{
		name: "coordinator whose agents hold self", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
		covers: []string{"anthropic_beta_agent.multiagent.coordinator.agents"},
		fields: []string{"multiagent"},
		seed: map[string]any{"name": "coordinator", "model": "claude-fake-model",
			"multiagent": map[string]any{"type": "coordinator", "agents": []any{map[string]any{"type": "self"}}}},
		mg: func(string) xpresource.Managed { return newAgent("coordinator") },
	},
	{
		name: "web_fetch url_sources all and none", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
		covers: []string{
			"anthropic_beta_agent.tools.agent_toolset_20260401.configs.web_fetch.url_sources.client_tool_results",
			"anthropic_beta_agent.tools.agent_toolset_20260401.configs.web_fetch.url_sources.server_tool_results",
		},
		fields: []string{"tools"},
		seed: map[string]any{"name": "fetcher", "model": "claude-fake-model",
			"tools": []any{map[string]any{"type": "agent_toolset_20260401",
				"configs": []any{webFetch("all", "none")}}}},
		mg: func(string) xpresource.Managed { return newAgent("fetcher") },
	},
	{
		name: "web_fetch url_sources none and all", resource: "anthropic_beta_agent", kind: fakeapi.Agents,
		covers: []string{
			"anthropic_beta_agent.tools.agent_toolset_20260401.configs.web_fetch.url_sources.client_tool_results",
			"anthropic_beta_agent.tools.agent_toolset_20260401.configs.web_fetch.url_sources.server_tool_results",
		},
		fields: []string{"tools"},
		seed: map[string]any{"name": "fetcher", "model": "claude-fake-model",
			"tools": []any{map[string]any{"type": "agent_toolset_20260401",
				"configs": []any{webFetch("none", "all")}}}},
		mg: func(string) xpresource.Managed { return newAgent("fetcher") },
	},
	{
		name: "self-hosted environment", resource: "anthropic_beta_environment", kind: fakeapi.Environments,
		fields: []string{"config"},
		seed:   map[string]any{"name": "runner", "config": map[string]any{"type": "self_hosted"}},
		mg:     func(string) xpresource.Managed { return newEnvironment("runner") },
	},
	{
		name: "environment variable credential with unrestricted networking", resource: "anthropic_beta_vault_credential",
		kind: fakeapi.Credentials, vault: true,
		covers: []string{"anthropic_beta_vault_credential.auth.environment_variable.networking"},
		fields: []string{"auth"},
		seed: map[string]any{"display_name": "adopted", "auth": map[string]any{"type": "environment_variable",
			"secret_name": "E2E_SECRET", "secret_value": "fake-value-0000",
			"networking": map[string]any{"type": "unrestricted"}}},
		mg: func(vault string) xpresource.Managed {
			return newAdoptedCredential(vault, &v1alpha1.AuthInitParameters{
				EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
					SecretName:             new("E2E_SECRET"),
					SecretValueWoSecretRef: ref("adopted", "value"),
					SecretValueWoVersion:   new(float64(1)),
				}})
		},
		secrets: []client.Object{secretObj("adopted", map[string]string{"value": "fake-value-0000"})},
	},
	{
		name: "mcp_oauth credential whose refresh authenticates with none", resource: "anthropic_beta_vault_credential",
		kind: fakeapi.Credentials, vault: true,
		covers: []string{"anthropic_beta_vault_credential.auth.mcp_oauth.refresh.token_endpoint_auth"},
		fields: []string{"auth"},
		seed: map[string]any{"display_name": "adopted", "auth": map[string]any{"type": "mcp_oauth",
			"mcp_server_url": fakeMCPURL, "access_token": "fake-access-0000",
			"refresh": map[string]any{"client_id": "fake-client", "refresh_token": "fake-refresh-0000",
				"token_endpoint": fakeTokenEndpoint, "token_endpoint_auth": map[string]any{"type": "none"}}}},
		mg: func(vault string) xpresource.Managed {
			return newAdoptedCredential(vault, &v1alpha1.AuthInitParameters{
				McpOauth: &v1alpha1.McpOauthInitParameters{
					AccessTokenWoSecretRef: ref("adopted", "access"),
					AccessTokenWoVersion:   new(float64(1)),
					McpServerURLSecretRef:  ref("adopted", "url"),
					Refresh: &v1alpha1.RefreshInitParameters{
						ClientID:                new("fake-client"),
						RefreshTokenWoSecretRef: *ref("adopted", "refresh"),
						RefreshTokenWoVersion:   new(float64(1)),
						TokenEndpointSecretRef:  *ref("adopted", "endpoint"),
					},
				}})
		},
		secrets: []client.Object{secretObj("adopted", map[string]string{"access": "fake-access-0000",
			"url": fakeMCPURL, "refresh": "fake-refresh-0000", "endpoint": fakeTokenEndpoint})},
	},
}

const fakeTokenEndpoint = "https://auth.example.invalid/fake"

// TestAdoptionKeepsTheObject adopts each of adoptionCases with a spec that
// leaves the field out. Adoption must write at most adoptionWriteBudget times,
// settle within three polls, write nothing across three more, and leave each
// field as it was.
func TestAdoptionKeepsTheObject(t *testing.T) {
	for _, tc := range adoptionCases {
		t.Run(tc.name, func(t *testing.T) {
			api, url := newFakeAPI(t)
			parent := ""
			if tc.vault {
				var err error
				if parent, err = api.Seed(fakeapi.Vaults, "", map[string]any{"display_name": "adopted"}); err != nil {
					t.Fatal(err)
				}
			}
			id, err := api.Seed(tc.kind, parent, tc.seed)
			if err != nil {
				t.Fatal(err)
			}
			seeded, _ := api.Get(id)
			mg := tc.mg(parent)
			meta.SetExternalName(mg, id)
			h := newHarness(t, mg, config.GetProviderNamespaced().Resources[tc.resource], url, tc.secrets...)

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

// seedMCPAgent stores an agent with a URL MCP server, as one made in the
// console would be, and returns its ID.
func seedMCPAgent(t *testing.T, api *fakeapi.Server) string {
	t.Helper()
	id, err := api.Seed(fakeapi.Agents, "", map[string]any{"name": "docs-agent", "model": "claude-fake-model",
		"mcp_servers": []any{map[string]any{"type": "url", "name": "docs", "url": fakeMCPURL}}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestAdoptionRefusesUnfillableMCPServers adopts an agent with a URL MCP
// server with a spec that leaves mcpServers out. The API never returns the
// server's URL, so late-init could only write a server without one into the
// spec, and the next update would remove the URL. Observe refuses, naming
// what the spec must declare, the spec stays as it was and nothing is
// written.
func TestAdoptionRefusesUnfillableMCPServers(t *testing.T) {
	api, url := newFakeAPI(t)
	id := seedMCPAgent(t, api)
	seeded, _ := api.Get(id)
	a := newAgent("docs-agent")
	meta.SetExternalName(a, id)
	h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url)

	for i := range 3 {
		_, err := h.connect().Observe(context.Background(), a)
		if err == nil {
			t.Fatalf("Observe %d: no error, want a refusal", i)
		}
		for _, want := range []string{"mcpServers[0].url", "urlSecretRef"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Observe %d error = %q, want it to name %s", i, err, want)
			}
		}
	}
	if a.Spec.ForProvider.McpServers != nil {
		t.Errorf("spec.forProvider.mcpServers = %+v after the refusal, want it left out", a.Spec.ForProvider.McpServers)
	}
	if got := api.Writes(fakeapi.Agents); got != 0 {
		t.Errorf("%d API writes after the refusal, want 0", got)
	}
	got, _ := api.Get(id)
	if !reflect.DeepEqual(got["mcp_servers"], seeded["mcp_servers"]) {
		t.Errorf("mcp_servers = %v, want the adopted %v", got["mcp_servers"], seeded["mcp_servers"])
	}
}

// TestAdoptionKeepsDeclaredMCPServers adopts the same agent with a spec that
// declares the server and reads its URL from a Secret holding the same URL:
// adoption settles within the write budget and the URL survives.
func TestAdoptionKeepsDeclaredMCPServers(t *testing.T) {
	api, url := newFakeAPI(t)
	id := seedMCPAgent(t, api)
	a := newMCPAgent("docs-agent")
	meta.SetExternalName(a, id)
	h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url,
		secretObj("mcp", map[string]string{"url": fakeMCPURL}))

	settled := false
	for range 3 {
		if h.poll() == "none" {
			settled = true
			break
		}
	}
	if !settled {
		t.Fatal("still updating after 3 polls")
	}
	if got := api.Writes(fakeapi.Agents); got > adoptionWriteBudget {
		t.Errorf("adoption made %d API writes, want at most %d", got, adoptionWriteBudget)
	}
	h.settle(apiWrites{api})
	got, _ := api.Get(id)
	servers, _ := got["mcp_servers"].([]any)
	if len(servers) != 1 || servers[0].(map[string]any)["url"] != fakeMCPURL {
		t.Errorf("mcp_servers = %v, want the one server with its URL kept", got["mcp_servers"])
	}
}
