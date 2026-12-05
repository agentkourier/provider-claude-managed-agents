// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"golang.org/x/mod/modfile"
)

func TestIsMissingRequired(t *testing.T) {
	for _, tc := range []struct {
		name  string
		diags []*tfprotov6.Diagnostic
		want  bool
	}{
		{
			name: "missing vault_id in the summary",
			diags: []*tfprotov6.Diagnostic{{
				Severity: tfprotov6.DiagnosticSeverityError,
				Summary:  "missing required vault_id parameter",
			}},
			want: true,
		},
		{
			name: "missing agent_id in the detail, after another error",
			diags: []*tfprotov6.Diagnostic{
				{Severity: tfprotov6.DiagnosticSeverityError, Summary: "Client Error"},
				{Severity: tfprotov6.DiagnosticSeverityError, Summary: "Error reading agent", Detail: "missing required agent_id parameter"},
			},
			want: true,
		},
		{
			name: "another error",
			diags: []*tfprotov6.Diagnostic{{
				Severity: tfprotov6.DiagnosticSeverityError,
				Summary:  "Error reading vault",
				Detail:   "401 Unauthorized",
			}},
			want: false,
		},
		{
			name: "a warning that says missing required",
			diags: []*tfprotov6.Diagnostic{{
				Severity: tfprotov6.DiagnosticSeverityWarning,
				Summary:  "missing required vault_id parameter",
			}},
			want: false,
		},
		{name: "no diagnostics", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isMissingRequired(tc.diags); got != tc.want {
				t.Errorf("isMissingRequired() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestInjectDeletionProtectionDefault(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params map[string]any
		want   any
	}{
		{name: "unset becomes false", params: map[string]any{"name": "a"}, want: false},
		{name: "null becomes false", params: map[string]any{deletionProtection: nil}, want: false},
		{name: "explicit true stays true", params: map[string]any{deletionProtection: true}, want: true},
		{name: "explicit false stays false", params: map[string]any{deletionProtection: false}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := injectDeletionProtectionDefault(map[string]any{}, tc.params); err != nil {
				t.Fatalf("injectDeletionProtectionDefault() error = %v", err)
			}
			if got := tc.params[deletionProtection]; got != tc.want {
				t.Errorf("deletion_protection = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestProviderResources(t *testing.T) {
	pc := GetProviderNamespaced()
	if pc.RootGroup != RootGroup {
		t.Errorf("root group = %q, want %q", pc.RootGroup, RootGroup)
	}
	want := map[string]string{
		"anthropic_beta_agent":            "Agent",
		"anthropic_beta_environment":      "Environment",
		"anthropic_beta_vault":            "Vault",
		"anthropic_beta_vault_credential": "VaultCredential",
		"anthropic_beta_skill":            "Skill",
		"anthropic_beta_memory_store":     "MemoryStore",
	}
	if len(pc.Resources) != len(want) {
		names := make([]string, 0, len(pc.Resources))
		for n := range pc.Resources {
			names = append(names, n)
		}
		slices.Sort(names)
		t.Errorf("provider has %d resources %v, want the %d Managed Agents resources", len(names), names, len(want))
	}
	missingRequired := []*tfprotov6.Diagnostic{{
		Severity: tfprotov6.DiagnosticSeverityError,
		Summary:  "missing required vault_id parameter",
	}}

	for name, kind := range want {
		t.Run(kind, func(t *testing.T) {
			r, ok := pc.Resources[name]
			if !ok {
				t.Fatalf("resource %s is not generated", name)
			}
			if got := r.ShortGroup + "." + pc.RootGroup; got != "managedagents.anthropic.m.agentkourier.dev" {
				t.Errorf("group = %q, want managedagents.anthropic.m.agentkourier.dev", got)
			}
			if r.Version != "v1alpha1" {
				t.Errorf("version = %q, want v1alpha1", r.Version)
			}
			if r.Kind != kind {
				t.Errorf("kind = %q, want %q", r.Kind, kind)
			}
			if !r.ShouldUseTerraformPluginFrameworkClient() {
				t.Error("resource does not run in process on the Terraform Plugin Framework")
			}
			// IdentifierFromProvider: the API assigns the ID, so the name is
			// not initialised from metadata.name.
			if !r.ExternalName.DisableNameInitializer {
				t.Error("external name is initialised from metadata.name; want the ID the API assigns")
			}
			if r.ExternalName.IsNotFoundDiagnosticFn == nil {
				t.Fatal("external name has no not-found check")
			}
			if !r.ExternalName.IsNotFoundDiagnosticFn(missingRequired) {
				t.Error("not-found check does not treat a missing required ID as not found")
			}

			// Upstream gives a resource deletion_protection or not; the
			// injector goes on exactly those that have it.
			_, hasProtection := r.TerraformResource.Schema[deletionProtection]
			if hasProtection != (r.TerraformConfigurationInjector != nil) {
				t.Errorf("schema has deletion_protection: %t, but injector set: %t", hasProtection, r.TerraformConfigurationInjector != nil)
			}
			if wantProtection := name != "anthropic_beta_vault_credential"; hasProtection != wantProtection {
				t.Errorf("schema has deletion_protection: %t, want %t", hasProtection, wantProtection)
			}
		})
	}
}

// TestLateInitIgnores pins each resource's late-init ignores. A spec that set
// deletion_protection true and then drops the field must be unprotected; were
// deletion_protection late-initialized, the true in state would be copied back
// into spec and the field could never be cleared by removing it.
func TestLateInitIgnores(t *testing.T) {
	pc := GetProviderNamespaced()
	for name, want := range map[string][]string{
		"anthropic_beta_agent":            {"deletion_protection", "execution_identity"},
		"anthropic_beta_environment":      {"deletion_protection"},
		"anthropic_beta_vault":            {"deletion_protection"},
		"anthropic_beta_skill":            {"deletion_protection"},
		"anthropic_beta_memory_store":     {"deletion_protection"},
		"anthropic_beta_vault_credential": nil,
	} {
		t.Run(name, func(t *testing.T) {
			got := slices.Sorted(slices.Values(pc.Resources[name].LateInitializer.IgnoredFields))
			if !slices.Equal(got, want) {
				t.Errorf("late-init ignored fields = %v, want %v", got, want)
			}
		})
	}
}

func TestVaultCredentialReferencesVault(t *testing.T) {
	r := GetProviderNamespaced().Resources["anthropic_beta_vault_credential"]
	ref, ok := r.References["vault_id"]
	if !ok {
		t.Fatal("VaultCredential vault_id has no reference")
	}
	if ref.TerraformName != "anthropic_beta_vault" {
		t.Errorf("vault_id references %q, want anthropic_beta_vault", ref.TerraformName)
	}
}

// TestTerraformProviderVersionMatchesGoMod keeps the version the provider
// reports in line with the upstream release go.mod requires and the fork's
// tag replaces it with.
func TestTerraformProviderVersionMatchesGoMod(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := modfile.Parse("go.mod", b, nil)
	if err != nil {
		t.Fatal(err)
	}
	const upstream = "github.com/anthropics/terraform-provider-anthropic"
	want := "v" + TerraformProviderVersion
	required := false
	for _, r := range f.Require {
		if r.Mod.Path == upstream {
			required = true
			if r.Mod.Version != want {
				t.Errorf("go.mod requires %s %s, want %s", upstream, r.Mod.Version, want)
			}
		}
	}
	if !required {
		t.Errorf("go.mod does not require %s", upstream)
	}
	replaced := false
	for _, r := range f.Replace {
		if r.Old.Path == upstream {
			replaced = true
			if !strings.HasPrefix(r.New.Version, want+"-xp.") {
				t.Errorf("go.mod replaces %s with %s %s, want a %s-xp.N tag", upstream, r.New.Path, r.New.Version, want)
			}
		}
	}
	if !replaced {
		t.Errorf("go.mod does not replace %s with the fork", upstream)
	}
}
