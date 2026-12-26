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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced"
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

	t.Run("unrelated edit preserves github authorization token", func(t *testing.T) {
		api, url := newFakeAPI(t)
		d := newGitHubDeployment("repo-desc-edit")
		s := secretObj("github", map[string]string{"token": fakeGitHubToken})
		h := newHarness(t, d, r, url, s)

		if got := h.poll(); got != "create" {
			t.Fatalf("first poll: %s, want create", got)
		}
		id := meta.GetExternalName(d)
		h.settle(apiWrites{api})

		// Editing description resends resources whole; the Secret's token must survive.
		d.Spec.ForProvider.Description = new("updated description")
		if got := h.poll(); got != "update" {
			t.Fatalf("poll after description edit: %s, want update", got)
		}
		if !api.WriteOnlyEquals(id, "resources[0].authorization_token", fakeGitHubToken) {
			t.Fatal("unrelated description edit dropped resources[0].authorization_token")
		}
		h.settle(apiWrites{api})
	})

	t.Run("adoption refuses undeclared resources", func(t *testing.T) {
		api, url := newFakeAPI(t)
		id, err := api.Seed(fakeapi.Deployments, "", map[string]any{
			"name":           "adopted-repo",
			"environment_id": "env_fake1",
			"agent":          map[string]any{"type": "agent", "id": "agent_fake1"},
			"initial_events": []any{
				map[string]any{
					"type":    "user.message",
					"content": []any{map[string]any{"type": "text", "text": "Run daily triage."}},
				},
			},
			"resources": []any{
				map[string]any{
					"type":                "github_repository",
					"url":                 "https://github.com/example/private-repo",
					"authorization_token": fakeGitHubToken,
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		d := newDeployment("adopted-repo")
		meta.SetExternalName(d, id)
		h := newHarness(t, d, r, url)

		ec := h.connect()
		_, err = ec.Observe(context.Background(), d)
		if err == nil || !strings.Contains(err.Error(), "refusing to late-initialize") || !strings.Contains(err.Error(), "resources") {
			t.Fatalf("Observe() on adopted deployment with undeclared resources = %v, want refusal naming resources", err)
		}
		if got := api.Writes(fakeapi.Deployments); got != 0 {
			t.Errorf("%d API writes on refused adoption, want 0", got)
		}
		if !api.WriteOnlyEquals(id, "resources[0].authorization_token", fakeGitHubToken) {
			t.Error("adopted deployment lost its stored authorization_token")
		}
	})

	t.Run("initProvider github authorization token refused", func(t *testing.T) {
		d := newDeployment("repo-init")
		d.Spec.InitProvider.Resources = []v1alpha1.ResourcesInitParameters{{
			GithubRepository: &v1alpha1.GithubRepositoryInitParameters{
				URL:                           new("https://github.com/example/private-repo"),
				AuthorizationTokenWoSecretRef: ref("github", "token"),
				AuthorizationTokenWoVersion:   new(float64(1)),
			},
		}}
		s := secretObj("github", map[string]string{"token": fakeGitHubToken})
		h := newHarness(t, d, r, noRequests(t), s)
		_, err := h.conn.Connect(context.Background(), d)
		if err == nil || !strings.Contains(err.Error(), "spec.initProvider.resources[0].githubRepository") {
			t.Fatalf("Connect() with initProvider github token = %v, want refusal", err)
		}
	})
}

func TestDeploymentScheduleSettles(t *testing.T) {
	api, url := newFakeAPI(t)
	d := newDeployment("scheduled")
	d.Spec.ForProvider.Schedule = &v1alpha1.ScheduleParameters{
		Cron: &v1alpha1.CronParameters{
			Expression: new("0 9 * * 1-5"),
			Timezone:   new("UTC"),
		},
	}
	r := config.GetProviderNamespaced().Resources["anthropic_beta_deployment"]
	h := newHarness(t, d, r, url)

	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	h.settle(apiWrites{api})
	if d.Status.AtProvider.Schedule == nil || d.Status.AtProvider.Schedule.Cron == nil || len(d.Status.AtProvider.Schedule.Cron.UpcomingRunsAt) == 0 {
		t.Errorf("atProvider.schedule.cron.upcomingRunsAt = %+v, want non-empty list", d.Status.AtProvider.Schedule)
	}
}

func TestDeploymentResolveReferences(t *testing.T) {
	const ns = "team-a"
	s := runtime.NewScheme()
	if err := namespaced.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	env := &v1alpha1.Environment{ObjectMeta: metav1.ObjectMeta{Name: "env-a", Namespace: ns}}
	meta.SetExternalName(env, "env_01a")
	ag := &v1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "agent-a", Namespace: ns}}
	meta.SetExternalName(ag, "agent_01a")
	vlt := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: "vault-a", Namespace: ns}}
	meta.SetExternalName(vlt, "vlt_01a")
	ms := &v1alpha1.MemoryStore{ObjectMeta: metav1.ObjectMeta{Name: "store-a", Namespace: ns}}
	meta.SetExternalName(ms, "memstore_01a")

	kube := fake.NewClientBuilder().WithScheme(s).WithObjects(env, ag, vlt, ms).Build()
	d := &v1alpha1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "dep-refs", Namespace: ns},
		Spec: v1alpha1.DeploymentSpec{
			ForProvider: v1alpha1.DeploymentParameters{
				EnvironmentIDRef: &xpv2.NamespacedReference{Name: "env-a"},
				Agent: &v1alpha1.DeploymentAgentParameters{
					Agent: &v1alpha1.AgentAgentParameters{IDRef: &xpv2.NamespacedReference{Name: "agent-a"}},
				},
				VaultIdsRefs: []xpv2.NamespacedReference{{Name: "vault-a"}},
				Resources: []v1alpha1.ResourcesParameters{{
					MemoryStore: &v1alpha1.MemoryStoreParameters{
						MemoryStoreIDRef: &xpv2.NamespacedReference{Name: "store-a"},
					},
				}},
			},
		},
	}
	if err := d.ResolveReferences(context.Background(), kube); err != nil {
		t.Fatalf("ResolveReferences() error = %v", err)
	}
	if d.Spec.ForProvider.EnvironmentID == nil || *d.Spec.ForProvider.EnvironmentID != "env_01a" {
		t.Errorf("environmentId = %v, want env_01a", d.Spec.ForProvider.EnvironmentID)
	}
	if d.Spec.ForProvider.Agent.Agent.ID == nil || *d.Spec.ForProvider.Agent.Agent.ID != "agent_01a" {
		t.Errorf("agent.agent.id = %v, want agent_01a", d.Spec.ForProvider.Agent.Agent.ID)
	}
	if len(d.Spec.ForProvider.VaultIds) != 1 || *d.Spec.ForProvider.VaultIds[0] != "vlt_01a" {
		t.Errorf("vaultIds = %v, want [vlt_01a]", d.Spec.ForProvider.VaultIds)
	}
	if got := d.Spec.ForProvider.Resources[0].MemoryStore.MemoryStoreID; got == nil || *got != "memstore_01a" {
		t.Errorf("resources[0].memoryStore.memoryStoreId = %v, want memstore_01a", got)
	}
}
