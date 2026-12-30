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
	"anthropic_beta_deployment":       "Deployment",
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
	for name, o := range protectedResources {
		p.AddResourceConfigurator(name, func(r *ujconfig.Resource) {
			configureDeletionProtection(r, o)
		})
	}

	// Upjet's late-init allocates an optional+computed object before it
	// looks inside, and skips any variant that is an object with no
	// attributes; when nothing else in it is copied, spec keeps the empty
	// parent (`executionIdentity: {}`), which plans every variant null against
	// the empty variant in state: an update on every poll. Each such parent
	// is not late-initialized; being computed, a parent the spec leaves out
	// keeps the API's value, and one the spec sets is still sent. (A parent
	// that is not computed is late-initialized whole: the generated
	// controllers' lateinit.Connecter copies the empty variant.)
	// internal/connectortest's TestLateInitEmptyVariantsCovered walks the
	// schema for both.
	//
	// Agent: execution_identity defaults to service_account {}; each of
	// multiagent_20261001's advisor, subagents and workflows to disabled {}.
	// Late-init copies multiagent only into a spec that leaves it out, as an
	// adopted agent's may (it never descends into an object the spec sets).
	p.AddResourceConfigurator("anthropic_beta_agent", func(r *ujconfig.Resource) {
		r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields,
			"execution_identity",
			"multiagent.multiagent_20261001.advisor",
			"multiagent.multiagent_20261001.subagents",
			"multiagent.multiagent_20261001.workflows",
		)
		// mcp_servers is not late-initialized either: each server's url is
		// sensitive, so late-init would copy the servers without it, and the
		// next update would remove the URLs. Declared only in initProvider,
		// the servers are planned from state; declared nowhere while the
		// agent has some, the generated controller's lateinit.Connecter
		// refuses before any write, under management policies that
		// late-initialize and update.
		r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, "mcp_servers")
	})

	// Environment: config is computed, and one of its variants, self_hosted,
	// is an object with no attributes: a self-hosted environment
	// late-initializes as `config: {}`. Ignoring config.self_hosted alone
	// would not help, as config itself is still allocated. Ignoring config
	// also covers config.cloud.networking, whose default, unrestricted, is
	// empty too (an update on every poll, seen in the e2e against the fake
	// API).
	p.AddResourceConfigurator("anthropic_beta_environment", func(r *ujconfig.Resource) {
		r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, "config")
	})

	p.AddResourceConfigurator("anthropic_beta_skill", configureSkill)

	// VaultCredential: auth is not late-initialized. It is required, so the
	// spec always holds it, in forProvider or initProvider. Held in
	// forProvider, late-init leaves it alone anyway (it does not descend
	// into an object the spec sets). Held only in initProvider, late-init
	// would copy it into forProvider without its Secret references, a
	// required one as one with no name, which the preflight check then
	// refuses on every Connect; left out of forProvider, auth is planned
	// from initProvider, whose fields Upjet does not update.
	p.AddResourceConfigurator("anthropic_beta_vault_credential", func(r *ujconfig.Resource) {
		r.References["vault_id"] = ujconfig.Reference{
			TerraformName: "anthropic_beta_vault",
		}
		r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, "auth")
	})

	// Deployment: resources is not late-initialized. Upstream replaces the
	// entire resources list on every update, and a github_repository entry can
	// carry a write-only authorization_token_wo from a Secret. Late-init would
	// copy the repository without authorizationTokenWoSecretRef, so the next
	// update to any field would send resources without the token and drop it.
	// Ignoring resources causes lateinit.Connecter to refuse adopting an
	// object whose resources are undeclared or declared in both forProvider
	// and initProvider.
	p.AddResourceConfigurator("anthropic_beta_deployment", func(r *ujconfig.Resource) {
		r.References["environment_id"] = ujconfig.Reference{
			TerraformName: "anthropic_beta_environment",
		}
		r.References["agent.agent.id"] = ujconfig.Reference{
			TerraformName: "anthropic_beta_agent",
		}
		r.References["vault_ids"] = ujconfig.Reference{
			TerraformName: "anthropic_beta_vault",
		}
		r.References["resources.memory_store.memory_store_id"] = ujconfig.Reference{
			TerraformName: "anthropic_beta_memory_store",
		}
		r.LateInitializer.IgnoredFields = append(r.LateInitializer.IgnoredFields, "resources")
	})
}
