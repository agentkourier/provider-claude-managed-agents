// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
)

func TestCheckAgentMultiagent(t *testing.T) {
	coordFor := &v1alpha1.CoordinatorParameters{}
	coordInit := &v1alpha1.CoordinatorInitParameters{}

	cases := []struct {
		name     string
		forM     *v1alpha1.MultiagentParameters
		initM    *v1alpha1.MultiagentInitParameters
		policies xpv2.ManagementPolicies
		deleted  bool
		wantErr  string
	}{
		{
			name: "no multiagent",
		},
		{
			name: "coordinator only in forProvider",
			forM: &v1alpha1.MultiagentParameters{Coordinator: coordFor},
		},
		{
			name: "multiagent20261001 valid in forProvider",
			forM: &v1alpha1.MultiagentParameters{
				Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{
					Advisor:   &v1alpha1.Multiagent20261001AdvisorParameters{Disabled: &v1alpha1.DisabledParameters{}},
					Subagents: &v1alpha1.SubagentsParameters{Enabled: &v1alpha1.SubagentsEnabledParameters{InlineAgents: new("disabled")}},
					Workflows: &v1alpha1.WorkflowsParameters{Enabled: &v1alpha1.WorkflowsEnabledParameters{InlineAgents: new("disabled")}},
				},
			},
		},
		{
			name: "both coordinator and multiagent20261001 in forProvider",
			forM: &v1alpha1.MultiagentParameters{
				Coordinator:        coordFor,
				Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{},
			},
			wantErr: "spec.forProvider.multiagent sets both coordinator and multiagent20261001",
		},
		{
			name: "both coordinator and multiagent20261001 in initProvider",
			initM: &v1alpha1.MultiagentInitParameters{
				Coordinator:        coordInit,
				Multiagent20261001: &v1alpha1.Multiagent20261001InitParameters{},
			},
			wantErr: "spec.initProvider.multiagent sets both coordinator and multiagent20261001",
		},
		{
			name:    "merged coordinator in forProvider and multiagent20261001 in initProvider",
			forM:    &v1alpha1.MultiagentParameters{Coordinator: coordFor},
			initM:   &v1alpha1.MultiagentInitParameters{Multiagent20261001: &v1alpha1.Multiagent20261001InitParameters{}},
			wantErr: "spec.forProvider.multiagent.coordinator and spec.initProvider.multiagent.multiagent20261001 are both set",
		},
		{
			name:    "merged multiagent20261001 in forProvider and coordinator in initProvider",
			forM:    &v1alpha1.MultiagentParameters{Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{}},
			initM:   &v1alpha1.MultiagentInitParameters{Coordinator: coordInit},
			wantErr: "spec.forProvider.multiagent.multiagent20261001 and spec.initProvider.multiagent.coordinator are both set",
		},
		{
			name: "advisor both enabled and disabled in forProvider",
			forM: &v1alpha1.MultiagentParameters{
				Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{
					Advisor: &v1alpha1.Multiagent20261001AdvisorParameters{
						Enabled:  &v1alpha1.EnabledParameters{Model: new("claude-opus-5-5")},
						Disabled: &v1alpha1.DisabledParameters{},
					},
				},
			},
			wantErr: "spec.forProvider.multiagent.multiagent20261001.advisor sets both enabled and disabled",
		},
		{
			name: "subagents both enabled and disabled in initProvider",
			initM: &v1alpha1.MultiagentInitParameters{
				Multiagent20261001: &v1alpha1.Multiagent20261001InitParameters{
					Subagents: &v1alpha1.SubagentsInitParameters{
						Enabled:  &v1alpha1.SubagentsEnabledInitParameters{},
						Disabled: &v1alpha1.SubagentsDisabledInitParameters{},
					},
				},
			},
			wantErr: "spec.initProvider.multiagent.multiagent20261001.subagents sets both enabled and disabled",
		},
		{
			name: "workflows both enabled and disabled in forProvider",
			forM: &v1alpha1.MultiagentParameters{
				Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{
					Workflows: &v1alpha1.WorkflowsParameters{
						Enabled:  &v1alpha1.WorkflowsEnabledParameters{},
						Disabled: &v1alpha1.WorkflowsDisabledParameters{},
					},
				},
			},
			wantErr: "spec.forProvider.multiagent.multiagent20261001.workflows sets both enabled and disabled",
		},
		{
			name: "merged subagents enabled in forProvider and disabled in initProvider",
			forM: &v1alpha1.MultiagentParameters{
				Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{
					Subagents: &v1alpha1.SubagentsParameters{Enabled: &v1alpha1.SubagentsEnabledParameters{}},
				},
			},
			initM: &v1alpha1.MultiagentInitParameters{
				Multiagent20261001: &v1alpha1.Multiagent20261001InitParameters{
					Subagents: &v1alpha1.SubagentsInitParameters{Disabled: &v1alpha1.SubagentsDisabledInitParameters{}},
				},
			},
			wantErr: "spec.forProvider.multiagent.multiagent20261001.subagents.enabled and spec.initProvider.multiagent.multiagent20261001.subagents.disabled are both set",
		},
		{
			name: "merged workflows disabled in forProvider and enabled in initProvider",
			forM: &v1alpha1.MultiagentParameters{
				Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{
					Workflows: &v1alpha1.WorkflowsParameters{Disabled: &v1alpha1.WorkflowsDisabledParameters{}},
				},
			},
			initM: &v1alpha1.MultiagentInitParameters{
				Multiagent20261001: &v1alpha1.Multiagent20261001InitParameters{
					Workflows: &v1alpha1.WorkflowsInitParameters{Enabled: &v1alpha1.WorkflowsEnabledInitParameters{}},
				},
			},
			wantErr: "spec.forProvider.multiagent.multiagent20261001.workflows.disabled and spec.initProvider.multiagent.multiagent20261001.workflows.enabled are both set",
		},
		{
			name: "skipped when being deleted",
			forM: &v1alpha1.MultiagentParameters{
				Coordinator:        coordFor,
				Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{},
			},
			deleted: true,
		},
		{
			name: "skipped when Observe-only",
			forM: &v1alpha1.MultiagentParameters{
				Coordinator:        coordFor,
				Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{},
			},
			policies: xpv2.ManagementPolicies{xpv2.ManagementActionObserve},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &v1alpha1.Agent{}
			a.SetName("agent-1")
			a.SetNamespace("team-a")
			policies := tc.policies
			if policies == nil {
				policies = xpv2.ManagementPolicies{xpv2.ManagementActionAll}
			}
			a.SetManagementPolicies(policies)
			a.Spec.ForProvider.Multiagent = tc.forM
			a.Spec.InitProvider.Multiagent = tc.initM
			if tc.deleted {
				now := metav1.Now()
				a.SetDeletionTimestamp(&now)
			}
			_, err := WithPreflightChecks(okSetup)(context.Background(), secretsClient(t), a)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("setup error = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "Agent team-a/agent-1: "+tc.wantErr) {
				t.Fatalf("setup error = %v, want it to contain %q", err, "Agent team-a/agent-1: "+tc.wantErr)
			}
		})
	}
}

func TestCheckAgentWebTools(t *testing.T) {
	domains := func(ds ...string) []*string {
		out := make([]*string, 0, len(ds))
		for _, d := range ds {
			out = append(out, new(d))
		}
		return out
	}
	forTools := func(cfg v1alpha1.ConfigsParameters) []v1alpha1.ToolsParameters {
		return []v1alpha1.ToolsParameters{{
			AgentToolset20260401: &v1alpha1.AgentToolset20260401Parameters{
				Configs: []v1alpha1.ConfigsParameters{cfg},
			},
		}}
	}
	initTools := func(cfg v1alpha1.ConfigsInitParameters) []v1alpha1.ToolsInitParameters {
		return []v1alpha1.ToolsInitParameters{{
			AgentToolset20260401: &v1alpha1.AgentToolset20260401InitParameters{
				Configs: []v1alpha1.ConfigsInitParameters{cfg},
			},
		}}
	}

	cases := []struct {
		name      string
		forTools  []v1alpha1.ToolsParameters
		initTools []v1alpha1.ToolsInitParameters
		policies  xpv2.ManagementPolicies
		deleted   bool
		wantErr   string
	}{
		{
			name:     "webFetch omitted domains (nil slices)",
			forTools: forTools(v1alpha1.ConfigsParameters{WebFetch: &v1alpha1.WebFetchParameters{Enabled: new(true)}}),
		},
		{
			name:     "webFetch allowedDomains only",
			forTools: forTools(v1alpha1.ConfigsParameters{WebFetch: &v1alpha1.WebFetchParameters{AllowedDomains: domains("docs.example.com")}}),
		},
		{
			name:     "webSearch blockedDomains only",
			forTools: forTools(v1alpha1.ConfigsParameters{WebSearch: &v1alpha1.WebSearchParameters{BlockedDomains: domains("ads.example.com")}}),
		},
		{
			name: "webFetch both allowedDomains and blockedDomains in forProvider",
			forTools: forTools(v1alpha1.ConfigsParameters{WebFetch: &v1alpha1.WebFetchParameters{
				AllowedDomains: domains("docs.example.com"),
				BlockedDomains: domains("ads.example.com"),
			}}),
			wantErr: "spec.forProvider.tools[0].agentToolset20260401.configs[0].webFetch sets both allowedDomains and blockedDomains",
		},
		{
			name: "webSearch both allowedDomains and blockedDomains in initProvider",
			initTools: initTools(v1alpha1.ConfigsInitParameters{WebSearch: &v1alpha1.WebSearchInitParameters{
				AllowedDomains: domains("docs.example.com"),
				BlockedDomains: domains("ads.example.com"),
			}}),
			wantErr: "spec.initProvider.tools[0].agentToolset20260401.configs[0].webSearch sets both allowedDomains and blockedDomains",
		},
		{
			name:     "webFetch explicit empty allowedDomains in forProvider",
			forTools: forTools(v1alpha1.ConfigsParameters{WebFetch: &v1alpha1.WebFetchParameters{AllowedDomains: []*string{}}}),
			wantErr:  "spec.forProvider.tools[0].agentToolset20260401.configs[0].webFetch.allowedDomains is an empty list",
		},
		{
			name:     "webFetch explicit empty blockedDomains in forProvider",
			forTools: forTools(v1alpha1.ConfigsParameters{WebFetch: &v1alpha1.WebFetchParameters{BlockedDomains: []*string{}}}),
			wantErr:  "spec.forProvider.tools[0].agentToolset20260401.configs[0].webFetch.blockedDomains is an empty list",
		},
		{
			name:      "webSearch explicit empty allowedDomains in initProvider",
			initTools: initTools(v1alpha1.ConfigsInitParameters{WebSearch: &v1alpha1.WebSearchInitParameters{AllowedDomains: []*string{}}}),
			wantErr:   "spec.initProvider.tools[0].agentToolset20260401.configs[0].webSearch.allowedDomains is an empty list",
		},
		{
			name:      "webSearch explicit empty blockedDomains in initProvider",
			initTools: initTools(v1alpha1.ConfigsInitParameters{WebSearch: &v1alpha1.WebSearchInitParameters{BlockedDomains: []*string{}}}),
			wantErr:   "spec.initProvider.tools[0].agentToolset20260401.configs[0].webSearch.blockedDomains is an empty list",
		},
		{
			name:      "merged webFetch allowedDomains in forProvider and blockedDomains in initProvider",
			forTools:  forTools(v1alpha1.ConfigsParameters{WebFetch: &v1alpha1.WebFetchParameters{AllowedDomains: domains("docs.example.com")}}),
			initTools: initTools(v1alpha1.ConfigsInitParameters{WebFetch: &v1alpha1.WebFetchInitParameters{BlockedDomains: domains("ads.example.com")}}),
			wantErr:   "spec.forProvider.tools[0].agentToolset20260401.configs[0].webFetch.allowedDomains and spec.initProvider.tools[0].agentToolset20260401.configs[0].webFetch.blockedDomains are both set",
		},
		{
			name:      "merged webSearch blockedDomains in forProvider and allowedDomains in initProvider",
			forTools:  forTools(v1alpha1.ConfigsParameters{WebSearch: &v1alpha1.WebSearchParameters{BlockedDomains: domains("ads.example.com")}}),
			initTools: initTools(v1alpha1.ConfigsInitParameters{WebSearch: &v1alpha1.WebSearchInitParameters{AllowedDomains: domains("docs.example.com")}}),
			wantErr:   "spec.forProvider.tools[0].agentToolset20260401.configs[0].webSearch.blockedDomains and spec.initProvider.tools[0].agentToolset20260401.configs[0].webSearch.allowedDomains are both set",
		},
		{
			name:     "skipped when being deleted",
			forTools: forTools(v1alpha1.ConfigsParameters{WebFetch: &v1alpha1.WebFetchParameters{AllowedDomains: []*string{}}}),
			deleted:  true,
		},
		{
			name:     "skipped when Observe-only",
			forTools: forTools(v1alpha1.ConfigsParameters{WebFetch: &v1alpha1.WebFetchParameters{AllowedDomains: []*string{}}}),
			policies: xpv2.ManagementPolicies{xpv2.ManagementActionObserve},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &v1alpha1.Agent{}
			a.SetName("agent-web")
			a.SetNamespace("team-a")
			policies := tc.policies
			if policies == nil {
				policies = xpv2.ManagementPolicies{xpv2.ManagementActionAll}
			}
			a.SetManagementPolicies(policies)
			a.Spec.ForProvider.Tools = tc.forTools
			a.Spec.InitProvider.Tools = tc.initTools
			if tc.deleted {
				now := metav1.Now()
				a.SetDeletionTimestamp(&now)
			}
			_, err := WithPreflightChecks(okSetup)(context.Background(), secretsClient(t), a)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("setup error = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "Agent team-a/agent-web: "+tc.wantErr) {
				t.Fatalf("setup error = %v, want it to contain %q", err, "Agent team-a/agent-web: "+tc.wantErr)
			}
		})
	}
}

// TestCheckAgentWebToolsJSONEmptySlice verifies that JSON decoding distinguishes
// omitted allowedDomains (nil) from explicit allowedDomains: [] (non-nil empty slice).
func TestCheckAgentWebToolsJSONEmptySlice(t *testing.T) {
	rawEmpty := `{"metadata":{"name":"a","namespace":"team-a"},"spec":{"managementPolicies":["*"],"forProvider":{"tools":[{"agentToolset20260401":{"configs":[{"webFetch":{"allowedDomains":[]}}]}}]}}}`
	var aEmpty v1alpha1.Agent
	if err := json.Unmarshal([]byte(rawEmpty), &aEmpty); err != nil {
		t.Fatal(err)
	}
	if _, err := WithPreflightChecks(okSetup)(context.Background(), secretsClient(t), &aEmpty); err == nil ||
		!strings.Contains(err.Error(), "allowedDomains is an empty list") {
		t.Fatalf("explicit [] error = %v, want empty list refusal", err)
	}

	rawOmitted := `{"metadata":{"name":"a","namespace":"team-a"},"spec":{"managementPolicies":["*"],"forProvider":{"tools":[{"agentToolset20260401":{"configs":[{"webFetch":{"enabled":true}}]}}]}}}`
	var aOmitted v1alpha1.Agent
	if err := json.Unmarshal([]byte(rawOmitted), &aOmitted); err != nil {
		t.Fatal(err)
	}
	if _, err := WithPreflightChecks(okSetup)(context.Background(), secretsClient(t), &aOmitted); err != nil {
		t.Fatalf("omitted allowedDomains error = %v, want none", err)
	}
}

func TestCheckCredentialAuth(t *testing.T) {
	unrestrictedFor := &v1alpha1.EnvironmentVariableNetworkingParameters{
		Unrestricted: &v1alpha1.NetworkingUnrestrictedParameters{},
	}
	unrestrictedInit := &v1alpha1.EnvironmentVariableNetworkingInitParameters{
		Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{},
	}
	valRef := selector("creds", "value")

	cases := []struct {
		name     string
		forAuth  *v1alpha1.AuthParameters
		initAuth *v1alpha1.AuthInitParameters
		policies xpv2.ManagementPolicies
		deleted  bool
		before   string
		after    string
	}{
		{
			name:    "staticBearer alone",
			forAuth: &v1alpha1.AuthParameters{StaticBearer: &v1alpha1.StaticBearerParameters{}},
		},
		{
			name: "staticBearer and mcpOauth in forProvider",
			forAuth: &v1alpha1.AuthParameters{
				StaticBearer: &v1alpha1.StaticBearerParameters{},
				McpOauth:     &v1alpha1.McpOauthParameters{},
			},
			before: "spec.forProvider.auth sets more than one auth variant (staticBearer, mcpOauth)",
			after:  "spec.forProvider.auth sets more than one auth variant (staticBearer, mcpOauth)",
		},
		{
			name: "all three variants in initProvider",
			initAuth: &v1alpha1.AuthInitParameters{
				StaticBearer:        &v1alpha1.StaticBearerInitParameters{},
				McpOauth:            &v1alpha1.McpOauthInitParameters{},
				EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{},
			},
			before: "spec.initProvider.auth sets more than one auth variant (staticBearer, mcpOauth, environmentVariable)",
			after:  "spec.initProvider.auth sets more than one auth variant (staticBearer, mcpOauth, environmentVariable)",
		},
		{
			name:     "merged staticBearer in forProvider and environmentVariable in initProvider",
			forAuth:  &v1alpha1.AuthParameters{StaticBearer: &v1alpha1.StaticBearerParameters{}},
			initAuth: &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{}},
			before:   "spec.forProvider.auth.staticBearer and spec.initProvider.auth.environmentVariable are both set",
			after:    "spec.forProvider.auth.staticBearer and spec.initProvider.auth.environmentVariable are both set",
		},
		{
			name: "environmentVariable complete in forProvider",
			forAuth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				SecretName:             new("API_KEY"),
				SecretValueWoSecretRef: valRef,
				Networking:             unrestrictedFor,
			}},
		},
		{
			name: "environmentVariable omits secretName in forProvider",
			forAuth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				SecretValueWoSecretRef: valRef,
				Networking:             unrestrictedFor,
			}},
			before: "spec.forProvider.auth.environmentVariable omits secretName",
			after:  "spec.forProvider.auth.environmentVariable omits secretName",
		},
		{
			name: "environmentVariable empty secretName in forProvider",
			forAuth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				SecretName:             new(""),
				SecretValueWoSecretRef: valRef,
				Networking:             unrestrictedFor,
			}},
			before: "spec.forProvider.auth.environmentVariable omits secretName",
			after:  "spec.forProvider.auth.environmentVariable omits secretName",
		},
		{
			name: "environmentVariable omits secretValueWoSecretRef in forProvider",
			forAuth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				SecretName: new("API_KEY"),
				Networking: unrestrictedFor,
			}},
			before: "spec.forProvider.auth.environmentVariable omits secretValueWoSecretRef",
			after:  "spec.forProvider.auth.environmentVariable omits secretValueWoSecretRef",
		},
		{
			name: "environmentVariable omits both secretName and secretValueWoSecretRef in forProvider",
			forAuth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				Networking: unrestrictedFor,
			}},
			before: "spec.forProvider.auth.environmentVariable omits secretName and secretValueWoSecretRef",
			after:  "spec.forProvider.auth.environmentVariable omits secretName and secretValueWoSecretRef",
		},
		{
			name: "environmentVariable only in initProvider omits secretValueWoSecretRef: refused before create, allowed after",
			initAuth: &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
				SecretName: new("API_KEY"),
				Networking: unrestrictedInit,
			}},
			before: "spec.initProvider.auth.environmentVariable omits secretValueWoSecretRef",
		},
		{
			name: "environmentVariable only in initProvider omits secretName: refused before create, allowed after",
			initAuth: &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
				SecretValueWoSecretRef: valRef,
				Networking:             unrestrictedInit,
			}},
			before: "spec.initProvider.auth.environmentVariable omits secretName",
		},
		{
			name: "environmentVariable split across forProvider and initProvider (valid)",
			forAuth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				SecretName:             new("API_KEY"),
				SecretValueWoSecretRef: valRef,
			}},
			initAuth: &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
				Networking: unrestrictedInit,
			}},
		},
		{
			name: "environmentVariable secretName in initProvider, value and networking in forProvider (valid)",
			forAuth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				SecretValueWoSecretRef: valRef,
				Networking:             unrestrictedFor,
			}},
			initAuth: &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
				SecretName: new("API_KEY"),
			}},
		},
		{
			name: "environmentVariable secretName in forProvider and secretValueWoSecretRef only in initProvider: allowed before create, refused after",
			forAuth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				SecretName: new("API_KEY"),
				Networking: unrestrictedFor,
			}},
			initAuth: &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
				SecretValueWoSecretRef: valRef,
			}},
			after: "spec.forProvider.auth.environmentVariable omits secretValueWoSecretRef",
		},
		{
			name: "skipped when being deleted",
			forAuth: &v1alpha1.AuthParameters{
				StaticBearer: &v1alpha1.StaticBearerParameters{},
				McpOauth:     &v1alpha1.McpOauthParameters{},
			},
			deleted: true,
		},
		{
			name: "skipped when Observe-only",
			forAuth: &v1alpha1.AuthParameters{
				StaticBearer: &v1alpha1.StaticBearerParameters{},
				McpOauth:     &v1alpha1.McpOauthParameters{},
			},
			policies: xpv2.ManagementPolicies{xpv2.ManagementActionObserve},
		},
	}

	for _, tc := range cases {
		for _, isCreated := range []bool{false, true} {
			want := tc.before
			if isCreated {
				want = tc.after
			}
			t.Run(fmt.Sprintf("%s/created=%t", tc.name, isCreated), func(t *testing.T) {
				c := &v1alpha1.VaultCredential{}
				c.SetName("cred-1")
				c.SetNamespace("team-a")
				policies := tc.policies
				if policies == nil {
					policies = xpv2.ManagementPolicies{xpv2.ManagementActionAll}
				}
				c.SetManagementPolicies(policies)
				c.Spec.ForProvider.Auth = tc.forAuth
				c.Spec.InitProvider.Auth = tc.initAuth
				if isCreated {
					meta.SetExternalName(c, "vcrd_1")
				}
				if tc.deleted {
					now := metav1.Now()
					c.SetDeletionTimestamp(&now)
				}
				kube := secretsClient(t, secret("team-a", "creds", map[string]string{"value": fakeSecretValue}))
				_, err := WithPreflightChecks(okSetup)(context.Background(), kube, c)
				if want == "" {
					if err != nil {
						t.Fatalf("setup error = %v, want none", err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "VaultCredential team-a/cred-1: "+want) {
					t.Fatalf("setup error = %v, want it to contain %q", err, "VaultCredential team-a/cred-1: "+want)
				}
			})
		}
	}
}
