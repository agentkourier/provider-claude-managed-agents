// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"maps"
	"strings"
	"testing"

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
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked"},
		},
		{
			name: "an empty organization_id sends unchecked",
			data: `{"api_key": "` + fakeKey + `", "organization_id": ""}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked"},
		},
		{
			name: "a given organization_id passes through",
			data: `{"api_key": "` + fakeKey + `", "organization_id": "00000000-0000-4000-8000-000000000000"}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "00000000-0000-4000-8000-000000000000"},
		},
		{
			name: "base_url passes through",
			data: `{"api_key": "` + fakeKey + `", "base_url": "http://fakeapi.test:8080"}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": "http://fakeapi.test:8080"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := terraformConfiguration([]byte(tc.data))
			if err != nil {
				t.Fatalf("terraformConfiguration() error = %v", err)
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("terraformConfiguration() = %v, want %v", redacted(got), redacted(tc.want))
			}
		})
	}
}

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
			_, err := terraformConfiguration([]byte(tc.data))
			if err == nil {
				t.Fatal("terraformConfiguration() error = nil, want an error")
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

			spec, err := resolveProviderConfig(context.Background(), kube, a)
			if tc.refused {
				if err == nil {
					t.Fatalf("resolveProviderConfig() = %+v, want a refusal of source %s", spec, tc.source)
				}
				if !strings.Contains(err.Error(), string(tc.source)) {
					t.Errorf("error = %q, want it to name the source %s", err, tc.source)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveProviderConfig() error = %v", err)
			}
			if spec.Credentials.Source != tc.source {
				t.Errorf("source = %s, want %s", spec.Credentials.Source, tc.source)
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

	ts, err := TerraformSetupBuilder(true)(context.Background(), kube, a)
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
