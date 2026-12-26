// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

// newFakeWorkspace serves a new fake API and returns it with a workspace of it.
func newFakeWorkspace(t *testing.T, opts ...fakeapi.Option) (*fakeapi.Server, *workspace) {
	t.Helper()
	api := fakeapi.New(opts...)
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return api, newWorkspace(testAPIKey, srv.URL)
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func seed(t *testing.T, api *fakeapi.Server, k fakeapi.Kind, parent string, fields map[string]any) string {
	t.Helper()
	id, err := api.Seed(k, parent, fields)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The sweep archives every live agent, and deletes every other object (a
// prefixed vault's credentials with it, and archived ones), whose name starts
// with the prefix and a hyphen, and leaves every other object alone. The fake
// pages every list one object at a time, so the sweep has to follow next_page.
func TestSweepRemovesWhatTheRunMade(t *testing.T) {
	var lists int
	api, ws := newFakeWorkspace(t, fakeapi.WithPageSize(1), fakeapi.WithRequestHook(func(r fakeapi.Request) {
		if r.Method == http.MethodGet && r.ID == "" {
			lists++
		}
	}))
	const prefix = "livecheck-00000000"
	mine := map[string]bool{}
	others := map[string]bool{}
	add := func(set map[string]bool, id string) { set[id] = true }

	add(mine, seed(t, api, fakeapi.Agents, "", map[string]any{"name": prefix + "-agent", "model": "m"}))
	add(others, seed(t, api, fakeapi.Agents, "", map[string]any{"name": "livecheck-11111111-agent", "model": "m"}))
	deployFields := func(name string) map[string]any {
		return map[string]any{
			"name":           name,
			"environment_id": "env_fake1",
			"agent":          map[string]any{"type": "agent", "id": "agent_fake1"},
			"initial_events": []any{map[string]any{
				"type":    "user.message",
				"content": []any{map[string]any{"type": "text", "text": "hello"}},
			}},
		}
	}
	add(mine, seed(t, api, fakeapi.Deployments, "", deployFields(prefix+"-deployment")))
	add(others, seed(t, api, fakeapi.Deployments, "", deployFields("livecheck-11111111-deployment")))
	archivedDeploy := seed(t, api, fakeapi.Deployments, "", deployFields(prefix+"-archived-deployment"))
	if err := api.Archive(archivedDeploy); err != nil {
		t.Fatal(err)
	}
	add(mine, seed(t, api, fakeapi.Environments, "", map[string]any{"name": prefix + "-environment"}))
	add(others, seed(t, api, fakeapi.Environments, "", map[string]any{"name": "production"}))
	add(others, seed(t, api, fakeapi.Environments, "", map[string]any{"name": prefix + "0-environment"}))
	archivedEnv := seed(t, api, fakeapi.Environments, "", map[string]any{"name": prefix + "-archived-environment"})
	if err := api.Archive(archivedEnv); err != nil {
		t.Fatal(err)
	}
	add(mine, archivedEnv)
	vault := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": prefix + "-parent-vault"})
	add(mine, vault)
	add(mine, seed(t, api, fakeapi.Credentials, vault, map[string]any{"display_name": "left without the prefix",
		"auth": map[string]any{"type": "static_bearer", "token": "fake-token-1111-1111", "mcp_server_url": "https://mcp.invalid/s"}}))
	add(others, seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": "shared"}))
	add(mine, seed(t, api, fakeapi.MemoryStores, "", map[string]any{"name": prefix + "-memorystore"}))
	add(mine, seed(t, api, fakeapi.MemoryStores, "", map[string]any{"name": prefix + "-second-memorystore"}))
	skill, err := api.SeedSkill(map[string]string{
		prefix + "-skill/SKILL.md": "---\nname: " + prefix + "-skill\ndescription: d\n---\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	add(mine, skill)
	archived := seed(t, api, fakeapi.Agents, "", map[string]any{"name": prefix + "-archived", "model": "m"})
	if err := api.Archive(archived); err != nil {
		t.Fatal(err)
	}

	removed, err := ws.sweep(testContext(t), prefix)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var ids []string
	for _, s := range removed {
		ids = append(ids, s.id)
	}
	// One page per object and one empty page per list at most; more than one
	// list per kind proves the cursor was followed.
	if lists <= 7 {
		t.Errorf("the sweep made %d list requests; with a page size of 1 it must follow next_page", lists)
	}
	for id := range mine {
		if !slices.Contains(ids, id) {
			t.Errorf("sweep did not remove %s", id)
		}
		if !api.Archived(id) && !api.Deleted(id) {
			t.Errorf("%s is neither archived nor deleted", id)
		}
	}
	for id := range others {
		if api.Archived(id) || api.Deleted(id) {
			t.Errorf("sweep removed %s, which the run did not make", id)
		}
	}
	if !api.Deleted(archivedEnv) {
		t.Error("sweep left the run's archived environment")
	}
	if slices.Contains(ids, archived) {
		t.Error("sweep archived an agent already archived")
	}
	if slices.Contains(ids, archivedDeploy) {
		t.Error("sweep archived a deployment already archived")
	}
	for _, r := range api.Requests() {
		if r.Method == http.MethodPost && r.ID != "" && strings.HasSuffix(r.Path, "/archive") &&
			r.Kind != fakeapi.Agents && r.Kind != fakeapi.Deployments {
			t.Errorf("sweep archived a %s instead of deleting it: %s", r.Kind, r)
		}
	}
}

// get decodes the object, reports a deleted one as errGone, and the
// fingerprint moves with a write and not otherwise.
func TestGetAndFingerprint(t *testing.T) {
	api, ws := newFakeWorkspace(t)
	ctx := testContext(t)
	vault := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": "v"})
	cred := seed(t, api, fakeapi.Credentials, vault, map[string]any{"display_name": "c",
		"auth": map[string]any{"type": "static_bearer", "token": "fake-token-2222-2222", "mcp_server_url": "https://mcp.invalid/g"}})
	obj, err := ws.get(ctx, kCredential, vault, cred)
	if err != nil {
		t.Fatal(err)
	}
	if obj["display_name"] != "c" || obj["vault_id"] != vault {
		t.Errorf("credential = %v", obj)
	}
	agent := seed(t, api, fakeapi.Agents, "", map[string]any{"name": "a", "model": "m"})
	first, err := ws.fingerprint(ctx, kAgent, "", agent)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := ws.fingerprint(ctx, kAgent, "", agent); again != first {
		t.Errorf("fingerprint moved with no write: %q, then %q", first, again)
	}
	time.Sleep(2 * time.Millisecond)
	if err := api.Edit(agent, map[string]any{"system": "edited elsewhere"}); err != nil {
		t.Fatal(err)
	}
	if moved, _ := ws.fingerprint(ctx, kAgent, "", agent); moved == first {
		t.Errorf("fingerprint %q did not move with a write", moved)
	}
	if _, err := ws.client.Beta.Vaults.Delete(ctx, vault, anthropic.BetaVaultDeleteParams{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.get(ctx, kVault, "", vault); !errors.Is(err, errGone) {
		t.Errorf("get of a deleted vault = %v, want errGone", err)
	}
	if fp, _ := ws.fingerprint(ctx, kVault, "", vault); fp != "gone" {
		t.Errorf("fingerprint of a deleted vault = %q, want gone", fp)
	}
}

// newMCPAgent makes an agent with the server and a toolset that uses it, and
// credentialsNamed finds a credential by its display name in its vault only.
func TestNewMCPAgentAndCredentialsNamed(t *testing.T) {
	api, ws := newFakeWorkspace(t)
	ctx := testContext(t)
	id, err := ws.newMCPAgent(ctx, mcpAgent{name: "seeded", model: "m", system: "s", server: mcpServerName,
		url: "https://mcp.invalid/seeded"})
	if err != nil {
		t.Fatal(err)
	}
	obj, _ := api.Get(id)
	if mcpServer(obj) == nil {
		t.Errorf("the agent has no MCP server named %s: %v", mcpServerName, obj["mcp_servers"])
	}
	tools, _ := obj["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["mcp_server_name"] != mcpServerName {
		t.Errorf("tools = %v, want one mcp_toolset of %s", tools, mcpServerName)
	}
	vault := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": "v"})
	other := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": "w"})
	cred := seed(t, api, fakeapi.Credentials, vault, map[string]any{"display_name": "c",
		"auth": map[string]any{"type": "static_bearer", "token": "fake-token-3333-3333", "mcp_server_url": "https://mcp.invalid/n"}})
	if got, err := ws.credentialsNamed(ctx, vault, "c"); err != nil || !slices.Equal(got, []string{cred}) {
		t.Errorf("credentialsNamed(vault) = %v, %v; want [%s]", got, err, cred)
	}
	if got, err := ws.credentialsNamed(ctx, other, "c"); err != nil || len(got) != 0 {
		t.Errorf("credentialsNamed(other) = %v, %v; want none", got, err)
	}
}

// The workspace reads nothing from the environment: a base URL or a token
// there does not move or change its calls.
func TestWorkspaceIgnoresTheEnvironment(t *testing.T) {
	var strayCalls int
	stray := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		strayCalls++
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(stray.Close)
	t.Setenv("ANTHROPIC_BASE_URL", stray.URL)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "fake-token-4444-4444")
	var auth []string
	api := fakeapi.New()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization")+r.Header.Get("X-Api-Key"))
		api.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ws := newWorkspace(testAPIKey, srv.URL)
	if _, err := ws.sweep(testContext(t), "none-"); err != nil {
		t.Fatal(err)
	}
	if strayCalls != 0 {
		t.Errorf("%d calls went to ANTHROPIC_BASE_URL", strayCalls)
	}
	for _, a := range auth {
		if strings.Contains(a, "fake-token-4444-4444") || !strings.Contains(a, testAPIKey) {
			t.Errorf("a call authenticated with %q, want the given key alone", a)
		}
	}
}

// scope names the key's kind from its prefix, the scope headers seen (never
// their values) and the 401 and 403 answers.
func TestScope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("anthropic-workspace-id", "wrkspc_0000_0000_0000")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"permission_error","message":"no"}}`))
	}))
	t.Cleanup(srv.Close)
	ws := newWorkspace(testAPIKey, srv.URL)
	_, _ = ws.get(testContext(t), kVault, "", "vlt_fake")
	got := ws.scope(testAPIKey)
	for _, want := range []string{"workspace API key", "anthropic-workspace-id (values not shown)", "401/403 answers to the livecheck's own calls: 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("scope = %q, want it to say %q", got, want)
		}
	}
	if strings.Contains(got, "wrkspc_0000_0000_0000") || strings.Contains(got, testAPIKey) {
		t.Errorf("scope = %q shows a header value or the key", got)
	}
	if got := ws.scope("sk-ant-admin01-0000-0000-0000"); !strings.Contains(got, "Admin API key") {
		t.Errorf("scope of an admin key = %q", got)
	}
	for key, want := range map[string]string{
		"sk-ant-oat01-0000-0000-0000": "an OAuth access token (sk-ant-oat...)",
		"sk-ant-xyz00-0000-0000-0000": "an sk-ant- key of a kind not recognised (workspace or admin key not determined)",
		"fake-0000-0000-0000":         "key prefix not recognised (workspace or admin key not determined)",
	} {
		got := ws.scope(redacted(key))
		if !strings.HasPrefix(got, want+";") {
			t.Errorf("scope of %q = %q, want it to start %q", key, got, want)
		}
		if strings.Contains(got, "0000") || strings.Contains(got, "xyz") {
			t.Errorf("scope of %q = %q shows part of the key", key, got)
		}
	}
}

// An API error's text carries the workspace's ID, and the body can echo what a
// request sent or quote another workspace ID: the report, printing through the run's scrubber, shows
// neither, nor the key, in a result, a log line or the summary.
func TestErrorsAreScrubbed(t *testing.T) {
	const (
		workspaceHeader = "wrkspc_0000_0000_0000"
		workspaceInBody = "wrkspc_1111_1111_1111"
		value           = "fake-value-0000-0000"
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("anthropic-workspace-id", workspaceHeader)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"permission_error","message":"` + testAPIKey +
			` may not read ` + value + ` in ` + workspaceInBody + `"}}`))
	}))
	t.Cleanup(srv.Close)
	_, err := newWorkspace(testAPIKey, srv.URL).get(testContext(t), kVault, "", "vlt_fake")
	if err == nil || !strings.Contains(err.Error(), workspaceHeader) || !strings.Contains(err.Error(), value) ||
		!strings.Contains(err.Error(), workspaceInBody) {
		t.Fatalf("the API's error = %v; this test needs one that holds the workspace IDs and the value", err)
	}
	var out bytes.Buffer
	rep := newReport(newScrubber(&out, testAPIKey, value, ""))
	rep.record("vault", time.Now(), err)
	rep.logf("vault", "retrying after %v", err)
	rep.summary()
	for _, leak := range []string{workspaceHeader, workspaceInBody, value, testAPIKey} {
		if strings.Contains(out.String(), leak) {
			t.Errorf("the report shows %q:\n%s", leak, out.String())
		}
	}
	if !strings.Contains(out.String(), "Workspace-ID: [redacted]") {
		t.Errorf("the report does not show the redacted ID:\n%s", out.String())
	}
}
