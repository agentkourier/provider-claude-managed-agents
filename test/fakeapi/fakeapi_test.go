// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package fakeapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"
)

type client struct {
	t   *testing.T
	url string
}

func newClient(t *testing.T, opts ...Option) (*Server, *client) {
	t.Helper()
	opts = append(opts, WithUnexpectedHook(func(m, p string) { t.Errorf("unexpected %s %s", m, p) }))
	s := New(opts...)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return s, &client{t: t, url: srv.URL}
}

func (c *client) do(method, path, contentType string, body []byte) (int, map[string]any) {
	c.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, c.url+path, bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (c *client) json(method, path string, in any) (int, map[string]any) {
	c.t.Helper()
	var b []byte
	if in != nil {
		var err error
		if b, err = json.Marshal(in); err != nil {
			c.t.Fatal(err)
		}
	}
	return c.do(method, path, "application/json", b)
}

func (c *client) okJSON(method, path string, in any) map[string]any {
	c.t.Helper()
	return mustOK(c.t, method, path)(c.json(method, path, in))
}

func (c *client) okDo(method, path, contentType string, body []byte) map[string]any {
	c.t.Helper()
	return mustOK(c.t, method, path)(c.do(method, path, contentType, body))
}

func mustOK(t *testing.T, method, path string) func(int, map[string]any) map[string]any {
	return func(code int, out map[string]any) map[string]any {
		t.Helper()
		if code != http.StatusOK {
			t.Fatalf("%s %s: status %d, body %v", method, path, code, out)
		}
		return out
	}
}

func TestAgentLifecycle(t *testing.T) {
	s, c := newClient(t)
	a := c.okJSON("POST", "/v1/agents", map[string]any{"name": "a", "model": "claude-fake"})
	id := a["id"].(string)
	if a["version"] != 1.0 || a["archived_at"] != nil {
		t.Fatalf("new agent = %v", a)
	}
	if m := a["model"].(map[string]any); m["id"] != "claude-fake" || m["speed"] != "standard" {
		t.Errorf("model = %v, want an object with the default speed", m)
	}
	if ei := a["execution_identity"].(map[string]any); ei["type"] != "service_account" {
		t.Errorf("execution_identity = %v", ei)
	}

	// The update body's version decodes as a float64; it must match.
	u := c.okJSON("POST", "/v1/agents/"+id, map[string]any{"system": "s", "version": 1})
	if u["version"] != 2.0 || u["system"] != "s" {
		t.Errorf("updated agent = %v", u)
	}
	if code, out := c.json("POST", "/v1/agents/"+id, map[string]any{"system": "t", "version": 1}); code != http.StatusConflict {
		t.Errorf("stale version: status %d %v, want 409", code, out)
	}

	c.okJSON("POST", "/v1/agents/"+id+"/archive", nil)
	g := c.okJSON("GET", "/v1/agents/"+id, nil)
	if g["archived_at"] == nil {
		t.Errorf("archived agent's GET = %v, want archived_at kept", g)
	}
	if !s.Archived(id) {
		t.Error("Archived() = false")
	}
	if got := s.Writes(Agents); got != 4 {
		t.Errorf("Writes(agents) = %d, want 4 (create, update, refused update, archive)", got)
	}
	if got := s.ObjectReads(id); got != 1 {
		t.Errorf("ObjectReads = %d, want 1", got)
	}
}

func TestCredentialWriteOnly(t *testing.T) {
	var logged []string
	s, c := newClient(t, WithRequestHook(func(r Request) { logged = append(logged, r.String()) }))
	v := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})
	vid := v["id"].(string)
	const token, url = "tok-secret-1", "https://mcp.example.test/secret-path"
	cr := c.okJSON("POST", "/v1/vaults/"+vid+"/credentials", map[string]any{
		"auth": map[string]any{"type": "static_bearer", "token": token, "mcp_server_url": url},
	})
	id := cr["id"].(string)
	if auth := cr["auth"].(map[string]any); auth["token"] != nil || auth["mcp_server_url"] != url {
		t.Errorf("auth = %v, want no token and the URL", auth)
	}
	if !s.WriteOnlyEquals(id, "auth.token", token) {
		t.Error("WriteOnlyEquals(auth.token) = false")
	}
	c.okJSON("POST", "/v1/vaults/"+vid+"/credentials/"+id, map[string]any{
		"auth": map[string]any{"type": "static_bearer", "token": "tok-secret-2"},
	})
	if !s.WriteOnlyEquals(id, "auth.token", "tok-secret-2") {
		t.Error("the update did not store the new token")
	}
	g := c.okJSON("GET", "/v1/vaults/"+vid+"/credentials/"+id, nil)
	if auth := g["auth"].(map[string]any); auth["mcp_server_url"] != url || auth["token"] != nil {
		t.Errorf("auth after an update = %v, want the URL kept and no token", auth)
	}
	if code, _ := c.json("GET", "/v1/vaults/vlt_other/credentials/"+id, nil); code != http.StatusNotFound {
		t.Errorf("credential under another vault: status %d, want 404", code)
	}

	reqs := s.Requests()
	if reqs[1].Fields["auth.token"] != Set || reqs[1].Fields["auth.mcp_server_url"] != Set {
		t.Errorf("create's fields = %v, want auth.token and auth.mcp_server_url <set>", reqs[1].Fields)
	}
	for _, l := range logged {
		if strings.Contains(l, "tok-secret") || strings.Contains(l, "secret-path") {
			t.Errorf("log line holds a sensitive value: %s", l)
		}
	}
}

func TestEnvironmentDefaults(t *testing.T) {
	_, c := newClient(t)
	e := c.okJSON("POST", "/v1/environments", map[string]any{"name": "e"})
	cfg := e["config"].(map[string]any)
	if cfg["type"] != "cloud" || cfg["networking"].(map[string]any)["type"] != "unrestricted" {
		t.Errorf("default config = %v", cfg)
	}
	id := e["id"].(string)
	u := c.okJSON("POST", "/v1/environments/"+id, map[string]any{"config": map[string]any{
		"type": "cloud", "packages": map[string]any{"pip": []any{"pandas"}},
	}})
	cfg = u["config"].(map[string]any)
	if cfg["networking"].(map[string]any)["type"] != "unrestricted" {
		t.Errorf("an update without networking dropped it: %v", cfg)
	}
	if pkgs := cfg["packages"].(map[string]any); len(pkgs["pip"].([]any)) != 1 || pkgs["apt"] == nil {
		t.Errorf("packages = %v", pkgs)
	}
	c.okJSON("DELETE", "/v1/environments/"+id, nil)
	if code, _ := c.json("GET", "/v1/environments/"+id, nil); code != http.StatusNotFound {
		t.Errorf("deleted environment: status %d, want 404", code)
	}
}

func skillUpload(t *testing.T, displayName string, files map[string]string) (string, []byte) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for p, content := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="files[]"; filename="`+p+`"`)
		w, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(content))
	}
	if displayName != "" {
		_ = mw.WriteField("display_name", displayName)
	}
	_ = mw.Close()
	return mw.FormDataContentType(), b.Bytes()
}

func TestSkillVersions(t *testing.T) {
	s, c := newClient(t)
	md := "---\nname: triage\ndescription: Triage.\n---\nbody\n"
	ct, body := skillUpload(t, "Triage", map[string]string{"triage/SKILL.md": md, "triage/notes.md": "one"})
	sk := c.okDo("POST", "/v1/skills", ct, body)
	id := sk["id"].(string)
	if sk["display_name"] != "Triage" || sk["latest_version_id"] == "" {
		t.Fatalf("skill = %v", sk)
	}
	ct, body = skillUpload(t, "", map[string]string{"triage/SKILL.md": md, "triage/notes.md": "two"})
	v := c.okDo("POST", "/v1/skills/"+id+"/versions", ct, body)
	g := c.okJSON("GET", "/v1/skills/"+id, nil)
	if g["latest_version_id"] != v["id"] {
		t.Errorf("latest_version_id = %v, want %v", g["latest_version_id"], v["id"])
	}
	if got := s.SkillFiles(id)["triage/notes.md"]; got != "two" {
		t.Errorf("latest notes.md = %q", got)
	}
	ct, body = skillUpload(t, "", map[string]string{"other/SKILL.md": "---\nname: other\n---\n"})
	if code, _ := c.do("POST", "/v1/skills/"+id+"/versions", ct, body); code != http.StatusBadRequest {
		t.Errorf("a version with another name: status %d, want 400", code)
	}
	ct, body = skillUpload(t, "", map[string]string{"x/README.md": "no manifest"})
	if code, _ := c.do("POST", "/v1/skills", ct, body); code != http.StatusBadRequest {
		t.Errorf("an upload with no SKILL.md: status %d, want 400", code)
	}
	if err := s.PublishSkillVersion(id, map[string]string{"triage/SKILL.md": md}); err != nil {
		t.Fatal(err)
	}
	if got := s.SkillVersions(id); got != 3 {
		t.Errorf("SkillVersions = %d, want 3", got)
	}
	if got := s.ObjectWrites(id); got != 3 {
		t.Errorf("ObjectWrites = %d, want 3 (create, version, refused version); controls are not writes", got)
	}
}

func TestControls(t *testing.T) {
	s, c := newClient(t)
	id, err := s.Seed(MemoryStores, "", map[string]any{"name": "m"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Edit(id, map[string]any{"description": "console"}); err != nil {
		t.Fatal(err)
	}
	c.okJSON("POST", "/_fake/edit/"+id, map[string]any{"name": "renamed"})
	g := c.okJSON("GET", "/v1/memory_stores/"+id, nil)
	if g["description"] != "console" || g["name"] != "renamed" {
		t.Errorf("after edits = %v", g)
	}
	c.okJSON("POST", "/_fake/archive/"+id, nil)
	if !s.Archived(id) {
		t.Error("archive control did not archive")
	}
	if got := s.Writes(MemoryStores); got != 0 {
		t.Errorf("Writes = %d, want 0: seeds and controls are not writes", got)
	}
	if code, _ := c.json("POST", "/_fake/archive/nope", nil); code != http.StatusNotFound {
		t.Errorf("archive of an unknown ID: status %d, want 404", code)
	}
}

func TestHoldBeforeCommitDropsAbandonedCreate(t *testing.T) {
	s, c := newClient(t)
	h := s.HoldCreates(Agents, false)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b, _ := json.Marshal(map[string]any{"name": "a", "model": "m"})
		req, _ := http.NewRequestWithContext(ctx, "POST", c.url+"/v1/agents", bytes.NewReader(b))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	waitClosed(t, h.Arrived())
	cancel()
	<-done
	waitFor(t, func() bool { return len(s.Requests()) == 1 })
	if r := s.Requests()[0]; !r.Dropped {
		t.Errorf("request = %+v, want dropped", r)
	}
	if got := len(s.Objects(Agents)); got != 0 {
		t.Errorf("%d agents, want 0", got)
	}
	// The hold was used up: the next create goes through.
	c.okJSON("POST", "/v1/agents", map[string]any{"name": "a", "model": "m"})
}

func TestHoldAfterCommitCreates(t *testing.T) {
	s, c := newClient(t)
	h := s.HoldCreates(Agents, true)
	type result struct {
		out map[string]any
		err error
	}
	done := make(chan result, 1)
	// The goroutine reports to the test rather than failing it: t.Fatal
	// must run on the test's own goroutine.
	go func() {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, c.url+"/v1/agents",
			strings.NewReader(`{"name":"a","model":"m"}`))
		if err != nil {
			done <- result{err: err}
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer func() { _ = resp.Body.Close() }()
		var out map[string]any
		err = json.NewDecoder(resp.Body).Decode(&out)
		done <- result{out, err}
	}()
	waitClosed(t, h.Arrived())
	if got := len(s.Objects(Agents)); got != 1 {
		t.Errorf("%d agents while held, want 1", got)
	}
	h.Release()
	if r := <-done; r.err != nil || r.out["id"] == nil {
		t.Errorf("released create = %v, %v", r.out, r.err)
	}
}

func waitClosed(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for range 500 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

// TestRefuseEchoesTheBody refuses the writes that name one object with a 400
// whose message quotes the request body, as an API that echoes what it was
// sent would, so a test can check the provider never shows the echo. The log
// keeps only <set>, and undo ends the refusal.
func TestRefuseEchoesTheBody(t *testing.T) {
	var logged []string
	s, c := newClient(t, WithRequestHook(func(r Request) { logged = append(logged, r.String()) }))
	v := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})
	path := "/v1/vaults/" + v["id"].(string) + "/credentials"
	const token = "tok-echoed-0000"
	body := map[string]any{"display_name": "refused", "auth": map[string]any{"type": "static_bearer", "token": token}}

	undo := s.Refuse("refused")
	code, out := c.json("POST", path, body)
	if code != http.StatusBadRequest {
		t.Fatalf("refused create: status %d, want 400", code)
	}
	msg, _ := out["error"].(map[string]any)["message"].(string)
	if !strings.HasPrefix(msg, RefusalPrefix) || !strings.Contains(msg, token) {
		t.Errorf("refusal message = %q, want it to start with %q and echo the token", msg, RefusalPrefix)
	}
	if got := len(s.Objects(Credentials)); got != 0 {
		t.Errorf("%d credentials after a refused create, want 0", got)
	}
	// Other names go through while it holds.
	c.okJSON("POST", path, map[string]any{"display_name": "other", "auth": map[string]any{"type": "static_bearer"}})

	undo()
	id := c.okJSON("POST", path, body)["id"].(string)

	// An update of an object with the refused name is refused too, though
	// its body names nothing.
	undo = s.Refuse("refused")
	code, out = c.json("POST", path+"/"+id, map[string]any{"auth": map[string]any{"type": "static_bearer", "token": token}})
	msg, _ = out["error"].(map[string]any)["message"].(string)
	if code != http.StatusBadRequest || !strings.Contains(msg, token) {
		t.Errorf("refused update: %d %q, want 400 echoing the token", code, msg)
	}
	undo()
	for _, l := range logged {
		if strings.Contains(l, token) {
			t.Errorf("log line holds the token: %s", l)
		}
	}
	if r := s.Requests()[1]; r.Status != http.StatusBadRequest || r.Fields["auth.token"] != Set {
		t.Errorf("refused request's record = %s, want 400 with auth.token=<set>", r)
	}
}

// TestCredentialAuthMergesDeeply updates one field of an mcp_oauth
// credential's refresh: the API keeps the fields the update leaves out, at
// every level, and the update's write-only values replace the stored ones.
func TestCredentialAuthMergesDeeply(t *testing.T) {
	s, c := newClient(t)
	v := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})
	path := "/v1/vaults/" + v["id"].(string) + "/credentials"
	cr := c.okJSON("POST", path, map[string]any{"auth": map[string]any{
		"type": "mcp_oauth", "mcp_server_url": "https://mcp.example.test/", "access_token": "at-one",
		"refresh": map[string]any{
			"client_id": "client", "token_endpoint": "https://auth.example.test/token", "refresh_token": "rt-one",
			"token_endpoint_auth": map[string]any{"type": "none"},
		},
	}})
	id := cr["id"].(string)
	auth := cr["auth"].(map[string]any)
	if _, ok := auth["expires_at"]; !ok {
		t.Errorf("mcp_oauth auth = %v, want expires_at filled", auth)
	}
	if _, ok := auth["refresh"].(map[string]any)["scope"]; !ok {
		t.Errorf("refresh = %v, want scope filled", auth["refresh"])
	}

	u := c.okJSON("POST", path+"/"+id, map[string]any{"auth": map[string]any{
		"type": "mcp_oauth", "refresh": map[string]any{"refresh_token": "rt-two"},
	}})
	refresh := u["auth"].(map[string]any)["refresh"].(map[string]any)
	if refresh["client_id"] != "client" || refresh["token_endpoint"] != "https://auth.example.test/token" ||
		refresh["token_endpoint_auth"].(map[string]any)["type"] != "none" {
		t.Errorf("refresh after an update of refresh_token alone = %v, want its other fields kept", refresh)
	}
	if !s.WriteOnlyEquals(id, "auth.refresh.refresh_token", "rt-two") || !s.WriteOnlyEquals(id, "auth.access_token", "at-one") {
		t.Error("write-only values after the update: want the new refresh token and the first access token")
	}

}

// TestCredentialImmutableFieldsRefusedOnUpdate: the API's update parameters
// have none of the fields fixed at create.
func TestCredentialImmutableFieldsRefusedOnUpdate(t *testing.T) {
	_, c := newClient(t)
	v := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})
	path := "/v1/vaults/" + v["id"].(string) + "/credentials"
	oauth := c.okJSON("POST", path, map[string]any{"auth": map[string]any{
		"type": "mcp_oauth", "mcp_server_url": "https://mcp.example.test/", "access_token": "at-one",
		"refresh": map[string]any{"client_id": "client", "token_endpoint": "https://auth.example.test/token",
			"refresh_token": "rt-one", "token_endpoint_auth": map[string]any{"type": "none"}},
	}})["id"].(string)
	variable := c.okJSON("POST", path, map[string]any{"auth": map[string]any{
		"type": "environment_variable", "secret_name": "E2E_SECRET", "secret_value": "sv-one",
		"networking": map[string]any{"type": "unrestricted"},
	}})["id"].(string)
	for _, tc := range []struct {
		id, field string
		auth      map[string]any
	}{
		{oauth, "auth.mcp_server_url", map[string]any{"type": "mcp_oauth", "mcp_server_url": "https://mcp.example.test/"}},
		{oauth, "auth.refresh.client_id", map[string]any{"type": "mcp_oauth", "refresh": map[string]any{"client_id": "other"}}},
		{oauth, "auth.refresh.token_endpoint", map[string]any{"type": "mcp_oauth",
			"refresh": map[string]any{"token_endpoint": "https://auth.example.test/other"}}},
		{variable, "auth.secret_name", map[string]any{"type": "environment_variable", "secret_name": "OTHER"}},
	} {
		code, out := c.json("POST", path+"/"+tc.id, map[string]any{"auth": tc.auth})
		if msg := fmt.Sprint(out["error"]); code != http.StatusBadRequest || !strings.Contains(msg, tc.field) {
			t.Errorf("update sending %s: %d %s, want 400 naming it", tc.field, code, msg)
		}
	}
}

// TestBodiesRefused: a union object or union array element without a type,
// and a null array element, are refused, on create and on update.
func TestBodiesRefused(t *testing.T) {
	_, c := newClient(t)
	agent := c.okJSON("POST", "/v1/agents", map[string]any{"name": "a", "model": "m"})["id"].(string)
	for _, tc := range []struct {
		name, path string
		body       map[string]any
	}{
		{"create: multiagent without type", "/v1/agents", map[string]any{"name": "b", "model": "m",
			"multiagent": map[string]any{"agents": []any{}}}},
		{"create: coordinator agent without type", "/v1/agents", map[string]any{"name": "b", "model": "m",
			"multiagent": map[string]any{"type": "coordinator", "agents": []any{map[string]any{}}}}},
		{"create: environment config without type", "/v1/environments", map[string]any{"name": "e",
			"config": map[string]any{"networking": map[string]any{"type": "unrestricted"}}}},
		{"update: null agent", "/v1/agents/" + agent, map[string]any{
			"multiagent": map[string]any{"type": "coordinator", "agents": []any{nil}}}},
		{"update: null tool", "/v1/agents/" + agent, map[string]any{"tools": []any{nil}}},
		{"create: URL MCP server without url", "/v1/agents", map[string]any{"name": "b", "model": "m",
			"mcp_servers": []any{map[string]any{"type": "url", "name": "docs"}}}},
		{"update: URL MCP server without url", "/v1/agents/" + agent, map[string]any{
			"mcp_servers": []any{map[string]any{"type": "url", "name": "docs"}}}},
		{"update: url source without type", "/v1/agents/" + agent, map[string]any{"tools": []any{map[string]any{
			"type": "agent_toolset_20260401", "configs": []any{map[string]any{"name": "web_fetch", "type": "web_fetch",
				"url_sources": map[string]any{"client_tool_results": map[string]any{}}}}}}}},
	} {
		if code, out := c.json("POST", tc.path, tc.body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v, want 400", tc.name, code, out)
		}
	}
	// Arrays of typed union elements go through.
	c.okJSON("POST", "/v1/agents/"+agent, map[string]any{
		"mcp_servers": []any{map[string]any{"type": "url", "name": "docs", "url": "https://mcp.example.test/"}},
		"tools":       []any{map[string]any{"type": "mcp_toolset", "mcp_server_name": "docs"}},
	})
	if got := c.okJSON("GET", "/v1/agents/"+agent, nil)["multiagent"]; got != nil {
		t.Errorf("multiagent = %v after refused updates, want unchanged null", got)
	}
}

// TestCredentialNetworkingReplacedWhole: an update's networking replaces the
// stored one; it is not merged into it.
func TestCredentialNetworkingReplacedWhole(t *testing.T) {
	_, c := newClient(t)
	v := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})
	path := "/v1/vaults/" + v["id"].(string) + "/credentials"
	id := c.okJSON("POST", path, map[string]any{"auth": map[string]any{
		"type": "environment_variable", "secret_name": "E2E_SECRET", "secret_value": "sv-one",
		"networking": map[string]any{"type": "limited", "allowed_hosts": []any{"a.example.test"}, "extra": true},
	}})["id"].(string)
	u := c.okJSON("POST", path+"/"+id, map[string]any{"auth": map[string]any{
		"type": "environment_variable", "networking": map[string]any{"type": "limited", "allowed_hosts": []any{"b.example.test"}},
	}})
	net := u["auth"].(map[string]any)["networking"].(map[string]any)
	if _, kept := net["extra"]; kept || fmt.Sprint(net["allowed_hosts"]) != "[b.example.test]" {
		t.Errorf("networking after the update = %v, want only the update's", net)
	}
}

// TestCredentialNetworkingKeptOnNullOrOmitted: an update that sends null
// networking, or none, keeps the stored networking, as a run against the real
// API showed.
func TestCredentialNetworkingKeptOnNullOrOmitted(t *testing.T) {
	_, c := newClient(t)
	v := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})
	path := "/v1/vaults/" + v["id"].(string) + "/credentials"
	id := c.okJSON("POST", path, map[string]any{"auth": map[string]any{
		"type": "environment_variable", "secret_name": "E2E_SECRET", "secret_value": "sv-one",
		"networking": map[string]any{"type": "limited", "allowed_hosts": []any{"a.example.test"}},
	}})["id"].(string)
	for name, auth := range map[string]map[string]any{
		"null":    {"type": "environment_variable", "networking": nil},
		"omitted": {"type": "environment_variable", "secret_value": "sv-two"},
	} {
		u := c.okJSON("POST", path+"/"+id, map[string]any{"auth": auth})
		net, _ := u["auth"].(map[string]any)["networking"].(map[string]any)
		if net["type"] != "limited" || fmt.Sprint(net["allowed_hosts"]) != "[a.example.test]" {
			t.Errorf("networking after an update with networking %s = %v, want the stored one kept", name, net)
		}
	}
}

// TestUnexpectedRequestLogged: a request no route serves is logged, and goes
// to both hooks.
func TestUnexpectedRequestLogged(t *testing.T) {
	var mu sync.Mutex
	var hooked []Request
	var unexpected []string
	s := New(WithRequestHook(func(r Request) { mu.Lock(); hooked = append(hooked, r); mu.Unlock() }),
		WithUnexpectedHook(func(m, p string) { mu.Lock(); unexpected = append(unexpected, m+" "+p); mu.Unlock() }))
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := &client{t: t, url: srv.URL}
	if code, _ := c.json("GET", "/v1/unknown", nil); code != http.StatusNotFound {
		t.Errorf("status %d, want 404", code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(unexpected) != 1 || len(hooked) != 1 || !hooked[0].Unexpected || len(s.Requests()) != 1 {
		t.Errorf("unexpected hook %v, request hook %v, log %v; want the one request in each", unexpected, hooked, s.Requests())
	}
}

func TestEnvironmentDescriptionIsAString(t *testing.T) {
	_, c := newClient(t)
	if got := c.okJSON("POST", "/v1/environments", map[string]any{"name": "e"})["description"]; got != "" {
		t.Errorf("description = %#v, want an empty string", got)
	}
}

func TestCredentialEnvironmentVariableDefaults(t *testing.T) {
	_, c := newClient(t)
	v := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})
	cr := c.okJSON("POST", "/v1/vaults/"+v["id"].(string)+"/credentials", map[string]any{"auth": map[string]any{
		"type": "environment_variable", "secret_name": "E2E_SECRET", "secret_value": "sv-one",
		"networking": map[string]any{"type": "unrestricted"},
	}})
	auth := cr["auth"].(map[string]any)
	loc, _ := auth["injection_location"].(map[string]any)
	if loc["body"] != true || loc["header"] != true || auth["secret_value"] != nil {
		t.Errorf("environment_variable auth = %v, want injection_location body and header and no secret_value", auth)
	}
	cr = c.okJSON("POST", "/v1/vaults/"+v["id"].(string)+"/credentials", map[string]any{"auth": map[string]any{
		"type": "environment_variable", "secret_name": "E2E_HEADER", "secret_value": "sv-one",
		"networking": map[string]any{"type": "unrestricted"}, "injection_location": map[string]any{"header": true},
	}})
	if loc := cr["auth"].(map[string]any)["injection_location"].(map[string]any); loc["body"] != false || loc["header"] != true {
		t.Errorf("injection_location = %v for header alone, want body false", loc)
	}
}

func TestMultiagentDefaults(t *testing.T) {
	_, c := newClient(t)
	a := c.okJSON("POST", "/v1/agents", map[string]any{"name": "a", "model": "m", "multiagent": map[string]any{
		"type": "multiagent_20261001", "subagents": map[string]any{"type": "enabled", "inline_agents": "enabled"},
	}})
	m := a["multiagent"].(map[string]any)
	for k, want := range map[string]string{"advisor": "disabled", "subagents": "enabled", "workflows": "disabled"} {
		if got := m[k].(map[string]any)["type"]; got != want {
			t.Errorf("multiagent.%s.type = %v, want %s", k, got, want)
		}
	}
}

// TestList: a collection GET lists the kind's live objects, in their vault for
// credentials, oldest first; archived ones only with include_archived, and
// deleted ones never.
func TestList(t *testing.T) {
	s, c := newClient(t)
	first := c.okJSON("POST", "/v1/agents", map[string]any{"name": "first", "model": "m"})["id"].(string)
	second := c.okJSON("POST", "/v1/agents", map[string]any{"name": "second", "model": "m"})["id"].(string)
	if err := s.Archive(second); err != nil {
		t.Fatal(err)
	}
	ids := func(out map[string]any) []string {
		var got []string
		for _, o := range out["data"].([]any) {
			got = append(got, o.(map[string]any)["id"].(string))
		}
		return got
	}
	if got := ids(c.okJSON("GET", "/v1/agents", nil)); fmt.Sprint(got) != fmt.Sprint([]string{first}) {
		t.Errorf("agents = %v, want only the live %s", got, first)
	}
	if got := ids(c.okJSON("GET", "/v1/agents?include_archived=true", nil)); fmt.Sprint(got) != fmt.Sprint([]string{first, second}) {
		t.Errorf("agents with include_archived = %v, want %s then %s", got, first, second)
	}

	v := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})["id"].(string)
	other := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "other"})["id"].(string)
	cred := c.okJSON("POST", "/v1/vaults/"+v+"/credentials", map[string]any{"auth": map[string]any{
		"type": "static_bearer", "token": "fake-token-0000-0000", "mcp_server_url": "https://mcp.invalid/list",
	}})["id"].(string)
	if got := ids(c.okJSON("GET", "/v1/vaults/"+v+"/credentials", nil)); fmt.Sprint(got) != fmt.Sprint([]string{cred}) {
		t.Errorf("credentials of %s = %v, want [%s]", v, got, cred)
	}
	if got := ids(c.okJSON("GET", "/v1/vaults/"+other+"/credentials", nil)); len(got) != 0 {
		t.Errorf("credentials of %s = %v, want none", other, got)
	}
	c.okJSON("DELETE", "/v1/vaults/"+other, nil)
	if got := ids(c.okJSON("GET", "/v1/vaults", nil)); fmt.Sprint(got) != fmt.Sprint([]string{v}) {
		t.Errorf("vaults = %v, want only %s", got, v)
	}
	if code, _ := c.json("GET", "/v1/vaults/"+other+"/credentials", nil); code != http.StatusNotFound {
		t.Errorf("credentials of a deleted vault: status %d, want 404", code)
	}
}

// TestListPages: a list takes limit, or the WithPageSize size, a page, and
// next_page leads through the rest; the last page's is null.
func TestListPages(t *testing.T) {
	_, c := newClient(t, WithPageSize(2))
	var want []string
	for i := range 5 {
		want = append(want, c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": fmt.Sprint(i)})["id"].(string))
	}
	walk := func(path string) (got []string, pages int) {
		next := ""
		for {
			p := path
			if next != "" {
				p += map[bool]string{true: "&", false: "?"}[strings.Contains(path, "?")] + "page=" + next
			}
			out := c.okJSON("GET", p, nil)
			pages++
			for _, o := range out["data"].([]any) {
				got = append(got, o.(map[string]any)["id"].(string))
			}
			if out["next_page"] == nil {
				return got, pages
			}
			next = out["next_page"].(string)
		}
	}
	if got, pages := walk("/v1/vaults"); fmt.Sprint(got) != fmt.Sprint(want) || pages != 3 {
		t.Errorf("by the default size: %v in %d pages, want %v in 3", got, pages, want)
	}
	if got, pages := walk("/v1/vaults?limit=4"); fmt.Sprint(got) != fmt.Sprint(want) || pages != 2 {
		t.Errorf("by limit=4: %v in %d pages, want %v in 2", got, pages, want)
	}
	if code, _ := c.json("GET", "/v1/vaults?page=vlt_none", nil); code != http.StatusBadRequest {
		t.Errorf("an unknown cursor: status %d, want 400", code)
	}
}

// TestCredentialMCPServerURLUniqueInVault: a second create in a vault for an
// MCP server URL another credential of the vault has is refused with 409 and
// the API's message, as a run against the real API showed. Seed is refused the
// same way.
func TestCredentialMCPServerURLUniqueInVault(t *testing.T) {
	s, c := newClient(t)
	vault := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})["id"].(string)
	path := "/v1/vaults/" + vault + "/credentials"
	c.okJSON("POST", path, bearerFor("https://mcp.example.test/one"))
	code, out := c.json("POST", path, bearerFor("https://mcp.example.test/one"))
	if msg := fmt.Sprint(out["error"]); code != http.StatusConflict ||
		!strings.Contains(msg, "A credential already exists for this MCP server URL.") {
		t.Errorf("second credential for the URL: %d %s, want 409 with the API's message", code, msg)
	}
	if _, err := s.Seed(Credentials, vault, bearerFor("https://mcp.example.test/one")); err == nil {
		t.Error("Seed() of a second credential for the URL succeeded, want it refused")
	}
	if got := len(s.Objects(Credentials)); got != 1 {
		t.Errorf("%d credentials after the refused creates, want 1", got)
	}
}

// TestCredentialMCPServerURLUniqueAssumptions covers what the fake assumes of
// the rule and the run against the real API did not establish: it holds
// across auth types; it is per vault and per exact URL; a credential with no
// URL is not affected; and a deleted credential frees its URL. It does not
// archive one: whether an archived credential frees its URL is unknown.
func TestCredentialMCPServerURLUniqueAssumptions(t *testing.T) {
	_, c := newClient(t)
	vault := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})["id"].(string)
	other := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "w"})["id"].(string)
	const url, url2 = "https://mcp.example.test/one", "https://mcp.example.test/two"
	path := func(v string) string { return "/v1/vaults/" + v + "/credentials" }
	first := c.okJSON("POST", path(vault), bearerFor(url))["id"].(string)

	oauth := map[string]any{"auth": map[string]any{"type": "mcp_oauth", "mcp_server_url": url, "access_token": "at-one"}}
	if code, out := c.json("POST", path(vault), oauth); code != http.StatusConflict {
		t.Errorf("an OAuth credential for a static bearer credential's URL: %d %v, want 409", code, out)
	}
	c.okJSON("POST", path(other), bearerFor(url))
	c.okJSON("POST", path(vault), bearerFor(url2))
	env := map[string]any{"auth": map[string]any{"type": "environment_variable", "secret_name": "E", "secret_value": "sv-one",
		"networking": map[string]any{"type": "unrestricted"}}}
	// Unverified against the real API: two environment variable
	// credentials with the same secret_name in one vault are both created.
	c.okJSON("POST", path(vault), env)
	c.okJSON("POST", path(vault), env)

	c.okJSON("DELETE", path(vault)+"/"+first, nil)
	c.okJSON("POST", path(vault), bearerFor(url))
}

// bearerFor is a static bearer credential's create body for MCP server url.
func bearerFor(url string) map[string]any {
	return map[string]any{"auth": map[string]any{"type": "static_bearer", "token": "tok-one", "mcp_server_url": url}}
}

// TestCredentialEnvironmentVariableNeedsNetworking: the API refuses to create
// an environment variable credential without networking, with a 400 naming
// auth.networking, and so does Seed; with networking it goes through.
func TestCredentialEnvironmentVariableNeedsNetworking(t *testing.T) {
	s, c := newClient(t)
	vault := c.okJSON("POST", "/v1/vaults", map[string]any{"display_name": "v"})["id"].(string)
	path := "/v1/vaults/" + vault + "/credentials"
	for name, auth := range map[string]map[string]any{
		"left out": {"type": "environment_variable", "secret_name": "E", "secret_value": "sv-one"},
		"null":     {"type": "environment_variable", "secret_name": "E", "secret_value": "sv-one", "networking": nil},
	} {
		code, out := c.json("POST", path, map[string]any{"auth": auth})
		e, _ := out["error"].(map[string]any)
		if code != http.StatusBadRequest || e["type"] != "invalid_request_error" || e["message"] != "auth.networking: Field required" {
			t.Errorf("networking %s: %d %v, want 400 invalid_request_error auth.networking: Field required", name, code, out)
		}
		if _, err := s.Seed(Credentials, vault, map[string]any{"auth": auth}); err == nil {
			t.Errorf("Seed() with networking %s succeeded, want it refused", name)
		}
	}
	if got := len(s.Objects(Credentials)); got != 0 {
		t.Errorf("%d credentials after the refused creates, want 0", got)
	}
	c.okJSON("POST", path, map[string]any{"auth": map[string]any{"type": "environment_variable", "secret_name": "E",
		"secret_value": "sv-one", "networking": map[string]any{"type": "unrestricted"}}})
}

func TestDeploymentLifecycle(t *testing.T) {
	s, c := newClient(t)
	body := map[string]any{
		"name":           "nightly-triage",
		"environment_id": "env_fake1",
		"agent":          map[string]any{"type": "agent", "id": "agent_fake1"},
		"initial_events": []any{
			map[string]any{
				"type":    "user.message",
				"content": []any{map[string]any{"type": "text", "text": "Run triage."}},
			},
		},
	}
	d := c.okJSON("POST", "/v1/deployments", body)
	id := d["id"].(string)
	if !strings.HasPrefix(id, "dpl_fake") || d["type"] != "deployment" {
		t.Fatalf("new deployment id/type = %v / %v", id, d["type"])
	}
	if d["status"] != "active" || d["paused_reason"] != nil || d["archived_at"] != nil || d["description"] != "" {
		t.Errorf("deployment defaults = %v", d)
	}
	if ag := d["agent"].(map[string]any); ag["version"] != 1.0 {
		t.Errorf("agent.version = %v, want 1", ag["version"])
	}
	if v, ok := d["vault_ids"].([]any); !ok || len(v) != 0 {
		t.Errorf("vault_ids = %v, want []", d["vault_ids"])
	}
	if r, ok := d["resources"].([]any); !ok || len(r) != 0 {
		t.Errorf("resources = %v, want []", d["resources"])
	}
	if d["schedule"] != nil || d["budget"] != nil {
		t.Errorf("schedule/budget = %v / %v, want nil", d["schedule"], d["budget"])
	}

	u := c.okJSON("POST", "/v1/deployments/"+id, map[string]any{
		"description": "Nightly triage run",
		"schedule":    map[string]any{"type": "cron", "expression": "0 9 * * 1-5", "timezone": "UTC"},
	})
	if u["description"] != "Nightly triage run" {
		t.Errorf("updated description = %v", u["description"])
	}
	sched := u["schedule"].(map[string]any)
	if sched["last_run_at"] != nil {
		t.Errorf("schedule.last_run_at = %v, want nil", sched["last_run_at"])
	}
	if runs, ok := sched["upcoming_runs_at"].([]any); !ok || len(runs) == 0 {
		t.Errorf("schedule.upcoming_runs_at = %v, want non-empty list", sched["upcoming_runs_at"])
	}

	if code, _ := c.json("DELETE", "/v1/deployments/"+id, nil); code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE deployment: status %d, want 405", code)
	}

	c.okJSON("POST", "/v1/deployments/"+id+"/archive", nil)
	g := c.okJSON("GET", "/v1/deployments/"+id, nil)
	if g["archived_at"] == nil {
		t.Errorf("archived deployment's GET = %v, want archived_at set", g)
	}
	if !s.Archived(id) {
		t.Error("Archived() = false")
	}
	listed := c.okJSON("GET", "/v1/deployments", nil)
	if data := listed["data"].([]any); len(data) != 0 {
		t.Errorf("list without include_archived = %v, want empty", data)
	}
	listedAll := c.okJSON("GET", "/v1/deployments?include_archived=true", nil)
	if data := listedAll["data"].([]any); len(data) != 1 {
		t.Errorf("list with include_archived=true = %v, want 1", data)
	}
}

func TestDeploymentWriteOnlyAuthorizationToken(t *testing.T) {
	var logged []string
	s, c := newClient(t, WithRequestHook(func(r Request) { logged = append(logged, r.String()) }))
	const tok1, tok2 = "ghp-fake-token-1", "ghp-fake-token-2"
	d := c.okJSON("POST", "/v1/deployments", map[string]any{
		"name":           "repo-runner",
		"environment_id": "env_fake1",
		"agent":          map[string]any{"type": "agent", "id": "agent_fake1"},
		"initial_events": []any{
			map[string]any{
				"type":    "user.message",
				"content": []any{map[string]any{"type": "text", "text": "Inspect repo."}},
			},
		},
		"resources": []any{
			map[string]any{
				"type":                "github_repository",
				"url":                 "https://github.com/example/repo",
				"authorization_token": tok1,
			},
		},
	})
	id := d["id"].(string)
	res := d["resources"].([]any)[0].(map[string]any)
	if res["authorization_token"] != nil {
		t.Errorf("create response returned authorization_token: %v", res)
	}
	if !s.WriteOnlyEquals(id, "resources[0].authorization_token", tok1) {
		t.Error("WriteOnlyEquals(resources[0].authorization_token) = false after create")
	}
	c.okJSON("POST", "/v1/deployments/"+id, map[string]any{
		"resources": []any{
			map[string]any{
				"type":                "github_repository",
				"url":                 "https://github.com/example/repo",
				"authorization_token": tok2,
			},
		},
	})
	if !s.WriteOnlyEquals(id, "resources[0].authorization_token", tok2) {
		t.Error("WriteOnlyEquals(resources[0].authorization_token) = false after update")
	}
	reqs := s.Requests()
	if reqs[0].Fields["resources[0].authorization_token"] != Set {
		t.Errorf("create fields = %v, want resources[0].authorization_token <set>", reqs[0].Fields)
	}
	for _, l := range logged {
		if strings.Contains(l, "ghp-fake-token") {
			t.Errorf("log line holds authorization token: %s", l)
		}
	}
}
