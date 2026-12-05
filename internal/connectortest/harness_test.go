// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	tjcontroller "github.com/crossplane/upjet/v2/pkg/controller"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/anthropics/terraform-provider-anthropic/xpprovider"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced"
	"github.com/agentkourier/provider-claude-managed-agents/config"
	"github.com/agentkourier/provider-claude-managed-agents/internal/clients"
)

// fakeKey is not a key; the fake API never checks it.
const fakeKey = "sk-ant-api03-fake-test-key-0000"

// fakeAgents is a stand-in for the Managed Agents API's agent endpoints:
// create, get, update and archive, with the fields the provider reads. It
// records every request that is not a GET.
type fakeAgents struct {
	t *testing.T

	mu       sync.Mutex
	seq      int
	agents   map[string]map[string]any
	writes   []string
	archived []string
}

func newFakeAgents(t *testing.T) *fakeAgents {
	return &fakeAgents{t: t, agents: map[string]map[string]any{}}
}

// seed adds an agent made outside the provider, for adoption.
func (f *fakeAgents) seed(name, model string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.create(map[string]any{"name": name, "model": model})
}

// writeCount is the number of requests other than GETs so far.
func (f *fakeAgents) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes)
}

func (f *fakeAgents) archivedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.archived...)
}

func (f *fakeAgents) create(in map[string]any) string {
	f.seq++
	id := fmt.Sprintf("agent_fake%d", f.seq)
	obj := map[string]any{
		"id": id, "type": "agent", "description": nil, "system": nil, "version": 1,
		"created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z", "archived_at": nil,
		"metadata": map[string]any{}, "tools": []any{}, "mcp_servers": []any{}, "skills": []any{},
	}
	for k, v := range in {
		obj[k] = v
	}
	obj["model"] = normalizeModel(obj["model"])
	f.agents[id] = obj
	return id
}

// normalizeModel returns the model as the API does: an object with a speed.
func normalizeModel(m any) any {
	switch v := m.(type) {
	case string:
		return map[string]any{"id": v, "speed": "standard"}
	case map[string]any:
		if _, ok := v["speed"]; !ok {
			v["speed"] = "standard"
		}
		return v
	}
	return m
}

func (f *fakeAgents) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var in map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	if r.Method != http.MethodGet {
		f.writes = append(f.writes, r.Method+" "+r.URL.Path)
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	w.Header().Set("Content-Type", "application/json")
	reply := func(obj any) { _ = json.NewEncoder(w).Encode(obj) }

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/agents":
		reply(f.agents[f.create(in)])
		return
	case len(parts) >= 3 && parts[0] == "v1" && parts[1] == "agents":
		obj, ok := f.agents[parts[2]]
		if !ok {
			break
		}
		switch {
		case r.Method == http.MethodGet && len(parts) == 3:
			reply(obj)
			return
		case r.Method == http.MethodPost && len(parts) == 3:
			for k, v := range in {
				obj[k] = v
			}
			obj["model"] = normalizeModel(obj["model"])
			obj["version"] = obj["version"].(int) + 1
			reply(obj)
			return
		case r.Method == http.MethodPost && len(parts) == 4 && parts[3] == "archive":
			obj["archived_at"] = "2026-12-02T00:00:00Z"
			f.archived = append(f.archived, parts[2])
			reply(obj)
			return
		}
	}
	f.t.Errorf("fake API: unexpected request %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
	reply(map[string]any{"type": "error", "error": map[string]any{"type": "not_found_error", "message": "not found"}})
}

// harness drives one managed resource through Upjet's synchronous framework
// connector, calling Connect, Observe, Create, Update and Delete in the order
// the managed reconciler does, without a cluster. The generated controllers
// use the asynchronous connector, which runs Create, Update and Delete in the
// background; its Connect and Observe are the synchronous connector's.
type harness struct {
	t    *testing.T
	mg   xpresource.Managed
	kube client.Client
	conn *tjcontroller.TerraformPluginFrameworkConnector
}

// newHarness connects mg's resource, as r configures it, to the API at url.
// objs, such as Secrets, are in the cluster with mg. The setup function runs
// the provider's pre-flight checks (clients.WithPreflightChecks) around a fixed
// configuration, in place of reading a ProviderConfig.
func newHarness(t *testing.T, mg xpresource.Managed, r *ujconfig.Resource, url string, objs ...client.Object) *harness {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := namespaced.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(s).WithObjects(append(objs, mg.(client.Object))...).Build()
	setup := clients.WithPreflightChecks(func(context.Context, client.Client, xpresource.Managed) (terraform.Setup, error) {
		return terraform.Setup{
			Configuration:     terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": url},
			FrameworkProvider: xpprovider.GetProvider(config.TerraformProviderVersion),
		}, nil
	}, true)
	conn := tjcontroller.NewTerraformPluginFrameworkConnector(kube, setup, r,
		tjcontroller.NewOperationStore(logging.NewNopLogger()),
		tjcontroller.WithTerraformPluginFrameworkManagementPolicies(true),
		tjcontroller.WithTerraformPluginFrameworkLogger(logging.NewNopLogger()))
	return &harness{t: t, mg: mg, kube: kube, conn: conn}
}

// newAgentHarness serves a fake agents API and connects mg to it.
func newAgentHarness(t *testing.T, mg xpresource.Managed) (*harness, *fakeAgents) {
	t.Helper()
	api := newFakeAgents(t)
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	r := config.GetProviderNamespaced().Resources["anthropic_beta_agent"]
	return newHarness(t, mg, r, srv.URL), api
}

func (h *harness) connect() managed.ExternalClient {
	h.t.Helper()
	ec, err := h.conn.Connect(context.Background(), h.mg)
	if err != nil {
		h.t.Fatalf("Connect() error = %v", err)
	}
	return ec
}

// poll is one reconcile: observe, then create or update as the observation
// asks. It returns "create", "update" or "none".
func (h *harness) poll() string {
	h.t.Helper()
	ctx := context.Background()
	ec := h.connect()
	obs, err := ec.Observe(ctx, h.mg)
	if err != nil {
		h.t.Fatalf("Observe() error = %v", err)
	}
	switch {
	case !obs.ResourceExists:
		if _, err := ec.Create(ctx, h.mg); err != nil {
			h.t.Fatalf("Create() error = %v", err)
		}
		return "create"
	case !obs.ResourceUpToDate:
		if _, err := ec.Update(ctx, h.mg); err != nil {
			h.t.Fatalf("Update() error = %v", err)
		}
		return "update"
	}
	return "none"
}

// writeCounter is a fake API that counts the requests other than GETs.
type writeCounter interface {
	writeCount() int
}

// settle polls three times and fails if any poll acts or the API is written.
func (h *harness) settle(api writeCounter) {
	h.t.Helper()
	before := api.writeCount()
	for i := range 3 {
		if got := h.poll(); got != "none" {
			h.t.Fatalf("settle poll %d: %s, want none", i, got)
		}
	}
	if got := api.writeCount() - before; got != 0 {
		h.t.Fatalf("settle: %d API writes across 3 polls, want 0", got)
	}
}

// delete observes, then deletes, as the reconciler does for a resource being
// deleted.
func (h *harness) delete() error {
	h.t.Helper()
	ctx := context.Background()
	ec := h.connect()
	if _, err := ec.Observe(ctx, h.mg); err != nil {
		h.t.Fatalf("Observe() before Delete error = %v", err)
	}
	_, err := ec.Delete(ctx, h.mg)
	return err
}
