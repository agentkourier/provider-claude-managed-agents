// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"net/http/httptest"
	"reflect"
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
	"github.com/agentkourier/provider-claude-managed-agents/internal/controller/lateinit"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

// fakeKey is not a key; the fake API never checks it.
const fakeKey = "sk-ant-api03-fake-0000-0000-0000-0000"

// newFakeAPI serves a fake Managed Agents API that fails the test on any
// request it has no route for.
func newFakeAPI(t *testing.T) (*fakeapi.Server, string) {
	t.Helper()
	api := fakeapi.New(fakeapi.WithUnexpectedHook(func(method, path string) {
		t.Errorf("fake API: unexpected request %s %s", method, path)
	}))
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return api, srv.URL
}

// archivedIDs lists the agents the fake holds as archived.
func archivedIDs(api *fakeapi.Server) []string {
	var out []string
	for _, a := range api.Objects(fakeapi.Agents) {
		if a["archived_at"] != nil {
			out = append(out, a["id"].(string))
		}
	}
	return out
}

// harness drives one managed resource through Upjet's synchronous framework
// connector, wrapped as the generated controllers wrap it, calling Connect,
// Observe, Create, Update and Delete in the order the managed reconciler does,
// without a cluster.
type harness struct {
	t    *testing.T
	mg   xpresource.Managed
	kube client.Client
	conn managed.ExternalConnector
}

// newHarness connects mg's resource, as r configures it, to the API at url.
// objs, such as Secrets, are in the cluster with mg. The setup function runs
// the provider's pre-flight checks (clients.WithPreflightChecks) around a fixed
// configuration, in place of reading a ProviderConfig.
func newHarness(t *testing.T, mg xpresource.Managed, r *ujconfig.Resource, url string, objs ...client.Object) *harness {
	t.Helper()
	return buildHarness(t, mg, r, clients.WithPreflightChecks(fixedSetup(url)), objs...)
}

// newHarnessWithoutPreflight is newHarness without the provider's pre-flight
// checks, to show what a spec they refuse would send.
func newHarnessWithoutPreflight(t *testing.T, mg xpresource.Managed, r *ujconfig.Resource, url string, objs ...client.Object) *harness {
	t.Helper()
	return buildHarness(t, mg, r, fixedSetup(url), objs...)
}

// fixedSetup configures the Terraform provider for the API at url, in place
// of reading a ProviderConfig.
func fixedSetup(url string) terraform.SetupFn {
	return func(context.Context, client.Client, xpresource.Managed) (terraform.Setup, error) {
		return terraform.Setup{
			Configuration:     terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": url},
			FrameworkProvider: xpprovider.GetProvider(config.TerraformProviderVersion),
		}, nil
	}
}

// buildHarness connects mg's resource, as r configures it, through setup.
// objs, such as Secrets and provider configs, are in the cluster with mg.
func buildHarness(t *testing.T, mg xpresource.Managed, r *ujconfig.Resource, setup terraform.SetupFn, objs ...client.Object) *harness {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := namespaced.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(s).WithObjects(append(objs, mg.(client.Object))...).Build()
	conn := lateinit.Connecter(r, tjcontroller.NewTerraformPluginFrameworkConnector(kube, setup, r,
		tjcontroller.NewOperationStore(logging.NewNopLogger()),
		tjcontroller.WithTerraformPluginFrameworkManagementPolicies(true),
		tjcontroller.WithTerraformPluginFrameworkLogger(logging.NewNopLogger())))
	return &harness{t: t, mg: mg, kube: kube, conn: conn}
}

// newAgentHarness serves a fake API and connects mg to it.
func newAgentHarness(t *testing.T, mg xpresource.Managed) (*harness, *fakeapi.Server) {
	t.Helper()
	api, url := newFakeAPI(t)
	r := config.GetProviderNamespaced().Resources["anthropic_beta_agent"]
	return newHarness(t, mg, r, url), api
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
// asks. It returns "create", "update" or "none". As the managed reconciler
// does, it keeps what Observe did to the spec only when Observe reports the
// spec late-initialized: otherwise the next poll starts from the spec as it
// was.
func (h *harness) poll() string {
	h.t.Helper()
	ctx := context.Background()
	ec := h.connect()
	spec := reflect.ValueOf(h.mg).Elem().FieldByName("Spec")
	persisted := reflect.New(spec.Type()).Elem()
	persisted.Set(spec)
	if dc := spec.Addr().MethodByName("DeepCopy"); dc.IsValid() {
		persisted.Set(dc.Call(nil)[0].Elem())
	}
	obs, err := ec.Observe(ctx, h.mg)
	if err != nil {
		h.t.Fatalf("Observe() error = %v", err)
	}
	if obs.ResourceLateInitialized {
		persisted.Set(spec)
	}
	defer spec.Set(persisted)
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

// apiWrites counts the fake API's writes of every kind.
type apiWrites struct{ *fakeapi.Server }

func (a apiWrites) writeCount() int {
	n := 0
	for _, k := range fakeapi.Kinds {
		n += a.Writes(k)
	}
	return n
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
