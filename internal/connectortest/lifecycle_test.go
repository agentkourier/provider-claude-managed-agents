// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"slices"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

func newAgent(name string) *v1alpha1.Agent {
	a := &v1alpha1.Agent{}
	a.Name, a.Namespace, a.UID = name, "default", types.UID("uid-"+name)
	a.Spec.ForProvider.Name = new(name)
	a.Spec.ForProvider.Model = &v1alpha1.ModelParameters{ID: new("claude-fake-model")}
	// The CRD's default, which the API server would apply: without it Upjet
	// does not late-initialize.
	a.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	return a
}

func TestCreateThenSettle(t *testing.T) {
	a := newAgent("triage")
	h, api := newAgentHarness(t, a)

	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	id := meta.GetExternalName(a)
	if !strings.HasPrefix(id, "agent_fake") {
		t.Fatalf("external name after create = %q, want the API's ID", id)
	}
	if got := api.Writes(fakeapi.Agents); got != 1 {
		t.Fatalf("%d API writes for the create, want 1", got)
	}
	h.settle(apiWrites{api})
	if a.Status.AtProvider.DeletionProtection == nil || *a.Status.AtProvider.DeletionProtection {
		t.Errorf("atProvider.deletionProtection = %v, want false (the injector's default)", a.Status.AtProvider.DeletionProtection)
	}
}

// TestSpecEditUpdatesOnce changes the system prompt of a settled agent: one
// update, which carries the agent's version, and then it settles again.
func TestSpecEditUpdatesOnce(t *testing.T) {
	a := newAgent("edited")
	h, api := newAgentHarness(t, a)
	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	h.settle(apiWrites{api})

	a.Spec.ForProvider.System = new("You triage alerts.")
	writes := api.Writes(fakeapi.Agents)
	if got := h.poll(); got != "update" {
		t.Fatalf("poll after the edit: %s, want update", got)
	}
	if got := api.Writes(fakeapi.Agents) - writes; got != 1 {
		t.Errorf("%d API writes for the edit, want 1", got)
	}
	got, _ := api.Get(meta.GetExternalName(a))
	if got["system"] != "You triage alerts." || got["version"] != 2.0 {
		t.Errorf("agent after the edit: system %v, version %v; want the new prompt at version 2", got["system"], got["version"])
	}
	h.settle(apiWrites{api})
}

func TestAdoptThenDelete(t *testing.T) {
	a := newAgent("adopted")
	h, api := newAgentHarness(t, a)
	id, err := api.Seed(fakeapi.Agents, "", map[string]any{"name": "adopted", "model": "claude-fake-model"})
	if err != nil {
		t.Fatal(err)
	}
	meta.SetExternalName(a, id)

	h.settle(apiWrites{api})
	if err := h.delete(); err != nil {
		t.Fatalf("Delete() of an adopted agent error = %v", err)
	}
	if got := archivedIDs(api); !slices.Equal(got, []string{id}) {
		t.Errorf("archived %v, want [%s]", got, id)
	}
}

// TestUnsetAfterTrue sets deletion_protection true, then drops the field: one
// update clears protection in state alone, with no API write, and then the
// agent deletes.
func TestUnsetAfterTrue(t *testing.T) {
	a := newAgent("guarded")
	h, api := newAgentHarness(t, a)
	a.Spec.ForProvider.DeletionProtection = new(true)
	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	h.settle(apiWrites{api})
	if p := a.Status.AtProvider.DeletionProtection; p == nil || !*p {
		t.Fatalf("atProvider.deletionProtection = %v, want true", p)
	}

	a.Spec.ForProvider.DeletionProtection = nil
	writes := api.Writes(fakeapi.Agents)
	if got := h.poll(); got != "update" {
		t.Fatalf("poll after unsetting: %s, want update", got)
	}
	if got := api.Writes(fakeapi.Agents) - writes; got != 0 {
		t.Errorf("%d API writes for a deletion_protection-only update, want 0", got)
	}
	if p := a.Status.AtProvider.DeletionProtection; p == nil || *p {
		t.Errorf("atProvider.deletionProtection after the update = %v, want false", p)
	}
	if a.Spec.ForProvider.DeletionProtection != nil {
		t.Errorf("spec.forProvider.deletionProtection = %v, want it left unset", *a.Spec.ForProvider.DeletionProtection)
	}
	h.settle(apiWrites{api})

	if err := h.delete(); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if got := archivedIDs(api); !slices.Equal(got, []string{meta.GetExternalName(a)}) {
		t.Errorf("archived %v, want [%s]", got, meta.GetExternalName(a))
	}
}

// TestDeleteRefusedWhileStateProtected pins upstream's rule that the prior
// state decides: an agent whose state holds deletion_protection true refuses
// deletion even after its spec says false, until an update has written false
// to state.
func TestDeleteRefusedWhileStateProtected(t *testing.T) {
	a := newAgent("guarded")
	h, api := newAgentHarness(t, a)
	a.Spec.ForProvider.DeletionProtection = new(true)
	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	h.settle(apiWrites{api})

	a.Spec.ForProvider.DeletionProtection = new(false)
	err := h.delete()
	if err == nil {
		t.Fatal("Delete() of an agent protected in state succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), "deletion_protection") {
		t.Errorf("Delete() error = %q, want it to name deletion_protection", err)
	}
	if got := archivedIDs(api); len(got) != 0 {
		t.Errorf("archived %v, want nothing", got)
	}
}
