// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"strings"

	"github.com/crossplane/upjet/v2/pkg/config"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// fromProvider is IdentifierFromProvider, plus: before the first create the
// external name is empty, so the provider's Read calls the SDK with an empty
// ID, and the SDK refuses with "missing required <x>_id parameter" before any
// request. Upjet treats that as an Observe failure and never creates; this
// makes it read as "does not exist".
func fromProvider() config.ExternalName {
	e := config.IdentifierFromProvider
	e.IsNotFoundDiagnosticFn = isMissingRequired
	return e
}

// isMissingRequired reports whether diags hold an error saying a required
// parameter is missing. Warnings never count.
func isMissingRequired(diags []*tfprotov6.Diagnostic) bool {
	for _, d := range diags {
		if d.Severity == tfprotov6.DiagnosticSeverityError && strings.Contains(d.Summary+" "+d.Detail, "missing required ") {
			return true
		}
	}
	return false
}

// ExternalNameConfigs contains all external name configurations for this
// provider. Every ID is assigned by the API. The vault credential's external
// name is the credential ID alone: Upjet's framework client never calls
// ImportResourceState, and vault_id comes from spec.forProvider.
var ExternalNameConfigs = map[string]config.ExternalName{
	"anthropic_beta_agent":            fromProvider(),
	"anthropic_beta_environment":      fromProvider(),
	"anthropic_beta_vault":            fromProvider(),
	"anthropic_beta_vault_credential": fromProvider(),
	"anthropic_beta_skill":            fromProvider(),
	"anthropic_beta_memory_store":     fromProvider(),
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
