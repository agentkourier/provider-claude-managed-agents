// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
)

// observeEmptyID observes mg before its first create, when its external name
// is empty, with the in-process provider's real Read. It returns whether
// the resource was found, the diagnostics Read returned, which the not-found
// check judged, and the observation's error. No request may reach the
// API: the SDK refuses an empty ID before sending one.
func observeEmptyID(t *testing.T, tfName string, mg xpresource.Managed) (exists bool, diags []*tfprotov6.Diagnostic, err error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	}))
	t.Cleanup(srv.Close)

	r := config.GetProviderNamespaced().Resources[tfName]
	check := r.ExternalName.IsNotFoundDiagnosticFn
	r.ExternalName.IsNotFoundDiagnosticFn = func(d []*tfprotov6.Diagnostic) bool {
		diags = d
		return check(d)
	}
	h := newHarness(t, mg, r, srv.URL)
	obs, err := h.connect().Observe(context.Background(), mg)
	return obs.ResourceExists, diags, err
}

func named[T xpresource.Managed](mg T) T {
	mg.SetName("fresh")
	mg.SetNamespace("default")
	mg.SetUID(types.UID("uid-fresh"))
	return mg
}

func messages(diags []*tfprotov6.Diagnostic) []string {
	var out []string
	for _, d := range diags {
		if d.Severity == tfprotov6.DiagnosticSeverityError {
			out = append(out, d.Summary+": "+d.Detail)
		}
	}
	return out
}

// TestEmptyIDReadsAsNotFound observes each kind with an empty external name
// through upstream's real Read. The SDK refuses the empty ID with "missing
// required <id> parameter"; that, and only that, reads as "does not exist",
// so the reconciler creates.
func TestEmptyIDReadsAsNotFound(t *testing.T) {
	vc := named(&v1alpha1.VaultCredential{})
	vc.Spec.ForProvider.VaultID = new("vlt_fake1")
	mem := named(&v1alpha1.Memory{})
	mem.Spec.ForProvider.MemoryStoreID = new("memstore_fake1")
	// Observe plans after Read, and upstream refuses a plan for a skill with
	// no SKILL.md.
	skill := named(&v1alpha1.Skill{})
	skill.Spec.ForProvider.File = []v1alpha1.FileParameters{{Path: new("triage/SKILL.md"), Content: new("---\nname: triage\ndescription: Triage.\n---\n")}}

	for _, tc := range []struct {
		tfName string
		mg     xpresource.Managed
		want   string
	}{
		{"anthropic_beta_agent", named(&v1alpha1.Agent{}), "missing required agent_id parameter"},
		{"anthropic_beta_environment", named(&v1alpha1.Environment{}), "missing required environment_id parameter"},
		{"anthropic_beta_vault", named(&v1alpha1.Vault{}), "missing required vault_id parameter"},
		{"anthropic_beta_vault_credential", vc, "missing required credential_id parameter"},
		{"anthropic_beta_skill", skill, "missing required skill_id parameter"},
		{"anthropic_beta_memory_store", named(&v1alpha1.MemoryStore{}), "missing required memory_store_id parameter"},
		{"anthropic_beta_memory", mem, "missing required memory_id parameter"},
	} {
		t.Run(tc.tfName, func(t *testing.T) {
			exists, diags, err := observeEmptyID(t, tc.tfName, tc.mg)
			got := messages(diags)
			t.Logf("Read's errors: %q", got)
			if err != nil {
				t.Fatalf("Observe() error = %v, want the resource reported as not existing", err)
			}
			if exists {
				t.Error("Observe() found a resource with an empty ID")
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Errorf("Read's errors = %q, want one saying %q", got, tc.want)
			}
		})
	}
}

// TestMissingVaultIDIsNotNotFound observes a VaultCredential with neither an
// external name nor a vault_id. The SDK refuses the missing vault_id first;
// that is a missing argument, not a missing object, so Observe must fail
// rather than report "does not exist" and let the reconciler create.
func TestMissingVaultIDIsNotNotFound(t *testing.T) {
	exists, diags, err := observeEmptyID(t, "anthropic_beta_vault_credential", named(&v1alpha1.VaultCredential{}))
	got := messages(diags)
	t.Logf("Read's errors: %q", got)
	if len(got) != 1 || !strings.Contains(got[0], "missing required vault_id parameter") {
		t.Fatalf("Read's errors = %q, want one saying vault_id is missing", got)
	}
	if err == nil {
		t.Errorf("Observe() error = nil (exists %t), want the missing vault_id reported", exists)
	}
}

// TestMissingMemoryStoreIDIsNotNotFound observes a Memory with neither an
// external name nor a memory_store_id. The SDK refuses the missing
// memory_store_id first; that is a missing argument, not a missing object, so
// Observe must fail rather than report "does not exist".
func TestMissingMemoryStoreIDIsNotNotFound(t *testing.T) {
	exists, diags, err := observeEmptyID(t, "anthropic_beta_memory", named(&v1alpha1.Memory{}))
	got := messages(diags)
	t.Logf("Read's errors: %q", got)
	if len(got) != 1 || !strings.Contains(got[0], "missing required memory_store_id parameter") {
		t.Fatalf("Read's errors = %q, want one saying memory_store_id is missing", got)
	}
	if err == nil {
		t.Errorf("Observe() error = nil (exists %t), want the missing memory_store_id reported", exists)
	}
}
