// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	xpmeta "github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

// onceScenario is a check that runs once, on resources of its own, beside
// the per-kind scenarios.
type onceScenario struct {
	name string
	// needs lists the kinds E2E_KINDS must select for it to run.
	needs []fakeapi.Kind
	run   func(t *testing.T)
}

var onceScenarios = []onceScenario{
	{"refusal-echoing-a-secret", []fakeapi.Kind{fakeapi.Agents, fakeapi.Credentials}, refusalEchoingASecret},
	{"agent-mcp-url-from-secret", []fakeapi.Kind{fakeapi.Agents}, agentMCPURLFromSecret},
	{"credential-auth-types", []fakeapi.Kind{fakeapi.Credentials}, credentialAuthTypes},
	{"credential-without-networking-refused", []fakeapi.Kind{fakeapi.Credentials}, credentialWithoutNetworkingRefused},
	{"vault-id-selector", []fakeapi.Kind{fakeapi.Vaults, fakeapi.Credentials}, vaultIDSelector},
	{"cluster-provider-config", []fakeapi.Kind{fakeapi.Vaults}, clusterProviderConfig},
	{"namespaced-base-url-refused", []fakeapi.Kind{fakeapi.Vaults}, namespacedBaseURLRefused},
	{"skill-adopt-different-files", []fakeapi.Kind{fakeapi.Skills}, skillAdoptDifferentFiles},
	{"forced-replacement-refused", []fakeapi.Kind{fakeapi.Vaults, fakeapi.Credentials}, forcedReplacementRefused},
	{"adopt-empty-variants", []fakeapi.Kind{fakeapi.Agents, fakeapi.Environments}, adoptEmptyVariants},
	{"adopt-mcp-servers", []fakeapi.Kind{fakeapi.Agents}, adoptMCPServers},
	{"agent-model-policy", []fakeapi.Kind{fakeapi.Agents}, agentModelPolicy},
}

// secretObject makes a Secret in the run's namespace holding data.
func secretObject(t *testing.T, name string, data map[string]string) *corev1.Secret {
	t.Helper()
	s := &corev1.Secret{ObjectMeta: meta(name), StringData: data}
	create(t, s)
	return s
}

// selector reads key from the Secret name.
func selector(name, key string) *xpv2.LocalSecretKeySelector {
	return &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: name}, Key: key}
}

// newMCPAgent returns an agent with one MCP server whose URL is read from
// the url key of the Secret secret.
func newMCPAgent(name, secret string) *v1alpha1.Agent {
	a := agentCase.newMR(name).(*v1alpha1.Agent)
	a.Spec.ForProvider.McpServers = []v1alpha1.McpServersParameters{{URL: &v1alpha1.URLParameters{
		Name: str("tools"), URLSecretRef: selector(secret, "url"),
	}}}
	return a
}

// mcpServerURL returns the URL of an agent's first MCP server in the fake.
func mcpServerURL(id string) string {
	servers, _ := field(id, "mcp_servers").([]any)
	if len(servers) == 0 {
		return ""
	}
	s, _ := servers[0].(map[string]any)
	u, _ := s["url"].(string)
	return u
}

// refusalEchoingASecret: the API refuses a create with a 400 whose message
// echoes the request body, a Secret's value included. Synced=False carries
// the refusal, and the value appears nowhere: not in the resource, its
// events or the provider's log (noSecretLeaks scans those at the end, and
// the copies kept of these resources). Once the API takes the create, the
// resource becomes Ready. The same holds for an update the API refuses.
func refusalEchoingASecret(t *testing.T) {
	for _, tc := range []struct {
		name string
		// data is the Secret, named after the resource, it reads value from.
		data  map[string]string
		value string
		mr    func(name string) xpresource.Managed
		// sent reports whether the fake holds the Secret's value.
		sent func(id string) bool
	}{
		{
			name: "echo-credential", data: map[string]string{"token": fakeEchoToken, "url": credentialMCPURL("echo-credential")},
			value: fakeEchoToken,
			mr:    func(name string) xpresource.Managed { return newCredential(name, name) },
			sent:  func(id string) bool { return e2e.api.WriteOnlyEquals(id, "auth.token", fakeEchoToken) },
		},
		{
			name: "echo-agent", data: map[string]string{"url": fakeEchoMCPURL}, value: fakeEchoMCPURL,
			mr:   func(name string) xpresource.Managed { return newMCPAgent(name, name) },
			sent: func(id string) bool { return mcpServerURL(id) == fakeEchoMCPURL },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			secretObject(t, tc.name, tc.data)
			undo := e2e.api.Refuse(tc.name)
			defer undo()
			mg := create(t, tc.mr(tc.name))
			eventually(t, 2*time.Minute, "Synced=False with the API's refusal", func() (bool, string) {
				get(t, mg)
				c := mg.GetCondition(xpv2.TypeSynced)
				return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, fakeapi.RefusalPrefix) &&
					strings.Contains(c.Message, "400"), conditions(mg)
			})
			if c := mg.GetCondition(xpv2.TypeSynced); strings.Contains(c.Message, tc.value) {
				t.Error("Synced=False holds the Secret's value the API echoed")
			}
			for _, e := range events(t, tc.name) {
				if strings.Contains(e.Message, tc.value) {
					t.Errorf("event %s holds the Secret's value the API echoed", e.Reason)
				}
			}
			undo()
			id := ready(t, mg)
			if !tc.sent(id) {
				t.Error("the API does not hold the Secret's value after the create")
			}
			remove(t, mg)
			gone(t, mg)
		})
	}
	t.Run("echo-credential-update", func(t *testing.T) {
		t.Parallel()
		const name = "echo-credential-update"
		ctx := context.Background()
		secret := secretObject(t, name, map[string]string{"token": fakeTokenV1, "url": credentialMCPURL(name)})
		mg := create(t, newCredential(name, name))
		id := ready(t, mg)
		undo := e2e.api.Refuse(name)
		defer undo()
		secret.StringData = map[string]string{"token": fakeEchoTokenTwo}
		if err := e2e.kube.Update(ctx, secret); err != nil {
			t.Fatal(err)
		}
		change(t, mg, func() { mg.Spec.ForProvider.Auth.StaticBearer.TokenWoVersion = new(2.0) })
		eventually(t, 2*time.Minute, "Synced=False with the API's refusal of the update", func() (bool, string) {
			get(t, mg)
			c := mg.GetCondition(xpv2.TypeSynced)
			return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, fakeapi.RefusalPrefix), conditions(mg)
		})
		if c := mg.GetCondition(xpv2.TypeSynced); strings.Contains(c.Message, fakeEchoTokenTwo) {
			t.Error("Synced=False holds the Secret's value the API echoed")
		}
		for _, e := range events(t, name) {
			if strings.Contains(e.Message, fakeEchoTokenTwo) {
				t.Errorf("event %s holds the Secret's value the API echoed", e.Reason)
			}
		}
		undo()
		eventually(t, 2*time.Minute, "the new token to reach the API", func() (bool, string) {
			return e2e.api.WriteOnlyEquals(id, "auth.token", fakeEchoTokenTwo), ""
		})
		remove(t, mg)
		gone(t, mg)
	})
}

// agentMCPURLFromSecret: an agent's MCP server URL comes from a Secret. The
// agent is created with it, settles, and a new URL in the Secret is put to
// the API with one update: the URL is a plain argument, not a write-only one.
func agentMCPURLFromSecret(t *testing.T) {
	const name = "agent-mcp-url"
	ctx := context.Background()
	secret := secretObject(t, name, map[string]string{"url": fakeAgentMCPURL})
	mg := newMCPAgent(name, name)
	create(t, mg)
	id := ready(t, mg)
	if mcpServerURL(id) != fakeAgentMCPURL {
		t.Fatal("the agent's MCP server URL in the API is not the Secret's")
	}
	afterFirstPoll(t, id)
	settle(t, id)
	writes := e2e.api.ObjectWrites(id)

	secret.StringData = map[string]string{"url": fakeAgentMCPURLTwo}
	if err := e2e.kube.Update(ctx, secret); err != nil {
		t.Fatal(err)
	}
	eventually(t, 2*poll+time.Minute, "the Secret's new URL to reach the API", func() (bool, string) {
		return mcpServerURL(id) == fakeAgentMCPURLTwo, ""
	})
	settle(t, id)
	if got := e2e.api.ObjectWrites(id) - writes; got != 1 {
		t.Errorf("%d writes for the new URL, want 1: %v", got, requestsFor(id))
	}
	remove(t, mg)
	gone(t, mg)
}

// credentialAuthTypes: an mcp_oauth credential and an environment_variable
// credential, with every sensitive value from a Secret, are created with
// those values and settle. The OAuth one then rotates its refresh token by a
// version bump: one update, which keeps the rest of the refresh settings.
func credentialAuthTypes(t *testing.T) {
	t.Run("mcp-oauth", func(t *testing.T) {
		t.Parallel()
		const name = "oauth-credential"
		ctx := context.Background()
		secret := secretObject(t, name, map[string]string{
			"access": fakeAccessToken, "refresh": fakeRefreshToken, "endpoint": fakeTokenEndpoint, "url": credentialMCPURL(name),
		})
		mg := &v1alpha1.VaultCredential{ObjectMeta: meta(name), Spec: v1alpha1.VaultCredentialSpec{ManagedResourceSpec: spec(),
			ForProvider: v1alpha1.VaultCredentialParameters{
				VaultIDRef:  &xpv2.NamespacedReference{Name: credentialParent},
				DisplayName: str(name),
				Auth: &v1alpha1.AuthParameters{McpOauth: &v1alpha1.McpOauthParameters{
					AccessTokenWoSecretRef: selector(name, "access"),
					AccessTokenWoVersion:   new(1.0),
					McpServerURLSecretRef:  selector(name, "url"),
					Refresh: &v1alpha1.RefreshParameters{
						ClientID:                str("e2e-client"),
						RefreshTokenWoSecretRef: *selector(name, "refresh"),
						RefreshTokenWoVersion:   new(1.0),
						TokenEndpointSecretRef:  *selector(name, "endpoint"),
						TokenEndpointAuth:       &v1alpha1.TokenEndpointAuthParameters{None: &v1alpha1.TokenEndpointAuthNoneParameters{}},
					},
				}},
			}}}
		create(t, mg)
		id := ready(t, mg)
		if !e2e.api.WriteOnlyEquals(id, "auth.access_token", fakeAccessToken) ||
			!e2e.api.WriteOnlyEquals(id, "auth.refresh.refresh_token", fakeRefreshToken) {
			t.Fatal("the fake did not receive the Secret's access and refresh tokens")
		}
		refresh := func() map[string]any {
			auth, _ := field(id, "auth").(map[string]any)
			r, _ := auth["refresh"].(map[string]any)
			return r
		}
		if r := refresh(); r["token_endpoint"] != fakeTokenEndpoint || r["client_id"] != "e2e-client" {
			t.Fatal("the credential's refresh settings in the API are not the spec's")
		}
		afterFirstPoll(t, id)
		settle(t, id)
		writes := e2e.api.ObjectWrites(id)

		secret.StringData = map[string]string{"refresh": fakeRefreshTwo}
		if err := e2e.kube.Update(ctx, secret); err != nil {
			t.Fatal(err)
		}
		change(t, mg, func() { mg.Spec.ForProvider.Auth.McpOauth.Refresh.RefreshTokenWoVersion = new(2.0) })
		eventually(t, 2*time.Minute, "the new refresh token to reach the API", func() (bool, string) {
			return e2e.api.WriteOnlyEquals(id, "auth.refresh.refresh_token", fakeRefreshTwo), ""
		})
		settle(t, id)
		if got := e2e.api.ObjectWrites(id) - writes; got != 1 {
			t.Errorf("%d writes for the rotation, want 1: %v", got, requestsFor(id))
		}
		if r := refresh(); r["token_endpoint"] != fakeTokenEndpoint || r["client_id"] != "e2e-client" {
			t.Error("the rotation lost the credential's other refresh settings")
		}
		if !e2e.api.WriteOnlyEquals(id, "auth.access_token", fakeAccessToken) {
			t.Error("the rotation changed the access token")
		}
		remove(t, mg)
		gone(t, mg)
	})
	t.Run("environment-variable", func(t *testing.T) {
		t.Parallel()
		const name = "variable-credential"
		secretObject(t, name, map[string]string{"value": fakeSecretValue})
		mg := &v1alpha1.VaultCredential{ObjectMeta: meta(name), Spec: v1alpha1.VaultCredentialSpec{ManagedResourceSpec: spec(),
			ForProvider: v1alpha1.VaultCredentialParameters{
				VaultIDRef:  &xpv2.NamespacedReference{Name: credentialParent},
				DisplayName: str(name),
				Auth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
					SecretName:             str("E2E_FAKE_VARIABLE"),
					SecretValueWoSecretRef: selector(name, "value"),
					SecretValueWoVersion:   new(1.0),
					Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{
						Limited: &v1alpha1.NetworkingLimitedParameters{AllowedHosts: []*string{str("api.e2e.invalid")}},
					},
				}},
			}}}
		create(t, mg)
		id := ready(t, mg)
		if !e2e.api.WriteOnlyEquals(id, "auth.secret_value", fakeSecretValue) {
			t.Fatal("the fake did not receive the Secret's value")
		}
		afterFirstPoll(t, id)
		settle(t, id)
		remove(t, mg)
		gone(t, mg)
	})
}

// credentialWithoutNetworkingRefused: the API requires networking for an
// environment variable credential, so the provider refuses one whose spec
// sets none, with Synced=False naming the field, and sends nothing. Given
// networking, it is created. Networking taken out again is refused the same
// way, with no write, and the refused resource can still be deleted.
func credentialWithoutNetworkingRefused(t *testing.T) {
	const name = "no-networking-credential"
	const refusal = "spec.forProvider.auth.environmentVariable sets no networking"
	secretObject(t, name, map[string]string{"value": fakeSecretValue})
	mg := &v1alpha1.VaultCredential{ObjectMeta: meta(name), Spec: v1alpha1.VaultCredentialSpec{ManagedResourceSpec: spec(),
		ForProvider: v1alpha1.VaultCredentialParameters{
			VaultIDRef:  &xpv2.NamespacedReference{Name: credentialParent},
			DisplayName: str(name),
			Auth: &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
				SecretName:             str("E2E_FAKE_VARIABLE"),
				SecretValueWoSecretRef: selector(name, "value"),
				SecretValueWoVersion:   new(1.0),
			}},
		}}}
	create(t, mg)
	refused := func(what string) {
		t.Helper()
		eventually(t, 2*time.Minute, what, func() (bool, string) {
			get(t, mg)
			c := mg.GetCondition(xpv2.TypeSynced)
			return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, refusal), conditions(mg)
		})
	}
	refused("Synced=False naming the missing networking")
	var writes []string
	for _, r := range e2e.api.Requests() {
		if r.Name == name && r.Method != "GET" {
			writes = append(writes, r.String())
		}
	}
	if len(writes) != 0 {
		t.Fatalf("writes for %s: %v, want none", name, writes)
	}

	change(t, mg, func() {
		mg.Spec.ForProvider.Auth.EnvironmentVariable.Networking = &v1alpha1.EnvironmentVariableNetworkingParameters{
			Unrestricted: &v1alpha1.NetworkingUnrestrictedParameters{},
		}
	})
	id := ready(t, mg)
	afterFirstPoll(t, id)
	settle(t, id)
	before := e2e.api.ObjectWrites(id)

	change(t, mg, func() { mg.Spec.ForProvider.Auth.EnvironmentVariable.Networking = nil })
	refused("Synced=False naming the networking taken out")
	// A poll interval and more: still nothing sent.
	time.Sleep(poll + 10*time.Second)
	if got := e2e.api.ObjectWrites(id) - before; got != 0 {
		t.Errorf("%d writes after networking was taken out, want 0: %v", got, requestsFor(id))
	}
	remove(t, mg)
	gone(t, mg)
	if !e2e.api.Deleted(id) {
		t.Errorf("the refused credential %s was not deleted with its resource", id)
	}
}

// vaultIDSelector: a credential names its vault by a label selector; the
// selector resolves to that vault's ID, and the credential is made in it.
func vaultIDSelector(t *testing.T) {
	labels := map[string]string{"e2e.agentkourier.dev/vault": "selected"}
	vault := vaultCase.newMR("selected-vault")
	vault.SetLabels(labels)
	create(t, vault)
	vid := ready(t, vault)

	cred := credentialCase.mr(t, "selector-credential").(*v1alpha1.VaultCredential)
	cred.Spec.ForProvider.VaultIDRef = nil
	cred.Spec.ForProvider.VaultIDSelector = &xpv2.NamespacedSelector{MatchLabels: labels}
	create(t, cred)
	id := ready(t, cred)
	if got := cred.Spec.ForProvider.VaultID; got == nil || *got != vid {
		t.Errorf("spec.forProvider.vaultId = %v, want the selected vault %s", got, vid)
	}
	if got := field(id, "vault_id"); got != vid {
		t.Errorf("the credential is in vault %v, want the selected vault %s", got, vid)
	}
	remove(t, cred)
	gone(t, cred)
	remove(t, vault)
	gone(t, vault)
}

// clusterProviderConfig: a resource names a second ClusterProviderConfig,
// with a key of its own, whose Secret is in the run's namespace, and is
// created through it.
func clusterProviderConfig(t *testing.T) {
	ctx := context.Background()
	creds, err := json.Marshal(map[string]string{"api_key": fakeClusterAPIKey, "base_url": e2e.apiURL})
	if err != nil {
		t.Fatal(err)
	}
	secretObject(t, "cluster-creds", map[string]string{"credentials": string(creds)})
	pc := &v1beta1.ClusterProviderConfig{
		ObjectMeta: metav1.ObjectMeta{Name: e2e.ns + "-second", Labels: map[string]string{runLabel: "true"}},
		Spec:       secretCredentials(e2e.ns, "cluster-creds"),
	}
	create(t, pc)
	t.Cleanup(func() {
		if err := client.IgnoreNotFound(e2e.kube.Delete(ctx, pc)); err != nil {
			t.Logf("deleting ClusterProviderConfig %s: %v; the next run removes it", pc.Name, err)
		}
	})

	mg := vaultCase.newMR("cluster-pc-vault").(*v1alpha1.Vault)
	mg.Spec.ProviderConfigReference = &xpv2.ProviderConfigReference{Kind: v1beta1.ClusterProviderConfigKind, Name: pc.Name}
	create(t, mg)
	id := ready(t, mg)
	if got := field(id, "display_name"); got != mg.Name {
		t.Errorf("the vault made through the ClusterProviderConfig is named %v, want %s", got, mg.Name)
	}
	remove(t, mg)
	gone(t, mg)
	assertRemoved(t, vaultCase, id)
}

// namespacedBaseURLRefused: a namespaced ProviderConfig whose credentials set
// base_url is refused, with Synced=False naming base_url, and nothing is sent:
// the address its base_url names, a server of the test's own, gets no request
// across two more polls, and the fake gets no write for the resource. The
// resource stays until the run's cleanup strips it: its delete would need the
// same refused connect.
func namespacedBaseURLRefused(t *testing.T) {
	var trapped atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		trapped.Add(1)
		http.Error(w, "trap", http.StatusTeapot)
	}))
	defer trap.Close()
	creds, err := json.Marshal(map[string]string{"api_key": fakeAPIKey, "base_url": trap.URL})
	if err != nil {
		t.Fatal(err)
	}
	secretObject(t, "base-url-creds", map[string]string{"credentials": string(creds)})
	pc := create(t, &v1beta1.ProviderConfig{ObjectMeta: meta("base-url"), Spec: secretCredentials(e2e.ns, "base-url-creds")})
	mg := vaultCase.newMR("base-url-vault").(*v1alpha1.Vault)
	mg.Spec.ProviderConfigReference = &xpv2.ProviderConfigReference{Kind: v1beta1.ProviderConfigKind, Name: pc.Name}
	create(t, mg)
	var unsynced string
	eventually(t, 2*time.Minute, "Synced=False naming base_url", func() (bool, string) {
		get(t, mg)
		c := mg.GetCondition(xpv2.TypeSynced)
		unsynced = c.Message
		return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, "base_url") &&
			strings.Contains(c.Message, "only from a ClusterProviderConfig"), conditions(mg)
	})
	if strings.Contains(unsynced, trap.URL) {
		t.Errorf("Synced=False quotes the base_url: %s", unsynced)
	}
	// Two more poll intervals: the refused resource is retried meanwhile.
	time.Sleep(2 * poll)
	if n := trapped.Load(); n != 0 {
		t.Errorf("%d requests went to the namespaced ProviderConfig's base_url, want 0", n)
	}
	var writes []string
	for _, r := range e2e.api.Requests() {
		if r.Name == mg.Name && r.Method != http.MethodGet {
			writes = append(writes, r.String())
		}
	}
	if len(writes) != 0 {
		t.Errorf("writes for %s: %v, want none", mg.Name, writes)
	}
}

// skillAdoptDifferentFiles: a skill whose live files differ from the spec's
// is adopted at its live version: no version is published on adoption. The
// next change to the spec's files publishes one.
func skillAdoptDifferentFiles(t *testing.T) {
	const name = "skill-adopt-files"
	const seeded = "Seeded notes, not the spec's."
	id, err := e2e.api.SeedSkill(skillFiles(name, seeded))
	if err != nil {
		t.Fatal(err)
	}
	mg := skillCase.newMR(name)
	mg.SetAnnotations(map[string]string{xpmeta.AnnotationKeyExternalName: id})
	create(t, mg)
	if got := ready(t, mg); got != id {
		t.Fatalf("external name %q after adoption, want %q", got, id)
	}
	afterFirstPoll(t, id)
	settle(t, id)
	notes := func() string { return e2e.api.SkillFiles(id)[name+"/notes.md"] }
	if got := e2e.api.SkillVersions(id); got != 1 || notes() != seeded {
		t.Errorf("after adoption: %d versions, notes %q; want the one seeded version kept", got, notes())
	}
	if got := e2e.api.ObjectWrites(id); got != 0 {
		t.Errorf("%d writes on adoption, want 0: %v", got, requestsFor(id))
	}

	change(t, mg, func() { skillCase.edit(mg) })
	eventually(t, 2*time.Minute, "a new version with the spec's edited files", func() (bool, string) {
		return notes() == promptTwo, notes()
	})
	settle(t, id)
	if got := e2e.api.SkillVersions(id); got != 2 {
		t.Errorf("%d versions after the edit, want 2", got)
	}
	remove(t, mg)
	gone(t, mg)
}

// forcedReplacementRefused: moving a credential to another vault is a change
// upstream can only make by replacing it. It is refused with Synced=False,
// and the credential is left as it is: no write, still in its vault, and no
// second one made.
func forcedReplacementRefused(t *testing.T) {
	const name = "replace-credential"
	mg := credentialCase.mr(t, name).(*v1alpha1.VaultCredential)
	create(t, mg)
	id := ready(t, mg)
	target := vaultCase.newMR("replace-target")
	create(t, target)
	ready(t, target)
	writes := e2e.api.ObjectWrites(id)

	change(t, mg, func() {
		mg.Spec.ForProvider.VaultID = nil
		mg.Spec.ForProvider.VaultIDRef = &xpv2.NamespacedReference{Name: target.GetName()}
	})
	eventually(t, 2*time.Minute, "Synced=False refusing the replacement", func() (bool, string) {
		get(t, mg)
		c := mg.GetCondition(xpv2.TypeSynced)
		return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, "require resource replacement"), conditions(mg)
	})
	// One more poll: still refused, still untouched.
	polls(t, id, 1)
	if got := e2e.api.ObjectWrites(id) - writes; got != 0 {
		t.Errorf("%d writes to the credential, want 0: %v", got, requestsFor(id))
	}
	if e2e.api.Deleted(id) || field(id, "vault_id") != parentVaultID {
		t.Errorf("the credential was deleted or moved: %v", requestsFor(id))
	}
	if got := objectsNamed(fakeapi.Credentials, name); !reflect.DeepEqual(got, []string{id}) {
		t.Errorf("credentials named %s: %v, want only %s", name, got, id)
	}
	remove(t, mg)
	gone(t, mg)
	if !e2e.api.Deleted(id) {
		t.Errorf("the refused credential %s was not deleted with its resource", id)
	}
	remove(t, target)
	gone(t, target)
}

// adoptionWriteBudget is how many API writes adopting an object may make: the
// provider persists the late-initialized spec before it plans an update.
const adoptionWriteBudget = 0

// adoptEmptyVariants: adopted objects, with a spec that leaves the field out,
// whose API value holds a shape late-init has trouble with: a variant with no
// fields, under a parent that is computed (an agent's multiagent_20261001
// switches; a self-hosted environment's config) or one that is not (a
// coordinator's self agent; web_fetch's url sources), or a value only an
// update planned before late-init would clear (an enabled advisor). Each is
// adopted within the write budget, settles and keeps its value.
func adoptEmptyVariants(t *testing.T) {
	webFetch := map[string]any{"name": "web_fetch", "type": "web_fetch", "url_sources": map[string]any{
		"client_tool_results": map[string]any{"type": "all"}, "server_tool_results": map[string]any{"type": "none"},
	}}
	for _, tc := range []struct {
		name   string
		kc     kindCase
		fields []string
		seed   map[string]any
	}{
		{
			name: "adopt-multiagent", kc: agentCase, fields: []string{"multiagent"},
			// The fake fills advisor, subagents and workflows with disabled.
			seed: map[string]any{"model": "claude-fake-model", "system": promptOne,
				"multiagent": map[string]any{"type": "multiagent_20261001"}},
		},
		{
			name: "adopt-advisor", kc: agentCase, fields: []string{"multiagent", "description"},
			seed: map[string]any{"model": "claude-fake-model", "system": promptOne, "description": console,
				"multiagent": map[string]any{"type": "multiagent_20261001",
					"advisor": map[string]any{"type": "enabled", "model": "claude-fake-advisor"}}},
		},
		{
			name: "adopt-coordinator", kc: agentCase, fields: []string{"multiagent"},
			seed: map[string]any{"model": "claude-fake-model", "system": promptOne,
				"multiagent": map[string]any{"type": "coordinator", "agents": []any{map[string]any{"type": "self"}}}},
		},
		{
			name: "adopt-web-fetch", kc: agentCase, fields: []string{"tools"},
			seed: map[string]any{"model": "claude-fake-model", "system": promptOne,
				"tools": []any{map[string]any{"type": "agent_toolset_20260401", "configs": []any{webFetch}}}},
		},
		{
			name: "adopt-self-hosted", kc: environmentCase, fields: []string{"config"},
			seed: map[string]any{"description": promptOne, "config": map[string]any{"type": "self_hosted"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.seed["name"] = tc.name
			id, err := e2e.api.Seed(tc.kc.kind, "", tc.seed)
			if err != nil {
				t.Fatal(err)
			}
			want, _ := e2e.api.Get(id)
			mg := tc.kc.newMR(tc.name)
			mg.SetAnnotations(map[string]string{xpmeta.AnnotationKeyExternalName: id})
			create(t, mg)
			ready(t, mg)
			settle(t, id)
			if got := e2e.api.ObjectWrites(id); got > adoptionWriteBudget {
				t.Errorf("adoption made %d API writes, want at most %d: %v", got, adoptionWriteBudget, requestsFor(id))
			}
			got, _ := e2e.api.Get(id)
			for _, f := range tc.fields {
				if !reflect.DeepEqual(got[f], want[f]) {
					t.Errorf("%s = %v after adoption, want the adopted %v", f, got[f], want[f])
				}
			}
			remove(t, mg)
			gone(t, mg)
		})
	}
}

// adoptMCPServers: an agent made outside the provider with a URL MCP server,
// adopted with a spec that declares mcpServers in neither forProvider nor
// initProvider. The server's URL is sensitive: it never reaches
// status.atProvider and the spec takes it only from urlSecretRef, so late-init
// does not copy the servers, and the next update would remove them: the provider
// refuses, with Synced=False naming mcpServers and urlSecretRef, and writes
// nothing. A refused agent can still be deleted. Once the spec declares the
// server with its URL from a Secret, the agent is adopted within the write
// budget, settles and keeps its URL. An agent whose servers the spec declares
// only in initProvider, in another order, is adopted with no write and each
// server keeps its URL.
func adoptMCPServers(t *testing.T) {
	t.Run("init-provider-servers", func(t *testing.T) {
		t.Parallel()
		const name = "adopt-mcp-init"
		id, err := e2e.api.Seed(fakeapi.Agents, "", map[string]any{"name": name, "model": "claude-fake-model",
			"system": promptOne, "mcp_servers": []any{
				map[string]any{"type": "url", "name": "one", "url": fakeAdoptedMCPURL},
				map[string]any{"type": "url", "name": "two", "url": fakeAdoptedMCPURLTwo},
			}})
		if err != nil {
			t.Fatal(err)
		}
		secretObject(t, name, map[string]string{"one": fakeAdoptedMCPURL, "two": fakeAdoptedMCPURLTwo})
		mg := agentCase.newMR(name).(*v1alpha1.Agent)
		mg.SetAnnotations(map[string]string{xpmeta.AnnotationKeyExternalName: id})
		mg.Spec.InitProvider.McpServers = []v1alpha1.McpServersInitParameters{
			{URL: &v1alpha1.URLInitParameters{Name: str("two"), URLSecretRef: selector(name, "two")}},
			{URL: &v1alpha1.URLInitParameters{Name: str("one"), URLSecretRef: selector(name, "one")}},
		}
		create(t, mg)
		ready(t, mg)
		settle(t, id)
		if got := e2e.api.ObjectWrites(id); got > adoptionWriteBudget {
			t.Errorf("adoption made %d API writes, want at most %d: %v", got, adoptionWriteBudget, requestsFor(id))
		}
		servers, _ := field(id, "mcp_servers").([]any)
		got := map[string]any{}
		for _, s := range servers {
			m, _ := s.(map[string]any)
			n, _ := m["name"].(string)
			got[n] = m["url"]
		}
		if !reflect.DeepEqual(got, map[string]any{"one": fakeAdoptedMCPURL, "two": fakeAdoptedMCPURLTwo}) {
			t.Error("an adopted MCP server's URL changed")
		}
		remove(t, mg)
		gone(t, mg)
	})
	t.Run("refused-then-deleted", func(t *testing.T) {
		t.Parallel()
		// A resource refused from its first Observe never gets the managed
		// finalizer, so deleting it removes only the resource: the adoption
		// took no ownership and the agent is left as it was.
		mg, id := refusedMCPAdoption(t, "adopt-mcp-deleted")
		remove(t, mg)
		gone(t, mg)
		if e2e.api.Archived(id) {
			t.Errorf("deleting the refused resource archived agent %s: %v", id, requestsFor(id))
		}
		if got := e2e.api.ObjectWrites(id); got != 0 {
			t.Errorf("%d writes to agent %s, want 0: %v", got, id, requestsFor(id))
		}
		if mcpServerURL(id) != fakeAdoptedMCPURL {
			t.Error("deleting the refused resource changed the agent's MCP server URL")
		}
	})
	t.Run("refused-then-declared", func(t *testing.T) {
		t.Parallel()
		const name = "adopt-mcp-declared"
		mg, id := refusedMCPAdoption(t, name)
		change(t, mg, func() {
			mg.Spec.ForProvider.McpServers = []v1alpha1.McpServersParameters{{URL: &v1alpha1.URLParameters{
				Name: str("tools"), URLSecretRef: selector(name, "url"),
			}}}
		})
		ready(t, mg)
		settle(t, id)
		if got := e2e.api.ObjectWrites(id); got > adoptionWriteBudget {
			t.Errorf("adoption made %d API writes, want at most %d: %v", got, adoptionWriteBudget, requestsFor(id))
		}
		if mcpServerURL(id) != fakeAdoptedMCPURL {
			t.Error("the adopted agent's MCP server URL changed")
		}
		remove(t, mg)
		gone(t, mg)
	})
}

// refusedMCPAdoption seeds an agent with a URL MCP server, adopts it with a
// spec that declares no mcpServers, and waits for the refusal: Synced=False,
// and across one more poll no write, the spec without mcpServers and the URL
// kept. A Secret named name holds the URL.
func refusedMCPAdoption(t *testing.T, name string) (*v1alpha1.Agent, string) {
	t.Helper()
	id, err := e2e.api.Seed(fakeapi.Agents, "", map[string]any{"name": name, "model": "claude-fake-model",
		"system": promptOne, "mcp_servers": []any{map[string]any{"type": "url", "name": "tools", "url": fakeAdoptedMCPURL}}})
	if err != nil {
		t.Fatal(err)
	}
	secretObject(t, name, map[string]string{"url": fakeAdoptedMCPURL})
	mg := agentCase.newMR(name).(*v1alpha1.Agent)
	mg.SetAnnotations(map[string]string{xpmeta.AnnotationKeyExternalName: id})
	create(t, mg)
	eventually(t, 2*time.Minute, "Synced=False refusing the adoption", func() (bool, string) {
		get(t, mg)
		c := mg.GetCondition(xpv2.TypeSynced)
		return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, "refusing to late-initialize") &&
			strings.Contains(c.Message, "mcpServers") && strings.Contains(c.Message, "urlSecretRef"), conditions(mg)
	})
	polls(t, id, 1)
	get(t, mg)
	if mg.Spec.ForProvider.McpServers != nil {
		t.Errorf("spec.forProvider.mcpServers = %+v after the refusal, want it left out", mg.Spec.ForProvider.McpServers)
	}
	if got := e2e.api.ObjectWrites(id); got != 0 {
		t.Errorf("%d writes after the refusal, want 0: %v", got, requestsFor(id))
	}
	if mcpServerURL(id) != fakeAdoptedMCPURL {
		t.Fatal("the refused adoption changed the agent's MCP server URL")
	}
	return mg, id
}
