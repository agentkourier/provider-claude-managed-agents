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

// readFailed is the error upstream's Read reports when the SDK refuses a call,
// as the connector tests record it, with the SDK's message as its detail.
func readFailed(detail string) []*tfprotov6.Diagnostic {
	return []*tfprotov6.Diagnostic{{
		Severity: tfprotov6.DiagnosticSeverityError,
		Summary:  "Request to the Anthropic API failed",
		Detail:   "  " + detail,
	}}
}

func TestMissingID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		idParam string
		diags   []*tfprotov6.Diagnostic
		want    bool
	}{
		{name: "the agent's own empty ID", idParam: "agent_id", diags: readFailed("missing required agent_id parameter"), want: true},
		{name: "the credential's own empty ID", idParam: "credential_id", diags: readFailed("missing required credential_id parameter"), want: true},
		{
			name:    "the own ID, after another error",
			idParam: "agent_id",
			diags: append([]*tfprotov6.Diagnostic{{Severity: tfprotov6.DiagnosticSeverityError, Summary: "Client Error"}},
				readFailed("missing required agent_id parameter")...),
			want: true,
		},
		{name: "a credential's missing vault_id is not its own ID", idParam: "credential_id", diags: readFailed("missing required vault_id parameter"), want: false},
		{name: "another resource's ID", idParam: "skill_id", diags: readFailed("missing required agent_id parameter"), want: false},
		{name: "an ID whose name ends in the own one", idParam: "store_id", diags: readFailed("missing required memory_store_id parameter"), want: false},
		{name: "another error", idParam: "vault_id", diags: readFailed("401 Unauthorized"), want: false},
		{
			name:    "a warning that says the ID is missing",
			idParam: "vault_id",
			diags: []*tfprotov6.Diagnostic{{
				Severity: tfprotov6.DiagnosticSeverityWarning,
				Summary:  "missing required vault_id parameter",
			}},
			want: false,
		},
		{name: "no diagnostics", idParam: "agent_id", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := missingID(tc.idParam)(tc.diags); got != tc.want {
				t.Errorf("missingID(%q)() = %t, want %t", tc.idParam, got, tc.want)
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
			own := idParameters[name]
			if !r.ExternalName.IsNotFoundDiagnosticFn(readFailed("missing required " + own + " parameter")) {
				t.Errorf("not-found check does not treat a missing %s as not found", own)
			}
			for _, other := range idParameters {
				if other != own && r.ExternalName.IsNotFoundDiagnosticFn(readFailed("missing required "+other+" parameter")) {
					t.Errorf("not-found check treats a missing %s as not found; only %s may", other, own)
				}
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

// TestEveryKindIsSynchronous keeps every kind on Upjet's synchronous
// connector. The async one records external-create-succeeded before the API
// call returns, so a provider that dies mid-create, after the API made the
// object, makes a second one.
func TestEveryKindIsSynchronous(t *testing.T) {
	pc := GetProviderNamespaced()
	for name := range Kinds {
		r, ok := pc.Resources[name]
		if !ok {
			t.Errorf("resource %s is not generated", name)
			continue
		}
		if r.UseAsync {
			t.Errorf("%s uses the async connector, want the synchronous one", name)
		}
	}
}

// TestLateInitIgnores pins each resource's late-init ignores. A spec that set
// deletion_protection true and then drops the field must be unprotected; were
// deletion_protection late-initialized, the true in state would be copied back
// into spec and the field could never be cleared by removing it. The
// optional+computed parents of an empty variant (Agent's execution_identity
// and multiagent_20261001's advisor, subagents and workflows; Environment's
// config) late-initialize as an empty object that plans as a change on every
// poll.
func TestLateInitIgnores(t *testing.T) {
	pc := GetProviderNamespaced()
	for name, want := range map[string][]string{
		"anthropic_beta_agent": {
			"deletion_protection", "execution_identity", "mcp_servers", "multiagent.multiagent_20261001.advisor",
			"multiagent.multiagent_20261001.subagents", "multiagent.multiagent_20261001.workflows",
		},
		"anthropic_beta_environment":      {"config", "deletion_protection"},
		"anthropic_beta_vault":            {"deletion_protection"},
		"anthropic_beta_skill":            {"deletion_protection"},
		"anthropic_beta_memory_store":     {"deletion_protection"},
		"anthropic_beta_vault_credential": {"auth"},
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

func TestAgentReferences(t *testing.T) {
	r := GetProviderNamespaced().Resources["anthropic_beta_agent"]
	want := map[string]string{
		"skills.custom.skill_id":                 "anthropic_beta_skill",
		"multiagent.coordinator.agents.agent.id": "anthropic_beta_agent",
		"multiagent.multiagent_20261001.subagents.enabled.predefined_agents.agent.id": "anthropic_beta_agent",
		"multiagent.multiagent_20261001.workflows.enabled.predefined_agents.agent.id": "anthropic_beta_agent",
	}
	if len(r.References) != len(want) {
		t.Fatalf("Agent has %d references (%v), want %d", len(r.References), r.References, len(want))
	}
	for field, wantTarget := range want {
		ref, ok := r.References[field]
		if !ok {
			t.Errorf("Agent %s has no reference", field)
			continue
		}
		if ref.TerraformName != wantTarget {
			t.Errorf("Agent %s references %q, want %q", field, ref.TerraformName, wantTarget)
		}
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

// TestNoVersionLifecycle guards cmd/generator, which runs Upjet's namespaced
// pipeline without pipeline.Run's two post-generation hooks (storage version
// and lifecycle markers). Both act only on a resource with previous versions
// or explicit served or deprecated versions; until the generator runs them, no
// resource may have any.
func TestNoVersionLifecycle(t *testing.T) {
	for name, r := range GetProviderNamespaced().Resources {
		if len(r.PreviousVersions) != 0 {
			t.Errorf("%s has previous versions %v; cmd/generator skips the hook that marks the storage version", name, r.PreviousVersions)
		}
		if r.HasExplicitServedVersions() {
			t.Errorf("%s sets its served versions; cmd/generator skips the hook that marks them", name)
		}
		if d := r.GetDeprecatedVersions(); len(d) != 0 {
			t.Errorf("%s deprecates versions %v; cmd/generator skips the hook that marks them", name, d)
		}
		if r.CRDStorageVersion() != Version || r.CRDHubVersion() != Version {
			t.Errorf("%s stores %s with hub %s, want %s for both", name, r.CRDStorageVersion(), r.CRDHubVersion(), Version)
		}
	}
}
