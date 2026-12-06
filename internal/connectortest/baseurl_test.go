// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
	"github.com/agentkourier/provider-claude-managed-agents/internal/clients"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

// trapKey is not a key. The environment offers it, and no request may carry
// it.
const trapKey = "sk-ant-api03-trap-0000-0000-0000-0000"

// canary is a header ANTHROPIC_CUSTOM_HEADERS adds that nothing overrides: its
// arrival proves the variable was applied.
const canary = "X-Env-Canary"

// seenRequest is what the fake API received of one request.
type seenRequest struct {
	host                            string
	authorizations, apiKeys, canary []string
}

// TestTheEnvironmentNeverMovesRequests: the provider's process environment
// names an address in ANTHROPIC_BASE_URL, a credential in ANTHROPIC_API_KEY
// and ANTHROPIC_AUTH_TOKEN, and three headers in ANTHROPIC_CUSTOM_HEADERS
// (an Authorization, an X-Api-Key and a Host, and a canary nothing overrides),
// as a maintainer's shell might.
// Through the provider's real setup (a ClusterProviderConfig and its Secret)
// and the in-process upstream provider, an agent's create and the poll after
// it go to the credentials' base_url, or to DefaultBaseURL when they name
// none, with the credentials' key alone: the address in the environment gets
// no request, and its key and the three headers reach none; the canary
// arrives, so the variable was applied.
func TestTheEnvironmentNeverMovesRequests(t *testing.T) {
	var trapped atomic.Int32
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		trapped.Add(1)
		http.Error(w, "trap", http.StatusTeapot)
	}))
	t.Cleanup(trap.Close)
	t.Setenv("ANTHROPIC_BASE_URL", trap.URL)
	t.Setenv("ANTHROPIC_API_KEY", trapKey)
	t.Setenv("ANTHROPIC_AUTH_TOKEN", trapKey)
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "Authorization: Bearer "+trapKey+"\nX-Api-Key: "+trapKey+"\nHost: trap.invalid\n"+canary+": 1")
	def := guard.def
	refusedBefore := len(guard.refusals())

	for _, tc := range []struct {
		name string
		// named is whether the credentials name the fake's address as
		// base_url; otherwise they name none, and the default address is
		// routed to the fake.
		named bool
	}{
		{name: "credentials name the fake API", named: true},
		{name: "credentials name no base_url", named: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := fakeapi.New(fakeapi.WithUnexpectedHook(func(method, path string) {
				t.Errorf("fake API: unexpected request %s %s", method, path)
			}))
			var mu sync.Mutex
			var seen []seenRequest
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, seenRequest{host: r.Host, authorizations: r.Header.Values("Authorization"),
					apiKeys: r.Header.Values("X-Api-Key"), canary: r.Header.Values(canary)})
				mu.Unlock()
				api.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			fakeURL, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}

			creds := map[string]string{"api_key": fakeKey}
			wantHost := def.Host
			if tc.named {
				creds["base_url"] = srv.URL
				wantHost = fakeURL.Host
				guard.routeDefaultTo(nil)
			} else {
				guard.routeDefaultTo(fakeURL)
			}
			t.Cleanup(func() { guard.routeDefaultTo(nil) })
			data, err := json.Marshal(creds)
			if err != nil {
				t.Fatal(err)
			}
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: "crossplane-system"},
				Data: map[string][]byte{"credentials": data}}
			pc := &v1beta1.ClusterProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"},
				Spec: v1beta1.ProviderConfigSpec{Credentials: v1beta1.ProviderCredentials{
					Source: xpv2.CredentialsSourceSecret,
					CommonCredentialSelectors: xpv2.CommonCredentialSelectors{SecretRef: &xpv2.SecretKeySelector{
						SecretReference: xpv2.SecretReference{Name: "creds", Namespace: "crossplane-system"}, Key: "credentials",
					}},
				}}}
			a := newAgent("env-trap")
			a.SetProviderConfigReference(&xpv2.ProviderConfigReference{Kind: v1beta1.ClusterProviderConfigKind, Name: pc.Name})
			r := config.GetProviderNamespaced().Resources["anthropic_beta_agent"]
			h := buildHarness(t, a, r, clients.TerraformSetupBuilder(), secret, pc)

			if got := h.poll(); got != "create" {
				t.Fatalf("first poll: %s, want create", got)
			}
			if got := h.poll(); got != "none" {
				t.Fatalf("second poll: %s, want none", got)
			}
			if got := api.Writes(fakeapi.Agents); got != 1 {
				t.Errorf("%d agent writes reached the fake API, want 1", got)
			}
			if n := trapped.Load(); n != 0 {
				t.Errorf("%d requests went to ANTHROPIC_BASE_URL, want 0", n)
			}
			if refused := guard.refusals()[refusedBefore:]; len(refused) != 0 {
				t.Errorf("the transport guard refused %v", refused)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(seen) == 0 {
				t.Fatal("the fake API received no request")
			}
			for i, s := range seen {
				if s.host != wantHost {
					t.Errorf("request %d: Host %q, want %q", i, s.host, wantHost)
				}
				if len(s.authorizations) != 1 || s.authorizations[0] != "Bearer "+fakeKey {
					t.Errorf("request %d: %d Authorization values, want exactly the credentials' key", i, len(s.authorizations))
				}
				if len(s.canary) != 1 || s.canary[0] != "1" {
					t.Errorf("request %d: canary %v, want [1]: ANTHROPIC_CUSTOM_HEADERS was not applied", i, s.canary)
				}
				if len(s.apiKeys) != 0 {
					t.Errorf("request %d: an X-Api-Key header was sent", i)
				}
			}
		})
	}
}
