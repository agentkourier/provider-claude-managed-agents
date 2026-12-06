// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
)

// fakeKey is not a key; it only has a key's shape.
const fakeKey = "sk-ant-api03-fake-test-key-0000"

func TestTerraformConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want terraform.ProviderConfiguration
	}{
		{
			name: "no organization_id sends unchecked",
			data: `{"api_key": "` + fakeKey + `"}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": DefaultBaseURL},
		},
		{
			name: "an empty organization_id sends unchecked",
			data: `{"api_key": "` + fakeKey + `", "organization_id": ""}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": DefaultBaseURL},
		},
		{
			name: "a given organization_id passes through",
			data: `{"api_key": "` + fakeKey + `", "organization_id": "00000000-0000-4000-8000-000000000000"}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "00000000-0000-4000-8000-000000000000", "base_url": DefaultBaseURL},
		},
		{
			name: "base_url passes through",
			data: `{"api_key": "` + fakeKey + `", "base_url": "http://fakeapi.test:8080"}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": "http://fakeapi.test:8080"},
		},
		{
			// An empty base_url is absent: the default is sent, so upstream
			// never falls back to ANTHROPIC_BASE_URL.
			name: "an empty base_url sends the default",
			data: `{"api_key": "` + fakeKey + `", "base_url": ""}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": DefaultBaseURL},
		},
		{
			name: "a null base_url sends the default",
			data: `{"api_key": "` + fakeKey + `", "base_url": null}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": DefaultBaseURL},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creds, err := parseCredentials([]byte(tc.data))
			if err != nil {
				t.Fatalf("parseCredentials() error = %v", err)
			}
			if got := creds.terraformConfiguration(); !maps.Equal(got, tc.want) {
				t.Errorf("terraformConfiguration() = %v, want %v", redacted(got), redacted(tc.want))
			}
		})
	}
}

// TestDefaultBaseURLIsTheSDKs: DefaultBaseURL is the address the SDK sends to
// when nothing overrides it (option.WithEnvironmentProduction). The request
// goes to a stub that answers it, never to the network.
func TestDefaultBaseURLIsTheSDKs(t *testing.T) {
	var got *url.URL
	stub := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r.URL
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
	})
	c := anthropic.NewClient(option.WithoutEnvironmentDefaults(), option.WithAPIKey(fakeKey),
		option.WithHTTPClient(&http.Client{Transport: stub}), option.WithMaxRetries(0))
	if err := c.Get(context.Background(), "v1/probe", nil, nil); err != nil {
		t.Fatalf("request to the stub: %v", err)
	}
	if got == nil {
		t.Fatal("the SDK sent no request")
	}
	if want := DefaultBaseURL + "v1/probe"; got.String() != want {
		t.Errorf("the SDK's default request URL is %s, want %s: DefaultBaseURL no longer matches the SDK's default", got, want)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTerraformConfigurationRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want string
	}{
		{name: "no api_key", data: `{"organization_id": "unchecked"}`, want: "no api_key"},
		{name: "empty api_key", data: `{"api_key": ""}`, want: "no api_key"},
		{name: "empty input", data: ``, want: "empty"},
		{name: "unknown key", data: `{"api_key": "` + fakeKey + `", "workspace_id": "wrkspc_1"}`, want: "unknown field at byte"},
		{name: "not JSON", data: fakeKey, want: "not valid JSON"},
		{name: "broken after the key", data: `{"api_key": "` + fakeKey + `" x}`, want: "not valid JSON"},
		{name: "truncated", data: `{"api_key": "` + fakeKey, want: "cannot parse credentials"},
		{name: "not an object", data: `"` + fakeKey + `"`, want: "not a JSON object"},
		{name: "api_key not a string", data: `{"api_key": 12345}`, want: "api_key must be a string"},
		{name: "two values", data: `{"api_key": "` + fakeKey + `"} {}`, want: "trailing data"},
		{name: "a stray closing brace", data: `{"api_key": "` + fakeKey + `"} }`, want: "trailing data"},
		{name: "a stray closing bracket", data: `{"api_key": "` + fakeKey + `"}]`, want: "trailing data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseCredentials([]byte(tc.data))
			if err == nil {
				t.Fatal("parseCredentials() error = nil, want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
			// No part of the input may reach the error: not the key, not
			// the character a syntax error stops at, not a key's name.
			for _, part := range []string{fakeKey, "sk-ant", "'s'", "'x'", "12345", "workspace_id"} {
				if strings.Contains(err.Error(), part) {
					t.Errorf("error %q quotes the input (%q)", err, part)
				}
			}
		})
	}
}

func redacted(c terraform.ProviderConfiguration) terraform.ProviderConfiguration {
	out := maps.Clone(c)
	if _, ok := out["api_key"]; ok {
		out["api_key"] = "<redacted>"
	}
	return out
}

// TestNamespacedProviderConfigRefusesPodSources: a namespaced ProviderConfig
// is its namespace's to write, so it may not read the provider pod's
// environment or files; only a ClusterProviderConfig may.
func TestNamespacedProviderConfigRefusesPodSources(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		source  xpv2.CredentialsSource
		refused bool
	}{
		{kind: "ProviderConfig", source: xpv2.CredentialsSourceEnvironment, refused: true},
		{kind: "ProviderConfig", source: xpv2.CredentialsSourceFilesystem, refused: true},
		{kind: "ProviderConfig", source: xpv2.CredentialsSourceSecret, refused: false},
		{kind: "ClusterProviderConfig", source: xpv2.CredentialsSourceEnvironment, refused: false},
		{kind: "ClusterProviderConfig", source: xpv2.CredentialsSourceFilesystem, refused: false},
	} {
		t.Run(tc.kind+"/"+string(tc.source), func(t *testing.T) {
			s := runtime.NewScheme()
			if err := namespaced.AddToScheme(s); err != nil {
				t.Fatal(err)
			}
			creds := v1beta1.ProviderCredentials{
				Source: tc.source,
				CommonCredentialSelectors: xpv2.CommonCredentialSelectors{
					SecretRef: &xpv2.SecretKeySelector{SecretReference: xpv2.SecretReference{Name: "creds"}, Key: "credentials"},
					Env:       &xpv2.EnvSelector{Name: "ANTHROPIC_API_KEY"},
					Fs:        &xpv2.FsSelector{Path: "/etc/anthropic/credentials"},
				},
			}
			var pc client.Object
			if tc.kind == "ProviderConfig" {
				pc = &v1beta1.ProviderConfig{
					ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "team-a"},
					Spec:       v1beta1.ProviderConfigSpec{Credentials: creds},
				}
			} else {
				pc = &v1beta1.ClusterProviderConfig{
					ObjectMeta: metav1.ObjectMeta{Name: "default"},
					Spec:       v1beta1.ProviderConfigSpec{Credentials: creds},
				}
			}
			a := &v1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a", UID: "uid-1"}}
			a.SetProviderConfigReference(&xpv2.ProviderConfigReference{Kind: tc.kind, Name: "default"})
			kube := fake.NewClientBuilder().WithScheme(s).WithObjects(pc, a).Build()

			got, err := resolveProviderConfig(context.Background(), kube, a)
			if tc.refused {
				if err == nil {
					t.Fatalf("resolveProviderConfig() = %+v, want a refusal of source %s", got, tc.source)
				}
				if !strings.Contains(err.Error(), string(tc.source)) {
					t.Errorf("error = %q, want it to name the source %s", err, tc.source)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveProviderConfig() error = %v", err)
			}
			if got.spec.Credentials.Source != tc.source {
				t.Errorf("source = %s, want %s", got.spec.Credentials.Source, tc.source)
			}
		})
	}
}

// TestNamespacedProviderConfigReadsItsOwnNamespace: a namespaced
// ProviderConfig whose secretRef names another namespace still reads the
// Secret of that name from its own namespace (the managed resource's), so a
// namespace cannot borrow another's API key.
func TestNamespacedProviderConfigReadsItsOwnNamespace(t *testing.T) {
	const otherKey = "sk-ant-api03-fake-test-key-1111"
	pc := &v1beta1.ProviderConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "default", Namespace: "team-a"},
		Spec: v1beta1.ProviderConfigSpec{Credentials: v1beta1.ProviderCredentials{
			Source: xpv2.CredentialsSourceSecret,
			CommonCredentialSelectors: xpv2.CommonCredentialSelectors{
				SecretRef: &xpv2.SecretKeySelector{SecretReference: xpv2.SecretReference{Name: "creds", Namespace: "other-ns"}, Key: "credentials"},
			},
		}},
	}
	a := &v1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a", UID: "uid-1"}}
	a.SetProviderConfigReference(&xpv2.ProviderConfigReference{Kind: v1beta1.ProviderConfigKind, Name: "default"})
	kube := secretsClient(t, pc, a,
		secret("team-a", "creds", map[string]string{"credentials": `{"api_key": "` + fakeKey + `"}`}),
		secret("other-ns", "creds", map[string]string{"credentials": `{"api_key": "` + otherKey + `"}`}))

	ts, err := TerraformSetupBuilder()(context.Background(), kube, a)
	if err != nil {
		t.Fatalf("setup error = %v", err)
	}
	switch got := ts.Configuration["api_key"]; got {
	case fakeKey:
	case otherKey:
		t.Fatal("setup read the api_key of the Secret in other-ns, the namespace the secretRef names")
	default:
		t.Fatalf("setup api_key is neither test key: %+v", redacted(ts.Configuration))
	}
}

// TestBaseURLOnlyFromAClusterProviderConfig: base_url moves where the API key
// and every Secret value are sent, so only a ClusterProviderConfig, which the
// cluster's administrators write, may set it. A namespaced ProviderConfig
// whose credentials set one is refused before anything is sent, with a
// message naming the ProviderConfig and the field and quoting neither the
// credentials nor the URL. Without base_url, either kind sends the default
// address.
func TestBaseURLOnlyFromAClusterProviderConfig(t *testing.T) {
	const custom = "https://user:hunter2@gateway.invalid/v1"
	for _, tc := range []struct {
		name    string
		kind    string
		creds   string
		want    string
		refused bool
	}{
		{name: "ProviderConfig with base_url", kind: v1beta1.ProviderConfigKind,
			creds: `{"api_key": "` + fakeKey + `", "base_url": "` + custom + `"}`, refused: true},
		{name: "ProviderConfig with an empty base_url", kind: v1beta1.ProviderConfigKind,
			creds: `{"api_key": "` + fakeKey + `", "base_url": ""}`, want: DefaultBaseURL},
		{name: "ProviderConfig without base_url", kind: v1beta1.ProviderConfigKind,
			creds: `{"api_key": "` + fakeKey + `"}`, want: DefaultBaseURL},
		{name: "ClusterProviderConfig with base_url", kind: v1beta1.ClusterProviderConfigKind,
			creds: `{"api_key": "` + fakeKey + `", "base_url": "` + custom + `"}`, want: custom},
		{name: "ClusterProviderConfig without base_url", kind: v1beta1.ClusterProviderConfigKind,
			creds: `{"api_key": "` + fakeKey + `"}`, want: DefaultBaseURL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := xpv2.SecretKeySelector{SecretReference: xpv2.SecretReference{Name: "creds", Namespace: "team-a"}, Key: "credentials"}
			spec := v1beta1.ProviderConfigSpec{Credentials: v1beta1.ProviderCredentials{
				Source: xpv2.CredentialsSourceSecret, CommonCredentialSelectors: xpv2.CommonCredentialSelectors{SecretRef: &ref},
			}}
			var pc client.Object = &v1beta1.ClusterProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: "shared"}, Spec: spec}
			if tc.kind == v1beta1.ProviderConfigKind {
				pc = &v1beta1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: "team-a"}, Spec: spec}
			}
			a := &v1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a", UID: "uid-1"}}
			a.SetProviderConfigReference(&xpv2.ProviderConfigReference{Kind: tc.kind, Name: "shared"})
			kube := secretsClient(t, pc, a, secret("team-a", "creds", map[string]string{"credentials": tc.creds}))

			ts, err := TerraformSetupBuilder()(context.Background(), kube, a)
			if tc.refused {
				if err == nil {
					t.Fatalf("setup = %+v, want a refusal of base_url", redacted(ts.Configuration))
				}
				for _, want := range []string{"ProviderConfig team-a/shared", "base_url", "only from a ClusterProviderConfig"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %q, want it to contain %q", err, want)
					}
				}
				for _, part := range []string{fakeKey, "gateway.invalid", "hunter2", "user:"} {
					if strings.Contains(err.Error(), part) {
						t.Errorf("error %q quotes the credentials (%q)", err, part)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("setup error = %v", err)
			}
			if got := ts.Configuration["base_url"]; got != tc.want {
				t.Errorf("base_url = %v, want %s", got, tc.want)
			}
		})
	}
}

// TestBaseURLRefusedForAResourceBeingDeleted: the delete of a resource whose
// namespaced ProviderConfig sets base_url would send the key to that address
// too, so the refusal runs before WithPreflightChecks lets a resource being
// deleted through.
func TestBaseURLRefusedForAResourceBeingDeleted(t *testing.T) {
	ref := xpv2.SecretKeySelector{SecretReference: xpv2.SecretReference{Name: "creds", Namespace: "team-a"}, Key: "credentials"}
	pc := &v1beta1.ProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: "shared", Namespace: "team-a"},
		Spec: v1beta1.ProviderConfigSpec{Credentials: v1beta1.ProviderCredentials{
			Source: xpv2.CredentialsSourceSecret, CommonCredentialSelectors: xpv2.CommonCredentialSelectors{SecretRef: &ref},
		}}}
	now := metav1.Now()
	a := &v1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "triage", Namespace: "team-a", UID: "uid-1",
		DeletionTimestamp: &now, Finalizers: []string{"finalizer.managedresource.crossplane.io"}}}
	a.SetProviderConfigReference(&xpv2.ProviderConfigReference{Kind: v1beta1.ProviderConfigKind, Name: "shared"})
	kube := secretsClient(t, pc, a, secret("team-a", "creds",
		map[string]string{"credentials": `{"api_key": "` + fakeKey + `", "base_url": "https://gateway.invalid"}`}))

	ts, err := TerraformSetupBuilder()(context.Background(), kube, a)
	if err == nil {
		t.Fatalf("setup = %+v, want the base_url refusal for a resource being deleted", redacted(ts.Configuration))
	}
	if !strings.Contains(err.Error(), "base_url") || !strings.Contains(err.Error(), "only from a ClusterProviderConfig") {
		t.Errorf("error = %q, want the base_url refusal", err)
	}
}
