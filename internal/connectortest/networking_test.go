// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

// The networking tests show what upstream sends for an environment variable
// credential's networking when the provider's pre-flight check does not stand
// in the way, which is why the check refuses these specs, and that the one
// split across spec.forProvider and spec.initProvider it accepts works.

// newVariableCredential returns an environment variable credential in vault
// whose value comes from Secret "variable", with networking net.
func newVariableCredential(vault string, net *v1alpha1.EnvironmentVariableNetworkingParameters) *v1alpha1.VaultCredential {
	c := &v1alpha1.VaultCredential{}
	c.Name, c.Namespace, c.UID = "variable", "default", types.UID("uid-variable")
	c.Spec.ForProvider.VaultID = new(vault)
	c.Spec.ForProvider.DisplayName = new("variable")
	c.Spec.ForProvider.Auth = &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
		SecretName:             new("E2E_SECRET"),
		SecretValueWoSecretRef: ref("variable", "value"),
		SecretValueWoVersion:   new(float64(1)),
		Networking:             net,
	}}
	c.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	return c
}

// variableHarness serves a fake API with one vault and connects a credential
// with networking net to it, with the pre-flight checks or without them.
func variableHarness(t *testing.T, net *v1alpha1.EnvironmentVariableNetworkingParameters, preflight bool) (*harness, *fakeapi.Server, *v1alpha1.VaultCredential) {
	t.Helper()
	api, url := newFakeAPI(t)
	vault, err := api.Seed(fakeapi.Vaults, "", map[string]any{"display_name": "v"})
	if err != nil {
		t.Fatal(err)
	}
	c := newVariableCredential(vault, net)
	r := config.GetProviderNamespaced().Resources["anthropic_beta_vault_credential"]
	secret := secretObj("variable", map[string]string{"value": "fake-value-0000"})
	if preflight {
		return newHarness(t, c, r, url, secret), api, c
	}
	return newHarnessWithoutPreflight(t, c, r, url, secret), api, c
}

func limitedTo(hosts ...string) *v1alpha1.NetworkingLimitedParameters {
	l := &v1alpha1.NetworkingLimitedParameters{}
	for _, h := range hosts {
		l.AllowedHosts = append(l.AllowedHosts, new(h))
	}
	return l
}

// storedNetworking returns the networking the fake holds for credential id.
func storedNetworking(api *fakeapi.Server, id string) map[string]any {
	obj, _ := api.Get(id)
	auth, _ := obj["auth"].(map[string]any)
	net, _ := auth["networking"].(map[string]any)
	return net
}

// TestNetworkingBothVariantsSendsUnrestricted: networking with both
// unrestricted and limited reaches the API as unrestricted alone, its allowed
// hosts dropped, so the secret could be sent to any host. The pre-flight
// check refuses it.
func TestNetworkingBothVariantsSendsUnrestricted(t *testing.T) {
	both := &v1alpha1.EnvironmentVariableNetworkingParameters{
		Unrestricted: &v1alpha1.NetworkingUnrestrictedParameters{}, Limited: limitedTo("api.example.test"),
	}
	h, api, c := variableHarness(t, both, false)
	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	if net := storedNetworking(api, meta.GetExternalName(c)); fmt.Sprint(net) != "map[type:unrestricted]" {
		t.Errorf("networking sent = %v, want unrestricted alone", net)
	}

	h, _, _ = variableHarness(t, both, true)
	if _, err := h.conn.Connect(context.Background(), h.mg); err == nil ||
		!strings.Contains(err.Error(), "sets both unrestricted and limited") {
		t.Errorf("Connect() with the pre-flight checks: error = %v, want the refusal", err)
	}
}

// TestNetworkingNeitherVariantSendsNone: networking with neither variant
// reaches the API as no networking at all, which the API refuses on create.
// The pre-flight check refuses it.
func TestNetworkingNeitherVariantSendsNone(t *testing.T) {
	h, _, _ := variableHarness(t, &v1alpha1.EnvironmentVariableNetworkingParameters{}, false)
	ec := h.connect()
	if _, err := ec.Observe(context.Background(), h.mg); err != nil {
		t.Fatalf("Observe() error = %v", err)
	}
	if _, err := ec.Create(context.Background(), h.mg); err == nil || !strings.Contains(err.Error(), "auth.networking: Field required") {
		t.Errorf("Create() error = %v, want the API's refusal of a create without networking", err)
	}

	h, _, _ = variableHarness(t, &v1alpha1.EnvironmentVariableNetworkingParameters{}, true)
	if _, err := h.conn.Connect(context.Background(), h.mg); err == nil ||
		!strings.Contains(err.Error(), "sets neither unrestricted nor limited") {
		t.Errorf("Connect() with the pre-flight checks: error = %v, want the refusal", err)
	}
}

// TestNetworkingTakenOutUpdatesEveryPoll: a credential whose spec drops its
// networking, or empties it of both variants, is updated on every poll, as
// the API keeps the networking an update sends null for, or none. The
// pre-flight check refuses those specs.
func TestNetworkingTakenOutUpdatesEveryPoll(t *testing.T) {
	for _, tc := range []struct {
		name string
		net  *v1alpha1.EnvironmentVariableNetworkingParameters
	}{
		{name: "networking taken out"},
		{name: "networking emptied", net: &v1alpha1.EnvironmentVariableNetworkingParameters{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, api, c := variableHarness(t, &v1alpha1.EnvironmentVariableNetworkingParameters{Limited: limitedTo("api.example.test")}, false)
			if got := h.poll(); got != "create" {
				t.Fatalf("first poll: %s, want create", got)
			}
			h.settle(apiWrites{api})
			c.Spec.ForProvider.Auth.EnvironmentVariable.Networking = tc.net
			for i := range 3 {
				if got := h.poll(); got != "update" {
					t.Fatalf("poll %d after the change: %s, want update", i, got)
				}
			}
			if net := storedNetworking(api, meta.GetExternalName(c)); net["type"] != "limited" {
				t.Errorf("networking after the updates = %v, want the limited one kept", net)
			}
		})
	}
}

// limitedInitTo returns spec.initProvider's environment variable with
// networking limited to hosts.
func limitedInitTo(hosts ...string) *v1alpha1.AuthInitParameters {
	l := &v1alpha1.NetworkingLimitedInitParameters{}
	for _, h := range hosts {
		l.AllowedHosts = append(l.AllowedHosts, new(h))
	}
	return &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
		Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{Limited: l},
	}}
}

// TestNetworkingNarrowedBelowInitProviderKept: a credential created with
// networking limited to two hosts in spec.initProvider, whose spec.forProvider
// later names one of them, keeps both. Once the object exists Upjet takes the
// allowed host at an index past forProvider's list from the object, so the
// two agree and no update is sent, while the spec reads as one host. The
// pre-flight check refuses networking declared in both, with no write.
func TestNetworkingNarrowedBelowInitProviderKept(t *testing.T) {
	for _, preflight := range []bool{false, true} {
		t.Run(fmt.Sprintf("preflight=%t", preflight), func(t *testing.T) {
			h, api, c := variableHarness(t, nil, preflight)
			c.Spec.InitProvider.Auth = limitedInitTo("a.example.test", "b.example.test")
			if got := h.poll(); got != "create" {
				t.Fatalf("first poll: %s, want create", got)
			}
			h.settle(apiWrites{api})
			id := meta.GetExternalName(c)
			writes := api.ObjectWrites(id)
			c.Spec.ForProvider.Auth.EnvironmentVariable.Networking = &v1alpha1.EnvironmentVariableNetworkingParameters{
				Limited: limitedTo("a.example.test"),
			}
			if preflight {
				if _, err := h.conn.Connect(context.Background(), h.mg); err == nil ||
					!strings.Contains(err.Error(), "networking are both set") {
					t.Fatalf("Connect() error = %v, want the refusal", err)
				}
				if got := api.ObjectWrites(id) - writes; got != 0 {
					t.Errorf("%d writes after the narrowing, want 0", got)
				}
				return
			}
			h.settle(apiWrites{api})
			if net := storedNetworking(api, id); fmt.Sprint(net) !=
				"map[allowed_hosts:[a.example.test b.example.test] type:limited]" {
				t.Errorf("networking after the narrowing = %v, want both hosts kept", net)
			}
		})
	}
}

// TestNetworkingOnlyInInitProvider: an environment variable in
// spec.forProvider whose networking is only in spec.initProvider is created
// with that networking, settles, and a change to another field makes exactly
// one update, which keeps it: Upjet takes it from the object once the object
// exists.
func TestNetworkingOnlyInInitProvider(t *testing.T) {
	h, api, c := variableHarness(t, nil, true)
	c.Spec.InitProvider.Auth = limitedInitTo("a.example.test")
	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	h.settle(apiWrites{api})
	id := meta.GetExternalName(c)
	c.Spec.ForProvider.DisplayName = new("variable, renamed")
	writes := api.ObjectWrites(id)
	if got := h.poll(); got != "update" {
		t.Fatalf("poll after the change: %s, want update", got)
	}
	if got := api.ObjectWrites(id) - writes; got != 1 {
		t.Errorf("%d writes for the change, want 1", got)
	}
	h.settle(apiWrites{api})
	if net := storedNetworking(api, id); fmt.Sprint(net) != "map[allowed_hosts:[a.example.test] type:limited]" {
		t.Errorf("networking after the update = %v, want it kept", net)
	}
}

// TestNetworkingInBothSpecsRefusedBeforeCreate: limited networking in
// spec.forProvider whose allowed hosts are only in spec.initProvider is
// refused at the first Connect, before anything is created, as networking in
// both is. Upjet would create it with the merged hosts, but once the object
// exists it takes the hosts only initProvider declares from the object.
func TestNetworkingInBothSpecsRefusedBeforeCreate(t *testing.T) {
	h, api, c := variableHarness(t, &v1alpha1.EnvironmentVariableNetworkingParameters{Limited: limitedTo()}, true)
	c.Spec.InitProvider.Auth = limitedInitTo("api.example.test")
	if _, err := h.conn.Connect(context.Background(), h.mg); err == nil ||
		!strings.Contains(err.Error(), "networking are both set") {
		t.Fatalf("Connect() error = %v, want the refusal", err)
	}
	if got, objs := api.Writes(fakeapi.Credentials), api.Objects(fakeapi.Credentials); got != 0 || len(objs) != 0 {
		t.Errorf("%d credential writes and %d credentials, want none", got, len(objs))
	}
}

// TestNetworkingAdoptedUnrestrictedWithInitProviderVariantRefused: an
// unrestricted object adopted with forProvider's limited networking and an
// initProvider unrestricted is refused with no write. Upjet would take the
// initProvider-only unrestricted from the object on top of forProvider's
// limited, upstream would send unrestricted alone, and the object would stay
// unrestricted, updated on every poll, while the spec names one host.
func TestNetworkingAdoptedUnrestrictedWithInitProviderVariantRefused(t *testing.T) {
	for _, preflight := range []bool{false, true} {
		t.Run(fmt.Sprintf("preflight=%t", preflight), func(t *testing.T) {
			h, api, c := variableHarness(t, &v1alpha1.EnvironmentVariableNetworkingParameters{Limited: limitedTo("api.example.test")}, preflight)
			id, err := api.Seed(fakeapi.Credentials, *c.Spec.ForProvider.VaultID, map[string]any{"display_name": "variable",
				"auth": map[string]any{"type": "environment_variable", "secret_name": "E2E_SECRET", "secret_value": "fake-value-0000",
					"networking": map[string]any{"type": "unrestricted"}}})
			if err != nil {
				t.Fatal(err)
			}
			meta.SetExternalName(c, id)
			c.Spec.InitProvider.Auth = &v1alpha1.AuthInitParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableInitParameters{
				Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{}},
			}}
			if preflight {
				if _, err := h.conn.Connect(context.Background(), h.mg); err == nil ||
					!strings.Contains(err.Error(), "networking are both set") {
					t.Fatalf("Connect() error = %v, want the refusal", err)
				}
				if got := api.ObjectWrites(id); got != 0 {
					t.Errorf("%d writes to the adopted credential, want 0", got)
				}
				return
			}
			for i := range 3 {
				if got := h.poll(); got != "update" {
					t.Fatalf("poll %d: %s, want update", i, got)
				}
			}
			if net := storedNetworking(api, id); fmt.Sprint(net) != "map[type:unrestricted]" {
				t.Errorf("networking after the updates = %v, want it still unrestricted", net)
			}
		})
	}
}
