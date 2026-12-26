// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

const fakeGitHubToken = "ghp-fake-token-0000"

func newDeployment(name string) *v1alpha1.Deployment {
	d := &v1alpha1.Deployment{}
	d.Name, d.Namespace, d.UID = name, "default", types.UID("uid-"+name)
	d.Spec.ForProvider.Name = new(name)
	d.Spec.ForProvider.EnvironmentID = new("env_fake1")
	d.Spec.ForProvider.Agent = &v1alpha1.DeploymentAgentParameters{
		Agent: &v1alpha1.AgentAgentParameters{ID: new("agent_fake1")},
	}
	d.Spec.ForProvider.InitialEvents = []v1alpha1.InitialEventsParameters{{
		UserMessage: &v1alpha1.UserMessageParameters{
			Content: []v1alpha1.UserMessageContentParameters{{
				Text: &v1alpha1.ContentTextParameters{Text: new("Run daily triage.")},
			}},
		},
	}}
	d.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	return d
}

func newGitHubDeployment(name string) *v1alpha1.Deployment {
	d := newDeployment(name)
	d.Spec.ForProvider.Resources = []v1alpha1.ResourcesParameters{{
		GithubRepository: &v1alpha1.GithubRepositoryParameters{
			URL:                           new("https://github.com/example/private-repo"),
			AuthorizationTokenWoSecretRef: ref("github", "token"),
			AuthorizationTokenWoVersion:   new(float64(1)),
		},
	}}
	return d
}

func archivedDeploymentIDs(api *fakeapi.Server) []string {
	var out []string
	for _, d := range api.Objects(fakeapi.Deployments) {
		if d["archived_at"] != nil {
			out = append(out, d["id"].(string))
		}
	}
	return out
}

func TestDeploymentLifecycle(t *testing.T) {
	api, url := newFakeAPI(t)
	d := newDeployment("nightly")
	r := config.GetProviderNamespaced().Resources["anthropic_beta_deployment"]
	h := newHarness(t, d, r, url)

	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	id := meta.GetExternalName(d)
	if !strings.HasPrefix(id, "dpl_fake") {
		t.Fatalf("external name after create = %q, want the API's ID", id)
	}
	if got := api.Writes(fakeapi.Deployments); got != 1 {
		t.Fatalf("%d API writes for the create, want 1", got)
	}
	h.settle(apiWrites{api})

	d.Spec.ForProvider.Description = new("Nightly triage deployment")
	writes := api.Writes(fakeapi.Deployments)
	if got := h.poll(); got != "update" {
		t.Fatalf("poll after description edit: %s, want update", got)
	}
	if got := api.Writes(fakeapi.Deployments) - writes; got != 1 {
		t.Errorf("%d API writes for the edit, want 1", got)
	}
	got, _ := api.Get(id)
	if got["description"] != "Nightly triage deployment" {
		t.Errorf("deployment description = %v, want Nightly triage deployment", got["description"])
	}
	h.settle(apiWrites{api})

	if err := h.delete(); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if archived := archivedDeploymentIDs(api); !slices.Equal(archived, []string{id}) {
		t.Errorf("archived deployments = %v, want [%s]", archived, id)
	}
}

func TestDeploymentAdoptThenDelete(t *testing.T) {
	api, url := newFakeAPI(t)
	id, err := api.Seed(fakeapi.Deployments, "", map[string]any{
		"name":           "adopted",
		"environment_id": "env_fake1",
		"agent":          map[string]any{"type": "agent", "id": "agent_fake1"},
		"initial_events": []any{
			map[string]any{
				"type":    "user.message",
				"content": []any{map[string]any{"type": "text", "text": "Run daily triage."}},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := newDeployment("adopted")
	meta.SetExternalName(d, id)
	r := config.GetProviderNamespaced().Resources["anthropic_beta_deployment"]
	h := newHarness(t, d, r, url)

	h.settle(apiWrites{api})
	if err := h.delete(); err != nil {
		t.Fatalf("Delete() of adopted deployment error = %v", err)
	}
	if archived := archivedDeploymentIDs(api); !slices.Equal(archived, []string{id}) {
		t.Errorf("archived deployments = %v, want [%s]", archived, id)
	}
}

func TestDeploymentGitHubAuthorizationTokenSecret(t *testing.T) {
	r := config.GetProviderNamespaced().Resources["anthropic_beta_deployment"]

	for _, tc := range []struct {
		name    string
		secrets []client.Object
		want    string
	}{
		{
			name: "no Secret",
			want: `spec.forProvider.resources[0].githubRepository.authorizationTokenWoSecretRef names Secret "github", which does not exist`,
		},
		{
			name:    "missing key",
			secrets: []client.Object{secretObj("github", map[string]string{"other": fakeGitHubToken})},
			want:    `spec.forProvider.resources[0].githubRepository.authorizationTokenWoSecretRef names key "token" of Secret "github", which has no such key`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newGitHubDeployment("repo-missing")
			h := newHarness(t, d, r, noRequests(t), tc.secrets...)
			_, err := h.conn.Connect(context.Background(), d)
			if err == nil {
				t.Fatal("Connect() succeeded, want a refusal")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Connect() error = %q, want it to contain %q", err, tc.want)
			}
			if strings.Contains(err.Error(), fakeGitHubToken) {
				t.Errorf("Connect() error quotes the Secret value: %q", err)
			}
		})
	}

	t.Run("create rotate and delete without secret", func(t *testing.T) {
		api, url := newFakeAPI(t)
		d := newGitHubDeployment("repo-live")
		s := secretObj("github", map[string]string{"token": fakeGitHubToken})
		h := newHarness(t, d, r, url, s)

		if got := h.poll(); got != "create" {
			t.Fatalf("first poll: %s, want create", got)
		}
		id := meta.GetExternalName(d)
		if !api.WriteOnlyEquals(id, "resources[0].authorization_token", fakeGitHubToken) {
			t.Fatal("fake API did not receive initial authorization_token")
		}
		h.settle(apiWrites{api})

		// Updating the Secret alone sends nothing.
		const rotatedToken = "ghp-fake-token-0002"
		s.Data["token"] = []byte(rotatedToken)
		if err := h.kube.Update(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		h.settle(apiWrites{api})
		if !api.WriteOnlyEquals(id, "resources[0].authorization_token", fakeGitHubToken) {
			t.Error("authorization_token changed without bumping authorizationTokenWoVersion")
		}

		// Bumping authorizationTokenWoVersion sends one update with the rotated token.
		d.Spec.ForProvider.Resources[0].GithubRepository.AuthorizationTokenWoVersion = new(float64(2))
		writes := api.Writes(fakeapi.Deployments)
		if got := h.poll(); got != "update" {
			t.Fatalf("poll after version bump: %s, want update", got)
		}
		if got := api.Writes(fakeapi.Deployments) - writes; got != 1 {
			t.Errorf("%d API writes for rotation, want 1", got)
		}
		if !api.WriteOnlyEquals(id, "resources[0].authorization_token", rotatedToken) {
			t.Error("fake API did not receive rotated authorization_token")
		}
		h.settle(apiWrites{api})

		// Delete still works when the Secret is gone.
		removeSecretAndMarkDeleted(t, h, s)
		if err := h.delete(); err != nil {
			t.Fatalf("Delete() with Secret gone error = %v", err)
		}
		if archived := archivedDeploymentIDs(api); !slices.Equal(archived, []string{id}) {
			t.Errorf("archived deployments = %v, want [%s]", archived, id)
		}
	})
}
