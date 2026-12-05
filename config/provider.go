// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Package config holds the Upjet configuration of the provider: which
// Terraform resources become managed resources, their group, kind and
// version, and the per-resource changes to Upjet's defaults.
package config

import (
	// The provider schema and metadata are embedded.
	_ "embed"

	ujconfig "github.com/crossplane/upjet/v2/pkg/config"

	"github.com/anthropics/terraform-provider-anthropic/xpprovider"
)

const (
	resourcePrefix = "anthropic"
	modulePath     = "github.com/agentkourier/provider-claude-managed-agents"

	// RootGroup is the API group the managed resources' groups end in.
	RootGroup = "anthropic.m.agentkourier.dev"
	// ShortGroup is the family every managed resource is in, set explicitly
	// so the group survives upstream dropping the beta_ prefix.
	ShortGroup = "managedagents"
	// Version is the API version of every managed resource.
	Version = "v1alpha1"

	// TerraformProviderVersion is the upstream Terraform provider release the
	// provider is generated from and runs in process. Keep it in line with the
	// fork's tag in go.mod.
	TerraformProviderVersion = "0.1.0"
)

//go:embed schema.json
var providerSchema string

//go:embed provider-metadata.yaml
var providerMetadata string

// Kinds maps each Terraform resource the provider serves to its kind.
//
//nolint:gosec // G101 reads "credential" in a resource name as a hard-coded credential
var Kinds = map[string]string{
	"anthropic_beta_agent":            "Agent",
	"anthropic_beta_environment":      "Environment",
	"anthropic_beta_vault":            "Vault",
	"anthropic_beta_vault_credential": "VaultCredential",
	"anthropic_beta_skill":            "Skill",
	"anthropic_beta_memory_store":     "MemoryStore",
}

// frameworkIncludeList is the Terraform Plugin Framework include list: every
// resource in Kinds, matched exactly (the list holds regular expressions).
func frameworkIncludeList() []string {
	l := make([]string, 0, len(Kinds))
	for name := range Kinds {
		l = append(l, "^"+name+"$")
	}
	return l
}

// GetProviderNamespaced returns the provider configuration. Every managed
// resource is namespaced; no cluster-scoped kind is generated.
func GetProviderNamespaced() *ujconfig.Provider {
	pc := ujconfig.NewProvider([]byte(providerSchema), resourcePrefix, modulePath, []byte(providerMetadata),
		ujconfig.WithRootGroup(RootGroup),
		ujconfig.WithShortName("anthropic"),
		// The default CLI include list is ".+", and a resource may be in only
		// one include list: every resource here runs in process.
		ujconfig.WithIncludeList([]string{}),
		ujconfig.WithTerraformPluginFrameworkIncludeList(frameworkIncludeList()),
		ujconfig.WithTerraformPluginFrameworkProvider(xpprovider.GetProvider(TerraformProviderVersion)),
		ujconfig.WithFeaturesPackage("internal/features"),
		ujconfig.WithDefaultResourceOptions(
			ExternalNameConfigurations(),
		),
		ujconfig.WithExampleManifestConfiguration(ujconfig.ExampleManifestConfiguration{
			ManagedResourceNamespace: "default",
		}))

	configure(pc)
	pc.ConfigureResources()
	return pc
}

func configure(p *ujconfig.Provider) {
	for name, kind := range Kinds {
		p.AddResourceConfigurator(name, func(r *ujconfig.Resource) {
			r.ShortGroup = ShortGroup
			r.Kind = kind
			r.Version = Version
			// Synchronous: the reconciler records external-create-succeeded
			// only after the API call returns with the object's ID. Upjet's
			// async connector records it as soon as the call starts, so a
			// provider that dies after the API created the object but before
			// its ID was saved creates a second one. Synchronous, such a crash
			// stops at Crossplane's "cannot determine creation result" for a
			// person to resolve, and never duplicates.
			r.UseAsync = false
		})
	}
	for _, name := range protectedResources {
		p.AddResourceConfigurator(name, func(r *ujconfig.Resource) {
			r.TerraformConfigurationInjector = chainInjectors(r.TerraformConfigurationInjector, injectDeletionProtectionDefault)
			// A spec that set deletion_protection true and later drops the
			// field must end up unprotected. Late-initialized, the true in
			// state would be copied back into spec, where the injector takes
			// it for an explicit true: removing the field could never clear
			// protection. Left out of spec, the injector sends false, and
			// upstream applies a change to deletion_protection alone to
			// state only, with no API call.
			r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, deletionProtection)
		})
	}

	// execution_identity is computed and optional, and its default variant,
	// service_account, is an object with no attributes. Upjet late-initializes
	// it into spec as `executionIdentity: {}`, losing the empty
	// service_account, so the configuration then plans service_account null
	// against {} in state: an endless update loop. Don't late-initialize it.
	p.AddResourceConfigurator("anthropic_beta_agent", func(r *ujconfig.Resource) {
		r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, "execution_identity")
	})

	p.AddResourceConfigurator("anthropic_beta_skill", configureSkill)

	// The same shape on Environment: config.cloud.networking is computed and
	// optional, and its default variant, unrestricted, is an object with no
	// attributes. Late-initialized, spec gets `networking: {}`, which plans
	// both variants null against unrestricted {} in state: an update on every
	// poll (seen in the e2e against the fake API). Don't late-initialize it; a
	// networking block the spec sets is still sent.
	p.AddResourceConfigurator("anthropic_beta_environment", func(r *ujconfig.Resource) {
		r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, "config.cloud.networking")
	})

	p.AddResourceConfigurator("anthropic_beta_vault_credential", func(r *ujconfig.Resource) {
		r.References["vault_id"] = ujconfig.Reference{
			TerraformName: "anthropic_beta_vault",
		}
	})
}
