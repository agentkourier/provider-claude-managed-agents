// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config

const deletionProtection = "deletion_protection"

// protectedResources are the resources upstream gives a deletion_protection
// attribute. Upstream defaults it to true and refuses to destroy a protected
// resource; this provider defaults it to false, so deleting a managed
// resource removes its object unless its spec says otherwise.
var protectedResources = []string{
	"anthropic_beta_agent",
	"anthropic_beta_environment",
	"anthropic_beta_vault",
	"anthropic_beta_skill",
	"anthropic_beta_memory_store",
}

// injectDeletionProtectionDefault is the protected resources'
// TerraformConfigurationInjector. Upjet calls it with the Terraform parameters
// built from spec.forProvider merged with spec.initProvider (tfMap), after the
// Secret values are read in. A deletion_protection the spec leaves unset is
// sent as false; a value the spec sets, true or false, is sent unchanged.
func injectDeletionProtectionDefault(_ map[string]any, tfMap map[string]any) error {
	if v, ok := tfMap[deletionProtection]; !ok || v == nil {
		tfMap[deletionProtection] = false
	}
	return nil
}
