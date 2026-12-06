// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"

	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
)

const deletionProtection = "deletion_protection"

// protectedObject names what a protected resource manages and what deleting
// it does to that object, for the field's description.
type protectedObject struct {
	noun string
	verb string
}

// protectedResources are the resources upstream gives a deletion_protection
// attribute, with the object each manages. Upstream defaults it to true and
// refuses to destroy a protected resource; this provider defaults it to
// false, so deleting a managed resource removes its object unless its spec
// says otherwise.
var protectedResources = map[string]protectedObject{
	"anthropic_beta_agent":        {noun: "agent", verb: "archives"},
	"anthropic_beta_environment":  {noun: "environment", verb: "deletes"},
	"anthropic_beta_vault":        {noun: "vault", verb: "deletes"},
	"anthropic_beta_skill":        {noun: "skill", verb: "deletes"},
	"anthropic_beta_memory_store": {noun: "memory store", verb: "deletes"},
}

// configureDeletionProtection makes the resource's deletion_protection
// default to false and says so in its description.
//
// The generated description is the scraped docs' text for the argument
// followed by the schema's; both say upstream's default, true. The scraped
// text is dropped and the schema's replaced, so the CRD (and kubectl explain)
// states the default the injector applies.
func configureDeletionProtection(r *ujconfig.Resource, o protectedObject) {
	r.TerraformConfigurationInjector = chainInjectors(r.TerraformConfigurationInjector, injectDeletionProtectionDefault)
	// A spec that set deletion_protection true and later drops the field must
	// end up unprotected. Late-initialized, the true in state would be copied
	// back into spec, where the injector takes it for an explicit true:
	// removing the field could never clear protection. Left out of spec, the
	// injector sends false, and upstream applies a change to
	// deletion_protection alone to state only, with no API call.
	r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, deletionProtection)
	if s, ok := r.TerraformResource.Schema[deletionProtection]; ok {
		s.Description = deletionProtectionDescription(o)
	}
	if r.MetaResource != nil {
		delete(r.MetaResource.ArgumentDocs, deletionProtection)
	}
}

// deletionProtectionDescription is the description of deletion_protection
// for a resource that manages o. It must not contain the word "terraform":
// Upjet drops every sentence that does.
func deletionProtectionDescription(o protectedObject) string {
	return fmt.Sprintf("Whether the provider refuses to delete the %[1]s. Left unset, it is false in this provider, "+
		"unlike upstream: deleting the resource %[2]s the %[1]s. Set it to true to have the provider refuse the delete. "+
		"To delete a protected %[1]s, set this to false in spec.forProvider or remove it, wait until "+
		"status.atProvider.deletionProtection is false, then delete the resource.",
		o.noun, o.verb)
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
