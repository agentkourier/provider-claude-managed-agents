// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	xpmeta "github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

func TestAgentMultiagentRegistrationAndSpec(t *testing.T) {
	idx := slices.IndexFunc(onceChecks, func(c check) bool { return c.name == "agent-multiagent" })
	if idx < 0 {
		t.Fatal("onceChecks does not register agent-multiagent")
	}
	if got := onceChecks[idx].group; got != string(kAgent) {
		t.Errorf("agent-multiagent group = %q, want %q", got, kAgent)
	}

	for _, only := range [][]string{{"agent"}, {"agent-multiagent"}} {
		l := &livecheck{cfg: config{only: only}}
		checks := l.checks()
		if !slices.ContainsFunc(checks, func(c check) bool { return c.name == "agent-multiagent" }) {
			t.Errorf("LIVECHECK_ONLY=%v did not select agent-multiagent", only)
		}
	}

	l := &livecheck{prefix: "livecheck-11111111", ns: "livecheck-11111111", cfg: config{model: defaultModel}}
	a := l.newMultiagentAgent("livecheck-11111111-multiagent")
	if a.Spec.ForProvider.Multiagent == nil || a.Spec.ForProvider.Multiagent.Multiagent20261001 == nil {
		t.Fatal("newMultiagentAgent set no multiagent20261001 block")
	}
	m26 := a.Spec.ForProvider.Multiagent.Multiagent20261001
	if m26.Subagents == nil || m26.Subagents.Enabled == nil ||
		m26.Subagents.Enabled.InlineAgents == nil || *m26.Subagents.Enabled.InlineAgents != "disabled" {
		t.Errorf("subagents = %+v, want enabled with inlineAgents=disabled", m26.Subagents)
	}
	if m26.Workflows == nil || m26.Workflows.Enabled == nil ||
		m26.Workflows.Enabled.InlineAgents == nil || *m26.Workflows.Enabled.InlineAgents != "disabled" {
		t.Errorf("workflows = %+v, want enabled with inlineAgents=disabled", m26.Workflows)
	}
}

func TestAgentMultiagentCheckOffline(t *testing.T) {
	const prefix = "livecheck-abababab"
	const agentUID = types.UID("uid-multiagent")

	api, ws := newFakeWorkspace(t)
	var agentID string

	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			if a, ok := o.(*v1alpha1.Agent); ok {
				a.UID = agentUID
				id, err := api.Seed(fakeapi.Agents, "", map[string]any{
					"name":   *a.Spec.ForProvider.Name,
					"model":  *a.Spec.ForProvider.Model.ID,
					"system": *a.Spec.ForProvider.System,
					"multiagent": map[string]any{
						"type":      "multiagent_20261001",
						"subagents": map[string]any{"type": "enabled", "inline_agents": "disabled"},
						"workflows": map[string]any{"type": "enabled", "inline_agents": "disabled"},
					},
				})
				if err != nil {
					return err
				}
				agentID = id
				xpmeta.SetExternalName(a, id)
				a.SetConditions(xpv2.Available(), xpv2.ReconcileSuccess())
			}
			return c.Create(ctx, o, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
			if _, ok := o.(*v1alpha1.Agent); ok && agentID != "" {
				if err := api.Archive(agentID); err != nil {
					return err
				}
			}
			return c.Delete(ctx, o, opts...)
		},
	}).Build()

	l := testRun(t, kube, ws, prefix)
	l.agentMultiagent(testContext(t))
	l.rep.summary()
	out := l.rep.out.(*bytes.Buffer).String()

	if l.rep.failed() {
		t.Fatalf("agentMultiagent failed:\n%s", out)
	}
	for _, want := range []string{
		"pass agent-multiagent/create-settle",
		"pass agent-multiagent/delete",
		"agent multiagent_20261001, as returned:",
		`"multiagent_20261001"`,
		`"inline_agents":"disabled"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report output does not contain %q:\n%s", want, out)
		}
	}
	obj, err := ws.get(testContext(t), kAgent, "", agentID)
	if err != nil {
		t.Fatalf("get archived agent: %v", err)
	}
	if obj["archived_at"] == nil {
		t.Errorf("agent %s was not archived", agentID)
	}
}

func TestAgentMultiagentFailsOnUnexpectedUpdate(t *testing.T) {
	const prefix = "livecheck-cdcdcdcd"
	const agentUID = types.UID("uid-multiagent-upd")

	api, ws := newFakeWorkspace(t)
	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	updateEvent := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ev-update", Namespace: prefix},
		InvolvedObject: corev1.ObjectReference{UID: agentUID},
		Reason:         reasonUpdated,
		Count:          1,
	}
	kube := fake.NewClientBuilder().WithScheme(s).WithObjects(updateEvent).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			if a, ok := o.(*v1alpha1.Agent); ok {
				a.UID = agentUID
				id, err := api.Seed(fakeapi.Agents, "", map[string]any{
					"name":   *a.Spec.ForProvider.Name,
					"model":  *a.Spec.ForProvider.Model.ID,
					"system": *a.Spec.ForProvider.System,
					"multiagent": map[string]any{
						"type":      "multiagent_20261001",
						"subagents": map[string]any{"type": "enabled", "inline_agents": "disabled"},
						"workflows": map[string]any{"type": "enabled", "inline_agents": "disabled"},
					},
				})
				if err != nil {
					return err
				}
				xpmeta.SetExternalName(a, id)
				a.SetConditions(xpv2.Available(), xpv2.ReconcileSuccess())
			}
			return c.Create(ctx, o, opts...)
		},
	}).Build()

	l := testRun(t, kube, ws, prefix)
	l.agentMultiagent(testContext(t))
	l.rep.summary()
	out := l.rep.out.(*bytes.Buffer).String()

	if !l.rep.failed() {
		t.Fatalf("expected agentMultiagent to fail when an update occurred:\n%s", out)
	}
	if !strings.Contains(out, "fail agent-multiagent/create-settle: 1 updates after create, want 0") {
		t.Errorf("report output did not report unexpected update:\n%s", out)
	}
}
