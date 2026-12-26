// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"

	"github.com/crossplane/upjet/v2/pkg/config"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// idParameters are the names the Anthropic Go SDK gives each resource's ID
// parameter in its "missing required <name> parameter" error.
//
//nolint:gosec // G101 reads "credential" in a resource name as a hard-coded credential
var idParameters = map[string]string{
	"anthropic_beta_agent":            "agent_id",
	"anthropic_beta_environment":      "environment_id",
	"anthropic_beta_vault":            "vault_id",
	"anthropic_beta_vault_credential": "credential_id",
	"anthropic_beta_skill":            "skill_id",
	"anthropic_beta_memory_store":     "memory_store_id",
	"anthropic_beta_memory":           "memory_id",
}

// fromProvider is IdentifierFromProvider, plus: before the first create the
// external name is empty, so the provider's Read calls the SDK with an empty
// ID, and the SDK refuses with "missing required <idParam> parameter" before
// any request (anthropic-sdk-go v2.17.0, for example betaagent.go:89 and
// betavaultcredential.go:95). Upjet treats that as an Observe failure and
// never creates; this makes it read as "does not exist".
func fromProvider(idParam string) config.ExternalName {
	e := config.IdentifierFromProvider
	e.IsNotFoundDiagnosticFn = missingID(idParam)
	return e
}

// missingID returns a not-found check that matches only an error saying the
// resource's own ID parameter, idParam, is missing. Any other missing
// argument, such as a VaultCredential's vault_id, stays an error, so it can
// never lead to a create. Warnings never count.
func missingID(idParam string) func([]*tfprotov6.Diagnostic) bool {
	want := "missing required " + idParam + " parameter"
	return func(diags []*tfprotov6.Diagnostic) bool {
		for _, d := range diags {
			if d.Severity == tfprotov6.DiagnosticSeverityError && strings.Contains(d.Summary+" "+d.Detail, want) {
				return true
			}
		}
		return false
	}
}

// ExternalNameConfigs contains all external name configurations for this
// provider. Every ID is assigned by the API. A nested resource's external name
// is its own ID alone (credential_id for VaultCredential, memory_id for
// Memory): Upjet's framework client never calls ImportResourceState, and the
// parent ID comes from spec.forProvider.
var ExternalNameConfigs = externalNameConfigs()

func externalNameConfigs() map[string]config.ExternalName {
	m := make(map[string]config.ExternalName, len(idParameters))
	for name, idParam := range idParameters {
		m[name] = fromProvider(idParam)
	}
	return m
}

// ExternalNameConfigurations applies all external name configs listed in the
// table ExternalNameConfigs.
func ExternalNameConfigurations() config.ResourceOption {
	return func(r *config.Resource) {
		if e, ok := ExternalNameConfigs[r.Name]; ok {
			r.ExternalName = e
		}
	}
}
