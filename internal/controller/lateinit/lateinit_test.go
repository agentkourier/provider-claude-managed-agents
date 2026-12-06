// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package lateinit

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
)

// observe stands in for Upjet's Observe: it applies lateInit to the agent and
// returns obs.
func observe(obs managed.ExternalObservation, lateInit func(a *v1alpha1.Agent)) managed.ExternalConnector {
	return managed.ExternalConnectorFn(func(context.Context, resource.Managed) (managed.ExternalClient, error) {
		return managed.ExternalClientFns{ObserveFn: func(_ context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
			lateInit(mg.(*v1alpha1.Agent))
			return obs, nil
		}}, nil
	})
}

func agent(policies ...xpv2.ManagementAction) *v1alpha1.Agent {
	a := &v1alpha1.Agent{}
	a.SetManagementPolicies(policies)
	// What the API holds: a coordinator whose one agent is self.
	a.Status.AtProvider.Multiagent = &v1alpha1.MultiagentObservation{Coordinator: &v1alpha1.CoordinatorObservation{
		Agents: []v1alpha1.AgentsObservation{{Self: &v1alpha1.SelfParameters{}}},
	}}
	return a
}

// lossy is what Upjet's late-init makes of the coordinator: the agent without
// its empty self variant.
func lossy(a *v1alpha1.Agent) {
	a.Spec.ForProvider.Multiagent = &v1alpha1.MultiagentParameters{Coordinator: &v1alpha1.CoordinatorParameters{
		Agents: []v1alpha1.AgentsParameters{{}},
	}}
}

func TestObserve(t *testing.T) {
	stale := managed.ExternalObservation{ResourceExists: true, ResourceUpToDate: false, Diff: "multiagent"}
	for _, tc := range []struct {
		name     string
		mg       *v1alpha1.Agent
		obs      managed.ExternalObservation
		lateInit func(*v1alpha1.Agent)
		// wantUpToDate is also whether the observation must be reported as
		// late-initialized.
		wantUpToDate bool
		wantSelf     bool
	}{
		{name: "late-init changed the spec", mg: agent(xpv2.ManagementActionAll), obs: stale, lateInit: lossy,
			wantUpToDate: true, wantSelf: true},
		{name: "a LateInitialize policy", mg: agent(xpv2.ManagementActionObserve, xpv2.ManagementActionLateInitialize, xpv2.ManagementActionUpdate),
			obs: stale, lateInit: lossy, wantUpToDate: true, wantSelf: true},
		{name: "the spec did not change", mg: agent(xpv2.ManagementActionAll), obs: stale, lateInit: func(*v1alpha1.Agent) {}},
		{name: "policies without late-init", mg: agent(xpv2.ManagementActionObserve, xpv2.ManagementActionUpdate), obs: stale, lateInit: lossy},
		{name: "the object does not exist", mg: agent(xpv2.ManagementActionAll), obs: managed.ExternalObservation{}, lateInit: lossy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ec, err := Connecter(nil, observe(tc.obs, tc.lateInit)).Connect(context.Background(), tc.mg)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ec.Observe(context.Background(), tc.mg)
			if err != nil {
				t.Fatal(err)
			}
			if got.ResourceUpToDate != tc.wantUpToDate || got.ResourceLateInitialized != tc.wantUpToDate {
				t.Errorf("up to date %v, late-initialized %v; want both %v", got.ResourceUpToDate, got.ResourceLateInitialized, tc.wantUpToDate)
			}
			if tc.wantUpToDate && got.Diff != "" {
				t.Errorf("Diff = %q, want none: the plan it describes is not applied", got.Diff)
			}
			m := tc.mg.Spec.ForProvider.Multiagent
			gotSelf := m != nil && len(m.Coordinator.Agents) == 1 && m.Coordinator.Agents[0].Self != nil
			if gotSelf != tc.wantSelf {
				t.Errorf("coordinator agent has self: %v, want %v", gotSelf, tc.wantSelf)
			}
		})
	}
}

// TestObserveKeepsWhatThePersonSet: an object the spec already held is not
// filled from the observation, even when late-init changed the spec elsewhere.
func TestObserveKeepsWhatThePersonSet(t *testing.T) {
	mg := agent(xpv2.ManagementActionAll)
	mg.Spec.ForProvider.Multiagent = &v1alpha1.MultiagentParameters{Coordinator: &v1alpha1.CoordinatorParameters{
		Agents: []v1alpha1.AgentsParameters{{Agent: &v1alpha1.AgentsAgentParameters{ID: new("agent_other")}}},
	}}
	ec, err := Connecter(nil, observe(managed.ExternalObservation{ResourceExists: true}, func(a *v1alpha1.Agent) {
		a.Spec.ForProvider.Description = new("console")
	})).Connect(context.Background(), mg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ec.Observe(context.Background(), mg); err != nil {
		t.Fatal(err)
	}
	if a := mg.Spec.ForProvider.Multiagent.Coordinator.Agents[0]; a.Self != nil {
		t.Error("filled self into an agent the spec set")
	}
}

func TestObserveError(t *testing.T) {
	want := errors.New("boom")
	c := managed.ExternalConnectorFn(func(context.Context, resource.Managed) (managed.ExternalClient, error) {
		return managed.ExternalClientFns{ObserveFn: func(context.Context, resource.Managed) (managed.ExternalObservation, error) {
			return managed.ExternalObservation{}, want
		}}, nil
	})
	mg := agent(xpv2.ManagementActionAll)
	ec, err := Connecter(nil, c).Connect(context.Background(), mg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ec.Observe(context.Background(), mg); !errors.Is(err, want) {
		t.Errorf("Observe() error = %v, want %v", err, want)
	}
}

// mcpAgent holds, in the API, one URL MCP server named tools: its URL, being
// sensitive, never reaches status.atProvider.
func mcpAgent() *v1alpha1.Agent {
	a := agent(xpv2.ManagementActionAll)
	a.Status.AtProvider.Multiagent = nil
	a.Status.AtProvider.McpServers = []v1alpha1.McpServersObservation{{URL: &v1alpha1.URLObservation{Name: new("tools")}}}
	return a
}

func secretRef(name, key string) *xpv2.LocalSecretKeySelector {
	return &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: name}, Key: key}
}

// ignoresServers is the Agent's late-init config as far as these tests need:
// mcp_servers ignored.
func ignoresServers() *ujconfig.Resource {
	r := &ujconfig.Resource{}
	r.LateInitializer.IgnoredFields = []string{"mcp_servers"}
	return r
}

// TestObserveRefusesUndeclaredServers: an agent whose MCP servers the spec
// declares nowhere is refused, under policies that late-initialize and
// update, with an error naming the path and the ways out, and the spec is put
// back. Servers declared in forProvider or only in initProvider are not
// refused, nor is an agent without servers, nor one under policies that
// never update or never late-initialize.
func TestObserveRefusesUndeclaredServers(t *testing.T) {
	exists := managed.ExternalObservation{ResourceExists: true}
	policies := func(a *v1alpha1.Agent, p ...xpv2.ManagementAction) *v1alpha1.Agent {
		a.SetManagementPolicies(p)
		return a
	}
	for _, tc := range []struct {
		name    string
		mg      func() *v1alpha1.Agent
		refused bool
	}{
		{name: "declared nowhere", mg: mcpAgent, refused: true},
		{name: "declared nowhere, under Observe, LateInitialize and Update", mg: func() *v1alpha1.Agent {
			return policies(mcpAgent(), xpv2.ManagementActionObserve, xpv2.ManagementActionLateInitialize, xpv2.ManagementActionUpdate)
		}, refused: true},
		{name: "declared nowhere, under Observe and LateInitialize", mg: func() *v1alpha1.Agent {
			return policies(mcpAgent(), xpv2.ManagementActionObserve, xpv2.ManagementActionLateInitialize)
		}},
		{name: "declared nowhere, under Observe and Update", mg: func() *v1alpha1.Agent {
			return policies(mcpAgent(), xpv2.ManagementActionObserve, xpv2.ManagementActionUpdate)
		}},
		{name: "declared in forProvider", mg: func() *v1alpha1.Agent {
			a := mcpAgent()
			a.Spec.ForProvider.McpServers = []v1alpha1.McpServersParameters{{URL: &v1alpha1.URLParameters{
				Name: new("tools"), URLSecretRef: secretRef("mcp", "url")}}}
			return a
		}},
		{name: "declared only in initProvider", mg: func() *v1alpha1.Agent {
			a := mcpAgent()
			a.Spec.InitProvider.McpServers = []v1alpha1.McpServersInitParameters{{URL: &v1alpha1.URLInitParameters{
				Name: new("tools"), URLSecretRef: secretRef("mcp", "url")}}}
			return a
		}},
		{name: "no servers", mg: func() *v1alpha1.Agent {
			a := mcpAgent()
			a.Status.AtProvider.McpServers = nil
			return a
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mg := tc.mg()
			before := mg.Spec.DeepCopy()
			// Late-init changes something else, which the refusal puts back.
			lateInit := func(a *v1alpha1.Agent) { a.Spec.ForProvider.Description = new("console") }
			ec, err := Connecter(ignoresServers(), observe(exists, lateInit)).Connect(context.Background(), mg)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ec.Observe(context.Background(), mg)
			if !tc.refused {
				if err != nil {
					t.Fatalf("Observe() error = %v, want none", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Observe() took an agent whose MCP servers an update would remove")
			}
			for _, want := range []string{"refusing to late-initialize", "has mcpServers, holding url",
				"which upstream marks sensitive", "never reaches status.atProvider", "late-init cannot copy mcpServers",
				"an update would remove it", "Declare mcpServers, setting mcpServers[*].url.urlSecretRef, in one of spec.forProvider",
				"not both", "leave LateInitialize out of spec.managementPolicies", "delete the resource"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Observe() error = %q, want it to hold %q", err, want)
				}
			}
			// A GET of the agent returns each server's URL; it is the
			// sensitive flag, not the API, that keeps it from late-init.
			if strings.Contains(err.Error(), "never returns") {
				t.Errorf("Observe() error = %q says the API never returns the value", err)
			}
			if !reflect.DeepEqual(&mg.Spec, before) {
				t.Errorf("spec = %+v after the refusal, want it put back to %+v", mg.Spec, *before)
			}
		})
	}
}

// TestFillEmptyFillsNull: fillEmpty copies an empty object the observation
// holds where the late-initialized value holds null, as a typed field without
// omitempty (a required object) is held when late-init leaves it out. No such
// field is reachable by late-init today (an MCP server's url and a refresh's
// token_endpoint_auth are under ignored paths), so this is checked on fillEmpty
// itself rather than through a generated type.
func TestFillEmptyFillsNull(t *testing.T) {
	now := map[string]any{"servers": []any{map[string]any{"url": nil}}}
	observed := map[string]any{"servers": []any{map[string]any{"url": map[string]any{}}}}
	if !(client{}).fillEmpty(nil, map[string]any{}, now, observed) {
		t.Fatal("fillEmpty copied nothing")
	}
	if got := now["servers"].([]any)[0].(map[string]any)["url"]; !reflect.DeepEqual(got, map[string]any{}) {
		t.Errorf("url = %#v, want the empty object", got)
	}
}

// TestObserveRefusesServersDeclaredTwice: MCP servers in both
// spec.forProvider and spec.initProvider are refused before Upjet observes,
// whether or not the object exists yet, under any policies that create or
// update, as Upjet would merge the two lists by position. Under Observe alone
// nothing is written, and an object being deleted is let through.
func TestObserveRefusesServersDeclaredTwice(t *testing.T) {
	twice := func(p ...xpv2.ManagementAction) *v1alpha1.Agent {
		a := mcpAgent()
		a.SetManagementPolicies(p)
		a.Spec.ForProvider.McpServers = []v1alpha1.McpServersParameters{{URL: &v1alpha1.URLParameters{
			Name: new("b"), URLSecretRef: secretRef("mcp", "b")}}}
		a.Spec.InitProvider.McpServers = []v1alpha1.McpServersInitParameters{
			{URL: &v1alpha1.URLInitParameters{Name: new("a"), URLSecretRef: secretRef("mcp", "a")}},
			{URL: &v1alpha1.URLInitParameters{Name: new("b"), URLSecretRef: secretRef("mcp", "b")}},
		}
		return a
	}
	for _, tc := range []struct {
		name    string
		mg      *v1alpha1.Agent
		obs     managed.ExternalObservation
		refused bool
	}{
		{name: "existing", mg: twice(xpv2.ManagementActionAll), obs: managed.ExternalObservation{ResourceExists: true}, refused: true},
		{name: "not yet created", mg: twice(xpv2.ManagementActionAll), refused: true},
		{name: "under Observe and Create", mg: twice(xpv2.ManagementActionObserve, xpv2.ManagementActionCreate), refused: true},
		{name: "under Observe alone", mg: twice(xpv2.ManagementActionObserve), obs: managed.ExternalObservation{ResourceExists: true}},
		{name: "being deleted", mg: func() *v1alpha1.Agent {
			a := twice(xpv2.ManagementActionAll)
			now := metav1.Now()
			a.SetDeletionTimestamp(&now)
			return a
		}(), obs: managed.ExternalObservation{ResourceExists: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observed := false
			inner := managed.ExternalConnectorFn(func(context.Context, resource.Managed) (managed.ExternalClient, error) {
				return managed.ExternalClientFns{ObserveFn: func(context.Context, resource.Managed) (managed.ExternalObservation, error) {
					observed = true
					return tc.obs, nil
				}}, nil
			})
			ec, err := Connecter(ignoresServers(), inner).Connect(context.Background(), tc.mg)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ec.Observe(context.Background(), tc.mg)
			if !tc.refused {
				if err != nil {
					t.Fatalf("Observe() error = %v, want none", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Observe() took servers declared in both forProvider and initProvider")
			}
			for _, want := range []string{"mcpServers", "both spec.forProvider and spec.initProvider",
				"move them from spec.initProvider to spec.forProvider"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Observe() error = %q, want it to hold %q", err, want)
				}
			}
			if observed {
				t.Error("Upjet observed before the refusal")
			}
		})
	}
}

// TestObserveDeleting: an object being deleted gets Upjet's observation as
// it is, so a refusal cannot keep it from being deleted.
func TestObserveDeleting(t *testing.T) {
	mg := mcpAgent()
	now := metav1.Now()
	mg.SetDeletionTimestamp(&now)
	want := managed.ExternalObservation{ResourceExists: true, Diff: "planned"}
	ec, err := Connecter(ignoresServers(), observe(want, func(*v1alpha1.Agent) {})).Connect(context.Background(), mg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ec.Observe(context.Background(), mg)
	if err != nil {
		t.Fatalf("Observe() error = %v, want none", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Observe() = %+v, want Upjet's %+v", got, want)
	}
}

// TestObserveSkipsIgnoredPaths: an empty object the observation holds at a
// path the resource's late-init ignores is not copied.
func TestObserveSkipsIgnoredPaths(t *testing.T) {
	mg := agent(xpv2.ManagementActionAll)
	r := &ujconfig.Resource{}
	r.LateInitializer.IgnoredFields = []string{"multiagent.coordinator.agents.self"}
	ec, err := Connecter(r, observe(managed.ExternalObservation{ResourceExists: true}, lossy)).Connect(context.Background(), mg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ec.Observe(context.Background(), mg); err != nil {
		t.Fatal(err)
	}
	if mg.Spec.ForProvider.Multiagent.Coordinator.Agents[0].Self != nil {
		t.Error("filled self, which late-init ignores")
	}
}

func TestJSONPath(t *testing.T) {
	got := strings.Join(jsonPath("multiagent.multiagent_20261001.advisor"), ".")
	if want := "multiagent.multiagent20261001.advisor"; got != want {
		t.Errorf("jsonPath = %s, want %s", got, want)
	}
	if got := strings.Join(jsonPath("tools.agent_toolset_20260401.configs.web_fetch.url_sources"), "."); got !=
		"tools.agentToolset20260401.configs.webFetch.urlSources" {
		t.Errorf("jsonPath = %s", got)
	}
}
