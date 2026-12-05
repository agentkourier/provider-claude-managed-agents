// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package lateinit

import (
	"context"
	"errors"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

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
			ec, err := Connecter(observe(tc.obs, tc.lateInit)).Connect(context.Background(), tc.mg)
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
	ec, err := Connecter(observe(managed.ExternalObservation{ResourceExists: true}, func(a *v1alpha1.Agent) {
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
	ec, err := Connecter(c).Connect(context.Background(), mg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ec.Observe(context.Background(), mg); !errors.Is(err, want) {
		t.Errorf("Observe() error = %v, want %v", err, want)
	}
}
