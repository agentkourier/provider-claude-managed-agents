// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
)

// Test Secret values. Not secrets; no error or status may quote them.
const (
	fakeToken  = "fake-bearer-token-0000"
	fakeMCPURL = "https://mcp.example.invalid/fake"
	fakeVault  = "vlt_fake1"
)

// fakeCredentials is a stand-in for the API's vault credential endpoints:
// create, get and delete, under the one vault fakeVault. Like the API, it
// never returns the token.
type fakeCredentials struct {
	t *testing.T

	mu      sync.Mutex
	seq     int
	creds   map[string]map[string]any
	tokens  map[string]string
	deleted []string
	writes  int
}

func newFakeCredentials(t *testing.T) *fakeCredentials {
	return &fakeCredentials{t: t, creds: map[string]map[string]any{}, tokens: map[string]string{}}
}

func (f *fakeCredentials) token(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens[id]
}

// writeCount is the number of requests other than GETs so far.
func (f *fakeCredentials) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *fakeCredentials) deletedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.deleted)
}

func (f *fakeCredentials) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var in map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&in)
	}
	if r.Method != http.MethodGet {
		f.writes++
	}
	w.Header().Set("Content-Type", "application/json")
	reply := func(obj any) { _ = json.NewEncoder(w).Encode(obj) }
	base := "/v1/vaults/" + fakeVault + "/credentials"
	id := strings.TrimPrefix(r.URL.Path, base+"/")

	switch {
	case r.Method == http.MethodPost && r.URL.Path == base:
		f.seq++
		id := fmt.Sprintf("vcrd_fake%d", f.seq)
		auth, _ := in["auth"].(map[string]any)
		if tok, ok := auth["token"].(string); ok {
			f.tokens[id] = tok
			delete(auth, "token")
		}
		obj := map[string]any{
			"id": id, "type": "vault_credential", "vault_id": fakeVault, "display_name": in["display_name"],
			"metadata": map[string]any{}, "auth": auth,
			"created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z", "archived_at": nil,
		}
		f.creds[id] = obj
		reply(obj)
		return
	case r.Method == http.MethodGet && f.creds[id] != nil:
		reply(f.creds[id])
		return
	case r.Method == http.MethodDelete && f.creds[id] != nil:
		delete(f.creds, id)
		f.deleted = append(f.deleted, id)
		reply(map[string]any{"id": id, "type": "vault_credential_deleted"})
		return
	}
	w.WriteHeader(http.StatusNotFound)
	reply(map[string]any{"type": "error", "error": map[string]any{"type": "not_found_error", "message": "not found"}})
}

// noRequests is an API that fails the test on any request.
func noRequests(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected API request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func ref(name, key string) *xpv2.LocalSecretKeySelector {
	return &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: name}, Key: key}
}

func secretObj(name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

// newCredential is a static bearer credential whose token and MCP server URL
// come from Secret "bearer".
func newCredential(name string) *v1alpha1.VaultCredential {
	c := &v1alpha1.VaultCredential{}
	c.Name, c.Namespace, c.UID = name, "default", types.UID("uid-"+name)
	c.Spec.ForProvider.VaultID = new(fakeVault)
	c.Spec.ForProvider.Auth = &v1alpha1.AuthParameters{StaticBearer: &v1alpha1.StaticBearerParameters{
		TokenWoSecretRef:      ref("bearer", "token"),
		McpServerURLSecretRef: ref("bearer", "url"),
		TokenWoVersion:        new(float64(1)),
	}}
	c.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	return c
}

// newMCPAgent is an agent with one MCP server whose URL comes from Secret
// "mcp".
func newMCPAgent(name string) *v1alpha1.Agent {
	a := newAgent(name)
	a.Spec.ForProvider.McpServers = []v1alpha1.McpServersParameters{{
		URL: &v1alpha1.URLParameters{Name: new("docs"), URLSecretRef: ref("mcp", "url")},
	}}
	return a
}

// TestMissingSecretRefusesCreate: a resource whose ...SecretRef names a
// Secret that does not exist, or a key the Secret lacks, fails to connect,
// which the managed reconciler reports as Synced=False, and sends nothing to
// the API.
func TestMissingSecretRefusesCreate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tfName  string
		mg      func() xpresource.Managed
		secrets []client.Object
		want    string
	}{
		{
			name: "VaultCredential, no Secret", tfName: "anthropic_beta_vault_credential",
			mg:   func() xpresource.Managed { return newCredential("bearer") },
			want: `spec.forProvider.auth.staticBearer.tokenWoSecretRef names Secret "bearer", which does not exist`,
		},
		{
			name: "VaultCredential, no token key", tfName: "anthropic_beta_vault_credential",
			mg:      func() xpresource.Managed { return newCredential("bearer") },
			secrets: []client.Object{secretObj("bearer", map[string]string{"url": fakeMCPURL})},
			want:    `spec.forProvider.auth.staticBearer.tokenWoSecretRef names key "token" of Secret "bearer", which has no such key`,
		},
		{
			name: "VaultCredential, no URL key", tfName: "anthropic_beta_vault_credential",
			mg:      func() xpresource.Managed { return newCredential("bearer") },
			secrets: []client.Object{secretObj("bearer", map[string]string{"token": fakeToken})},
			want:    `spec.forProvider.auth.staticBearer.mcpServerUrlSecretRef names key "url" of Secret "bearer", which has no such key`,
		},
		{
			name: "Agent, no Secret", tfName: "anthropic_beta_agent",
			mg:   func() xpresource.Managed { return newMCPAgent("docs") },
			want: `spec.forProvider.mcpServers[0].url.urlSecretRef names Secret "mcp", which does not exist`,
		},
		{
			name: "Agent, no key", tfName: "anthropic_beta_agent",
			mg:      func() xpresource.Managed { return newMCPAgent("docs") },
			secrets: []client.Object{secretObj("mcp", map[string]string{"endpoint": fakeMCPURL})},
			want:    `spec.forProvider.mcpServers[0].url.urlSecretRef names key "url" of Secret "mcp", which has no such key`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mg := tc.mg()
			r := config.GetProviderNamespaced().Resources[tc.tfName]
			h := newHarness(t, mg, r, noRequests(t), tc.secrets...)

			ec, err := h.conn.Connect(context.Background(), mg)
			if err == nil {
				// Show what the refusal would have prevented.
				obs, oerr := ec.Observe(context.Background(), mg)
				if oerr == nil && !obs.ResourceExists {
					_, oerr = ec.Create(context.Background(), mg)
				}
				t.Fatalf("Connect() succeeded, want a refusal (then: %v)", oerr)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Connect() error = %q, want it to say %q", err, tc.want)
			}
			for _, v := range []string{fakeToken, fakeMCPURL} {
				if strings.Contains(err.Error(), v) {
					t.Errorf("Connect() error quotes a Secret value: %q", err)
				}
			}
		})
	}
}

// TestDeleteRunsWithSecretGone creates each resource with its Secret, deletes
// the Secret, then deletes the resource: the delete reaches the API, as a
// deleted Secret must never block removing its resource.
func TestDeleteRunsWithSecretGone(t *testing.T) {
	t.Run("VaultCredential", func(t *testing.T) {
		api := newFakeCredentials(t)
		srv := httptest.NewServer(api)
		t.Cleanup(srv.Close)
		c := newCredential("bearer")
		s := secretObj("bearer", map[string]string{"token": fakeToken, "url": fakeMCPURL})
		h := newHarness(t, c, config.GetProviderNamespaced().Resources["anthropic_beta_vault_credential"], srv.URL, s)

		if got := h.poll(); got != "create" {
			t.Fatalf("first poll: %s, want create", got)
		}
		id := meta.GetExternalName(c)
		if got := api.token(id); got != fakeToken {
			t.Fatalf("the API got token %q for %s, want the Secret's", got, id)
		}

		removeSecretAndMarkDeleted(t, h, s)
		if err := h.delete(); err != nil {
			t.Fatalf("Delete() with the Secret gone error = %v", err)
		}
		if got := api.deletedIDs(); !slices.Equal(got, []string{id}) {
			t.Errorf("deleted %v, want [%s]", got, id)
		}
	})

	t.Run("Agent", func(t *testing.T) {
		a := newMCPAgent("docs")
		api := newFakeAgents(t)
		srv := httptest.NewServer(api)
		t.Cleanup(srv.Close)
		s := secretObj("mcp", map[string]string{"url": fakeMCPURL})
		h := newHarness(t, a, config.GetProviderNamespaced().Resources["anthropic_beta_agent"], srv.URL, s)

		if got := h.poll(); got != "create" {
			t.Fatalf("first poll: %s, want create", got)
		}
		id := meta.GetExternalName(a)

		removeSecretAndMarkDeleted(t, h, s)
		if err := h.delete(); err != nil {
			t.Fatalf("Delete() with the Secret gone error = %v", err)
		}
		if got := api.archivedIDs(); !slices.Equal(got, []string{id}) {
			t.Errorf("archived %v, want [%s]", got, id)
		}
	})
}

// removeSecretAndMarkDeleted deletes s from the cluster and sets the managed
// resource's deletion timestamp, as deleting it does.
func removeSecretAndMarkDeleted(t *testing.T, h *harness, s *corev1.Secret) {
	t.Helper()
	if err := h.kube.Delete(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	h.mg.SetDeletionTimestamp(&now)
}

// TestInitProviderSecretGoneAfterCreate creates a credential whose token is
// set only in spec.initProvider, then deletes that Secret: once the object
// exists Upjet takes initProvider-only attributes from state, so the resource
// still connects and settles with no write.
func TestInitProviderSecretGoneAfterCreate(t *testing.T) {
	api := newFakeCredentials(t)
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	c := newCredential("bearer")
	c.Spec.ForProvider.Auth.StaticBearer.TokenWoSecretRef = nil
	c.Spec.InitProvider.Auth = &v1alpha1.AuthInitParameters{StaticBearer: &v1alpha1.StaticBearerInitParameters{
		TokenWoSecretRef: ref("first-token", "token"),
	}}
	first := secretObj("first-token", map[string]string{"token": fakeToken})
	h := newHarness(t, c, config.GetProviderNamespaced().Resources["anthropic_beta_vault_credential"], srv.URL,
		first, secretObj("bearer", map[string]string{"url": fakeMCPURL}))

	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	if got := api.token(meta.GetExternalName(c)); got != fakeToken {
		t.Fatalf("the API got token %q, want the initProvider Secret's", got)
	}
	if err := h.kube.Delete(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	h.settle(api)
}
