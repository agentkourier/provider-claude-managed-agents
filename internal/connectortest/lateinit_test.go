// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
// requires in forProvider or initProvider, is only in initProvider. Late-init
// ignores auth, so it stays out of forProvider.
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
	{
		name: "static bearer credential", resource: "anthropic_beta_vault_credential",
		kind: fakeapi.Credentials, vault: true,
		fields: []string{"auth"},
		seed: map[string]any{"display_name": "adopted", "auth": map[string]any{"type": "static_bearer",
			"mcp_server_url": fakeMCPURL, "token": "fake-token-0000"}},
		mg: func(vault string) xpresource.Managed {
			return newAdoptedCredential(vault, &v1alpha1.AuthInitParameters{
				StaticBearer: &v1alpha1.StaticBearerInitParameters{
					McpServerURLSecretRef: ref("adopted", "url"),
					TokenWoSecretRef:      ref("adopted", "token"),
					TokenWoVersion:        new(float64(1)),
				}})
		},
		secrets: []client.Object{secretObj("adopted", map[string]string{"url": fakeMCPURL, "token": "fake-token-0000"})},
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

// twoServers are an agent's MCP servers as the API holds them.
var twoServers = []any{
	map[string]any{"type": "url", "name": "a", "url": "https://a.example.invalid/fake"},
	map[string]any{"type": "url", "name": "b", "url": "https://b.example.invalid/fake"},
}

// serverURLs maps each of the agent's MCP servers, by name, to its URL.
func serverURLs(api *fakeapi.Server, id string) map[string]any {
	got, _ := api.Get(id)
	out := map[string]any{}
	servers, _ := got["mcp_servers"].([]any)
	for _, s := range servers {
		m, _ := s.(map[string]any)
		out[m["name"].(string)] = m["url"]
	}
	return out
}

// initServers declares MCP servers in initProvider, each reading its URL from
// the key of Secret mcp named after it.
func initServers(names ...string) []v1alpha1.McpServersInitParameters {
	var out []v1alpha1.McpServersInitParameters
	for _, n := range names {
		out = append(out, v1alpha1.McpServersInitParameters{URL: &v1alpha1.URLInitParameters{Name: new(n), URLSecretRef: ref("mcp", n)}})
	}
	return out
}

// TestAdoptionRefusesUndeclaredMCPServers adopts an agent with URL MCP
// servers with a spec that declares mcpServers in neither forProvider nor
// initProvider. Late-init ignores mcp_servers, as it could not copy their
// URLs, so the plan would send no servers and the next update would remove
// them. Observe refuses, naming what to declare, and the spec stays as it
// was; the reconciler persists nothing and does not update after an Observe
// error.
func TestAdoptionRefusesUndeclaredMCPServers(t *testing.T) {
	api, url := newFakeAPI(t)
	id, err := api.Seed(fakeapi.Agents, "", map[string]any{"name": "docs-agent", "model": "claude-fake-model",
		"mcp_servers": twoServers})
	if err != nil {
		t.Fatal(err)
	}
	seeded, _ := api.Get(id)
	a := newAgent("docs-agent")
	meta.SetExternalName(a, id)
	spec := a.Spec.DeepCopy()
	h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url)

	for i := range 3 {
		_, err := h.connect().Observe(context.Background(), a)
		if err == nil {
			t.Fatalf("Observe %d: no error, want a refusal", i)
		}
		for _, want := range []string{"refusing to late-initialize", "has mcpServers", "mcpServers[*].url.urlSecretRef", "delete the resource"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Observe %d error = %q, want it to hold %s", i, err, want)
			}
		}
	}
	if !reflect.DeepEqual(&a.Spec, spec) {
		t.Errorf("spec = %+v after the refusal, want it as it was", a.Spec)
	}
	got, _ := api.Get(id)
	if !reflect.DeepEqual(got["mcp_servers"], seeded["mcp_servers"]) {
		t.Errorf("mcp_servers = %v, want the adopted %v", got["mcp_servers"], seeded["mcp_servers"])
	}
}

// TestMCPServersDeclaredTwiceRefused: MCP servers in both spec.forProvider
// and spec.initProvider are refused, on adoption and before a create. Upjet would merge the two lists by position: initProvider
// [a, b] and forProvider [b] would send b twice and drop a.
func TestMCPServersDeclaredTwiceRefused(t *testing.T) {
	for _, adopt := range []bool{true, false} {
		t.Run(map[bool]string{true: "adoption", false: "create"}[adopt], func(t *testing.T) {
			api, url := newFakeAPI(t)
			a := newAgent("docs-agent")
			a.Spec.InitProvider.McpServers = initServers("a", "b")
			a.Spec.ForProvider.McpServers = []v1alpha1.McpServersParameters{{URL: &v1alpha1.URLParameters{
				Name: new("b"), URLSecretRef: ref("mcp", "b")}}}
			var seeded map[string]any
			if adopt {
				id, err := api.Seed(fakeapi.Agents, "", map[string]any{"name": "docs-agent", "model": "claude-fake-model",
					"mcp_servers": twoServers})
				if err != nil {
					t.Fatal(err)
				}
				seeded, _ = api.Get(id)
				meta.SetExternalName(a, id)
			}
			h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url,
				secretObj("mcp", map[string]string{"a": "https://a.example.invalid/fake", "b": "https://b.example.invalid/fake"}))
			for i := range 3 {
				_, err := h.connect().Observe(context.Background(), a)
				if err == nil || !strings.Contains(err.Error(), "both spec.forProvider and spec.initProvider") {
					t.Fatalf("Observe %d error = %v, want a refusal of servers declared twice", i, err)
				}
			}
			// The reconciler neither creates nor updates after an Observe
			// error; the fake's object is checked as it is.
			if adopt {
				got, _ := api.Get(meta.GetExternalName(a))
				if !reflect.DeepEqual(got["mcp_servers"], seeded["mcp_servers"]) {
					t.Errorf("mcp_servers = %v, want the adopted %v", got["mcp_servers"], seeded["mcp_servers"])
				}
			}
		})
	}
}

// TestAdoptionKeepsInitProviderMCPServers adopts an agent whose MCP servers
// the spec declares only in initProvider. The path is initProvider's alone,
// so Upjet plans it from state: adoption writes nothing, whatever the order
// of the servers or the URLs their Secrets hold, and an update of another
// field keeps each server's URL.
func TestAdoptionKeepsInitProviderMCPServers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		init    []v1alpha1.McpServersInitParameters
		secrets map[string]string
	}{
		{name: "same order", init: initServers("a", "b"),
			secrets: map[string]string{"a": "https://a.example.invalid/fake", "b": "https://b.example.invalid/fake"}},
		{name: "another order", init: initServers("b", "a"),
			secrets: map[string]string{"a": "https://a.example.invalid/fake", "b": "https://b.example.invalid/fake"}},
		// initProvider is applied on create alone: the adopted object
		// keeps its own URLs.
		{name: "other URLs", init: initServers("a", "b"),
			secrets: map[string]string{"a": "https://a.example.invalid/other", "b": "https://b.example.invalid/other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, url := newFakeAPI(t)
			id, err := api.Seed(fakeapi.Agents, "", map[string]any{"name": "docs-agent", "model": "claude-fake-model",
				"mcp_servers": twoServers})
			if err != nil {
				t.Fatal(err)
			}
			want := serverURLs(api, id)
			a := newAgent("docs-agent")
			a.Spec.InitProvider.McpServers = tc.init
			meta.SetExternalName(a, id)
			h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url,
				secretObj("mcp", tc.secrets))
			h.settle(apiWrites{api})
			if got := serverURLs(api, id); !reflect.DeepEqual(got, want) {
				t.Errorf("servers after adoption = %v, want %v", got, want)
			}
			a.Spec.ForProvider.Description = new("renamed")
			if got := h.poll(); got != "update" {
				t.Fatalf("poll after the change: %s, want update", got)
			}
			h.settle(apiWrites{api})
			if got := serverURLs(api, id); !reflect.DeepEqual(got, want) {
				t.Errorf("servers after an update = %v, want %v", got, want)
			}
		})
	}
}

// TestCreateWithInitProviderMCPServers creates an agent whose MCP servers
// are only in initProvider: one create, with the URL from the Secret, then it
// settles, and an update of another field keeps the URL.
func TestCreateWithInitProviderMCPServers(t *testing.T) {
	api, url := newFakeAPI(t)
	a := newAgent("docs-agent")
	a.Spec.InitProvider.McpServers = initServers("docs")
	h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url,
		secretObj("mcp", map[string]string{"docs": fakeMCPURL}))
	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	h.settle(apiWrites{api})
	id := meta.GetExternalName(a)
	want := map[string]any{"docs": fakeMCPURL}
	if got := serverURLs(api, id); !reflect.DeepEqual(got, want) {
		t.Errorf("servers after the create = %v, want %v", got, want)
	}
	a.Spec.ForProvider.Description = new("renamed")
	if got := h.poll(); got != "update" {
		t.Fatalf("poll after the change: %s, want update", got)
	}
	h.settle(apiWrites{api})
	if got := serverURLs(api, id); !reflect.DeepEqual(got, want) {
		t.Errorf("servers after an update = %v, want %v", got, want)
	}
}

// TestRefusedAdoptionDeletes: a resource that carries the managed finalizer
// and is refused can still be deleted, as the reconciler observes before it
// deletes and the wrapper passes Upjet's observation through while deleting.
// A resource refused from its first Observe never gets the finalizer
// (crossplane-runtime adds it only after a successful Observe), so Kubernetes
// removes it without any Delete call; the e2e covers that case.
func TestRefusedAdoptionDeletes(t *testing.T) {
	api, url := newFakeAPI(t)
	id := seedMCPAgent(t, api)
	a := newAgent("docs-agent")
	meta.SetExternalName(a, id)
	h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url)
	if _, err := h.connect().Observe(context.Background(), a); err == nil {
		t.Fatal("Observe(): no error, want a refusal")
	}
	now := metav1.Now()
	a.SetDeletionTimestamp(&now)
	if err := h.delete(); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if got := archivedIDs(api); !slices.Equal(got, []string{id}) {
		t.Errorf("archived %v, want [%s]", got, id)
	}
}

// TestAdoptionKeepsDeclaredMCPServers adopts the agent with a spec that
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

// TestRemoveMCPServersWithoutLateInit: a managed agent whose object holds MCP
// servers that the spec no longer declares, because they were taken out of
// spec.forProvider or added in the console, is refused on every observe
// under the default policies, not only on adoption. With LateInitialize left
// out of spec.managementPolicies the next update removes the servers and the
// agent settles; with the default policies back, it stays settled.
func TestRemoveMCPServersWithoutLateInit(t *testing.T) {
	for _, tc := range []struct {
		name string
		// undeclare leaves the object holding servers the spec does not
		// declare, once the agent has been created and has settled.
		undeclare func(t *testing.T, api *fakeapi.Server, a *v1alpha1.Agent)
		declared  bool
	}{
		{name: "taken out of the spec", declared: true, undeclare: func(_ *testing.T, _ *fakeapi.Server, a *v1alpha1.Agent) {
			a.Spec.ForProvider.McpServers = nil
		}},
		{name: "added in the console", undeclare: func(t *testing.T, api *fakeapi.Server, a *v1alpha1.Agent) {
			if err := api.Edit(meta.GetExternalName(a), map[string]any{"mcp_servers": twoServers}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, url := newFakeAPI(t)
			a := newAgent("docs-agent")
			if tc.declared {
				a = newMCPAgent("docs-agent")
			}
			h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url,
				secretObj("mcp", map[string]string{"url": fakeMCPURL}))
			if got := h.poll(); got != "create" {
				t.Fatalf("first poll: %s, want create", got)
			}
			h.settle(apiWrites{api})
			id := meta.GetExternalName(a)

			tc.undeclare(t, api, a)
			held := serverURLs(api, id)
			if len(held) == 0 {
				t.Fatal("the agent holds no MCP servers: nothing to remove")
			}
			writes := apiWrites{api}.writeCount()
			for i := range 2 {
				_, err := h.connect().Observe(context.Background(), a)
				if err == nil || !strings.Contains(err.Error(), "refusing to late-initialize") {
					t.Fatalf("Observe %d error = %v, want the refusal of undeclared servers", i, err)
				}
			}
			if got := (apiWrites{api}).writeCount() - writes; got != 0 {
				t.Errorf("%d API writes while refused, want 0", got)
			}
			if got := serverURLs(api, id); !reflect.DeepEqual(got, held) {
				t.Errorf("servers while refused = %v, want %v", got, held)
			}

			a.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionObserve,
				xpv2.ManagementActionCreate, xpv2.ManagementActionUpdate, xpv2.ManagementActionDelete})
			if got := h.poll(); got != "update" {
				t.Fatalf("poll without LateInitialize: %s, want update", got)
			}
			if got := serverURLs(api, id); len(got) != 0 {
				t.Errorf("servers after the update = %v, want none", got)
			}
			h.settle(apiWrites{api})

			a.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
			h.settle(apiWrites{api})
			if got := serverURLs(api, id); len(got) != 0 {
				t.Errorf("servers with the policies restored = %v, want none", got)
			}
		})
	}
}

// TestRemoveSomeMCPServers: taking one of two MCP servers out of
// spec.forProvider, under the default policies, is not refused: the update
// sends the server the spec still declares, the object keeps only that one,
// with its URL, and the agent settles.
func TestRemoveSomeMCPServers(t *testing.T) {
	api, url := newFakeAPI(t)
	a := newAgent("docs-agent")
	for _, n := range []string{"a", "b"} {
		a.Spec.ForProvider.McpServers = append(a.Spec.ForProvider.McpServers, v1alpha1.McpServersParameters{
			URL: &v1alpha1.URLParameters{Name: new(n), URLSecretRef: ref("mcp", n)}})
	}
	h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], url,
		secretObj("mcp", map[string]string{"a": "https://a.example.invalid/fake", "b": "https://b.example.invalid/fake"}))
	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	h.settle(apiWrites{api})
	id := meta.GetExternalName(a)

	a.Spec.ForProvider.McpServers = a.Spec.ForProvider.McpServers[:1]
	if got := h.poll(); got != "update" {
		t.Fatalf("poll after taking b out: %s, want update", got)
	}
	h.settle(apiWrites{api})
	want := map[string]any{"a": "https://a.example.invalid/fake"}
	if got := serverURLs(api, id); !reflect.DeepEqual(got, want) {
		t.Errorf("servers = %v, want %v", got, want)
	}
}

// TestCredentialAuthOnlyInInitProvider creates a credential whose auth is
// only in initProvider: one create, then it settles, every Connect passing
// the preflight check, and a later change of another field sends no auth.
func TestCredentialAuthOnlyInInitProvider(t *testing.T) {
	api, url := newFakeAPI(t)
	vault, err := api.Seed(fakeapi.Vaults, "", map[string]any{"display_name": "adopted"})
	if err != nil {
		t.Fatal(err)
	}
	c := newAdoptedCredential(vault, &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
		SecretName:             new("E2E_SECRET"),
		SecretValueWoSecretRef: ref("adopted", "value"),
		SecretValueWoVersion:   new(float64(1)),
		Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
			Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{},
		},
	}})
	h := newHarness(t, c, config.GetProviderNamespaced().Resources["anthropic_beta_vault_credential"], url,
		secretObj("adopted", map[string]string{"value": "fake-value-0000"}))
	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	h.settle(apiWrites{api})
	if c.Spec.ForProvider.Auth != nil {
		t.Errorf("spec.forProvider.auth = %+v, want it left to initProvider", c.Spec.ForProvider.Auth)
	}
	id := meta.GetExternalName(c)
	before, _ := api.Get(id)
	c.Spec.ForProvider.DisplayName = new("renamed")
	if got := h.poll(); got != "update" {
		t.Fatalf("poll after the rename: %s, want update", got)
	}
	h.settle(apiWrites{api})
	after, _ := api.Get(id)
	if !reflect.DeepEqual(after["auth"], before["auth"]) || after["display_name"] != "renamed" {
		t.Errorf("after the rename: display_name %v, auth %v; want renamed and auth %v", after["display_name"], after["auth"], before["auth"])
	}
	// The create sent the value; the rename sent no write-only or
	// sensitive field.
	var sent []map[string]string
	for _, r := range api.Requests() {
		if r.Method != http.MethodGet && r.ID == id {
			sent = append(sent, r.Fields)
		}
	}
	if len(sent) != 2 || sent[0]["auth.secret_value"] != fakeapi.Set || len(sent[1]) != 0 {
		t.Errorf("write-only and sensitive fields sent by the create and the rename: %v, want auth.secret_value then none", sent)
	}
}
