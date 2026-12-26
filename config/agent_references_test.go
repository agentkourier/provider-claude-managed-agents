// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config_test

import (
	"context"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
)

func readySkill(ns, name, externalID string, labels map[string]string) *v1alpha1.Skill {
	s := &v1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels}}
	meta.SetExternalName(s, externalID)
	s.SetConditions(xpv2.Available())
	return s
}

func readyAgent(ns, name, externalID string, labels map[string]string) *v1alpha1.Agent {
	a := &v1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels}}
	meta.SetExternalName(a, externalID)
	a.SetConditions(xpv2.Available())
	return a
}

func newRefClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := namespaced.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

// TestAgentResolveReferences verifies that Agent.ResolveReferences populates
// custom skill IDs and multiagent roster agent IDs from namespaced Refs and
// Selectors in both spec.forProvider and spec.initProvider.
func TestAgentResolveReferences(t *testing.T) {
	const ns = "team-a"
	kube := newRefClient(t,
		readySkill(ns, "triage-skill", "skill_01triage", map[string]string{"role": "triage"}),
		readySkill(ns, "format-skill", "skill_01format", map[string]string{"role": "format"}),
		readyAgent(ns, "worker-a", "agent_01workerA", map[string]string{"tier": "worker"}),
		readyAgent(ns, "worker-b", "agent_01workerB", map[string]string{"tier": "reviewer"}),
		readyAgent(ns, "workflow-runner", "agent_01wf", map[string]string{"tier": "workflow"}),
		// Same names in another namespace must never match.
		readySkill("other-ns", "triage-skill", "skill_other", map[string]string{"role": "triage"}),
		readyAgent("other-ns", "worker-a", "agent_other", map[string]string{"tier": "worker"}),
	)

	t.Run("forProvider skills and multiagent20261001", func(t *testing.T) {
		a := &v1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "orchestrator", Namespace: ns},
			Spec: v1alpha1.AgentSpec{
				ForProvider: v1alpha1.AgentParameters{
					Skills: []v1alpha1.SkillsParameters{
						{Custom: &v1alpha1.CustomParameters{SkillIDRef: &xpv2.NamespacedReference{Name: "triage-skill"}}},
						{Custom: &v1alpha1.CustomParameters{SkillIDSelector: &xpv2.NamespacedSelector{MatchLabels: map[string]string{"role": "format"}}}},
					},
					Multiagent: &v1alpha1.MultiagentParameters{
						Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{
							Subagents: &v1alpha1.SubagentsParameters{
								Enabled: &v1alpha1.SubagentsEnabledParameters{
									PredefinedAgents: []v1alpha1.PredefinedAgentsParameters{
										{Agent: &v1alpha1.PredefinedAgentsAgentParameters{IDRef: &xpv2.NamespacedReference{Name: "worker-a"}}},
									},
								},
							},
							Workflows: &v1alpha1.WorkflowsParameters{
								Enabled: &v1alpha1.WorkflowsEnabledParameters{
									PredefinedAgents: []v1alpha1.EnabledPredefinedAgentsParameters{
										{Agent: &v1alpha1.EnabledPredefinedAgentsAgentParameters{IDSelector: &xpv2.NamespacedSelector{MatchLabels: map[string]string{"tier": "workflow"}}}},
									},
								},
							},
						},
					},
				},
			},
		}
		if err := a.ResolveReferences(context.Background(), kube); err != nil {
			t.Fatalf("ResolveReferences() error = %v", err)
		}
		if got := a.Spec.ForProvider.Skills[0].Custom.SkillID; got == nil || *got != "skill_01triage" {
			t.Errorf("skills[0].custom.skillId = %v, want skill_01triage", got)
		}
		if got := a.Spec.ForProvider.Skills[1].Custom.SkillID; got == nil || *got != "skill_01format" {
			t.Errorf("skills[1].custom.skillId = %v, want skill_01format", got)
		}
		sub := a.Spec.ForProvider.Multiagent.Multiagent20261001.Subagents.Enabled.PredefinedAgents[0].Agent
		if sub.ID == nil || *sub.ID != "agent_01workerA" {
			t.Errorf("subagents predefinedAgents[0].agent.id = %v, want agent_01workerA", sub.ID)
		}
		wf := a.Spec.ForProvider.Multiagent.Multiagent20261001.Workflows.Enabled.PredefinedAgents[0].Agent
		if wf.ID == nil || *wf.ID != "agent_01wf" {
			t.Errorf("workflows predefinedAgents[0].agent.id = %v, want agent_01wf", wf.ID)
		}
	})

	t.Run("forProvider coordinator", func(t *testing.T) {
		a := &v1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "coord", Namespace: ns},
			Spec: v1alpha1.AgentSpec{
				ForProvider: v1alpha1.AgentParameters{
					Multiagent: &v1alpha1.MultiagentParameters{
						Coordinator: &v1alpha1.CoordinatorParameters{
							Agents: []v1alpha1.AgentsParameters{
								{Agent: &v1alpha1.AgentsAgentParameters{IDRef: &xpv2.NamespacedReference{Name: "worker-a"}}},
								{Agent: &v1alpha1.AgentsAgentParameters{IDSelector: &xpv2.NamespacedSelector{MatchLabels: map[string]string{"tier": "reviewer"}}}},
							},
						},
					},
				},
			},
		}
		if err := a.ResolveReferences(context.Background(), kube); err != nil {
			t.Fatalf("ResolveReferences() error = %v", err)
		}
		if got := a.Spec.ForProvider.Multiagent.Coordinator.Agents[0].Agent.ID; got == nil || *got != "agent_01workerA" {
			t.Errorf("coordinator.agents[0].agent.id = %v, want agent_01workerA", got)
		}
		if got := a.Spec.ForProvider.Multiagent.Coordinator.Agents[1].Agent.ID; got == nil || *got != "agent_01workerB" {
			t.Errorf("coordinator.agents[1].agent.id = %v, want agent_01workerB", got)
		}
	})

	t.Run("initProvider references", func(t *testing.T) {
		a := &v1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "init-orch", Namespace: ns},
			Spec: v1alpha1.AgentSpec{
				InitProvider: v1alpha1.AgentInitParameters{
					Skills: []v1alpha1.SkillsInitParameters{
						{Custom: &v1alpha1.CustomInitParameters{SkillIDRef: &xpv2.NamespacedReference{Name: "triage-skill"}}},
					},
					Multiagent: &v1alpha1.MultiagentInitParameters{
						Coordinator: &v1alpha1.CoordinatorInitParameters{
							Agents: []v1alpha1.AgentsInitParameters{
								{Agent: &v1alpha1.AgentsAgentInitParameters{IDRef: &xpv2.NamespacedReference{Name: "worker-b"}}},
							},
						},
					},
				},
			},
		}
		if err := a.ResolveReferences(context.Background(), kube); err != nil {
			t.Fatalf("ResolveReferences() error = %v", err)
		}
		if got := a.Spec.InitProvider.Skills[0].Custom.SkillID; got == nil || *got != "skill_01triage" {
			t.Errorf("initProvider.skills[0].custom.skillId = %v, want skill_01triage", got)
		}
		if got := a.Spec.InitProvider.Multiagent.Coordinator.Agents[0].Agent.ID; got == nil || *got != "agent_01workerB" {
			t.Errorf("initProvider.multiagent.coordinator.agents[0].agent.id = %v, want agent_01workerB", got)
		}
	})

	t.Run("namespace isolation", func(t *testing.T) {
		a := &v1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "isolated", Namespace: "empty-ns"},
			Spec: v1alpha1.AgentSpec{
				ForProvider: v1alpha1.AgentParameters{
					Skills: []v1alpha1.SkillsParameters{
						{Custom: &v1alpha1.CustomParameters{SkillIDRef: &xpv2.NamespacedReference{Name: "triage-skill"}}},
					},
				},
			},
		}
		err := a.ResolveReferences(context.Background(), kube)
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("ResolveReferences() across namespaces = %v, want not found", err)
		}
	})
}
