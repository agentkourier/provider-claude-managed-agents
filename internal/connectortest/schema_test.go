// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/crossplane/upjet/v2/pkg/resource"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
)

// tfBlock and tfAttribute are the parts of a block in config/schema.json, the
// Terraform provider's schema dump, that the walks below read.
type tfBlock struct {
	Attributes  map[string]tfAttribute `json:"attributes"`
	NestingMode string                 `json:"nesting_mode"`
	BlockTypes  map[string]struct {
		NestingMode string  `json:"nesting_mode"`
		Block       tfBlock `json:"block"`
	} `json:"block_types"`
}

type tfAttribute struct {
	Sensitive  bool     `json:"sensitive"`
	Optional   bool     `json:"optional"`
	Required   bool     `json:"required"`
	Computed   bool     `json:"computed"`
	NestedType *tfBlock `json:"nested_type"`
}

func loadSchemas(t *testing.T) map[string]tfBlock {
	t.Helper()
	b, err := os.ReadFile("../../config/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ProviderSchemas map[string]struct {
			ResourceSchemas map[string]struct {
				Block tfBlock `json:"block"`
			} `json:"resource_schemas"`
		} `json:"provider_schemas"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.ProviderSchemas) != 1 {
		t.Fatalf("schema.json has %d provider schemas, want 1", len(doc.ProviderSchemas))
	}
	out := map[string]tfBlock{}
	for _, p := range doc.ProviderSchemas {
		for name, r := range p.ResourceSchemas {
			out[name] = r.Block
		}
	}
	return out
}

// ignoredBy reports whether path, or an attribute above it, is in the
// resource's LateInitializer.IgnoredFields.
func ignoredBy(resource string, path []string) bool {
	ignored := config.GetProviderNamespaced().Resources[resource].LateInitializer.IgnoredFields
	for i := range path {
		if slices.Contains(ignored, strings.Join(path[:i+1], ".")) {
			return true
		}
	}
	return false
}

// TestLateInitEmptyVariantsCovered walks every served resource's schema for a
// nested attribute with a variant that is an object with no attributes
// (execution_identity's service_account, a coordinator agent's self). Upjet's
// late-init allocates such a parent and skips the empty variant;
// lateinit.Connecter copies it. Each must be one of:
//   - in LateInitializer.IgnoredFields, or under an attribute that is: for
//     an optional and computed parent, which Terraform keeps from state when
//     the spec leaves it out;
//   - covered by a case in adoptionCases, which proves the value survives
//     adoption.
//
// Being under a required attribute is no exemption: the CRD takes a required
// attribute from spec.forProvider or spec.initProvider, and late-init reaches
// under one that only initProvider holds (a credential's auth).
func TestLateInitEmptyVariantsCovered(t *testing.T) {
	schemas := loadSchemas(t)
	covered := map[string]bool{}
	for _, c := range adoptionCases {
		for _, p := range c.covers {
			covered[p] = true
		}
	}
	var found []string
	for name := range config.Kinds {
		for _, p := range emptyVariantParents(schemas[name], nil) {
			path := name + "." + strings.Join(p.path, ".")
			found = append(found, path)
			switch {
			case ignoredBy(name, p.path), covered[path]:
			case p.computed:
				t.Errorf("%s is optional and computed with an empty variant: add it, or a parent, to LateInitializer.IgnoredFields", path)
			default:
				t.Errorf("%s has an empty variant: add a case that adopts it to adoptionCases, listing it in covers", path)
			}
		}
	}
	slices.Sort(found)
	t.Logf("attributes with an empty variant (%d):\n%s", len(found), strings.Join(found, "\n"))

	// A covers entry the walk does not find is stale, and a schema dump that
	// lost its flags or nested types would pass the walk above vacuously.
	for _, want := range append([]string{
		"anthropic_beta_agent.execution_identity",
		"anthropic_beta_agent.multiagent.multiagent_20261001.advisor",
		"anthropic_beta_agent.multiagent.multiagent_20261001.subagents",
		"anthropic_beta_agent.multiagent.multiagent_20261001.subagents.enabled.predefined_agents",
		"anthropic_beta_agent.multiagent.multiagent_20261001.workflows",
		"anthropic_beta_environment.config",
		"anthropic_beta_environment.config.cloud.networking",
	}, slices.Sorted(maps.Keys(covered))...) {
		if !slices.Contains(found, want) {
			t.Errorf("the walk does not find %s", want)
		}
	}
}

type emptyVariantParent struct {
	path     []string
	computed bool
}

// emptyVariantParents lists every nested attribute under b that has a nested
// attribute with no attributes of its own.
func emptyVariantParents(b tfBlock, prefix []string) []emptyVariantParent {
	var out []emptyVariantParent
	for name, a := range b.Attributes {
		if a.NestedType == nil {
			continue
		}
		path := append(slices.Clone(prefix), name)
		if slices.ContainsFunc(slices.Collect(maps.Values(a.NestedType.Attributes)),
			func(v tfAttribute) bool { return v.NestedType != nil && len(v.NestedType.Attributes) == 0 }) {
			out = append(out, emptyVariantParent{path: path, computed: a.Optional && a.Computed})
		}
		out = append(out, emptyVariantParents(*a.NestedType, path)...)
	}
	for name, bt := range b.BlockTypes {
		out = append(out, emptyVariantParents(bt.Block, append(slices.Clone(prefix), name))...)
	}
	return out
}

// TestLateInitSensitiveRefused walks every served resource's schema for a
// sensitive attribute the spec sets, nested under another attribute. The API
// never returns its value, so an object late-init creates to hold it is
// copied without it. Each must be one of:
//   - in the kind's connection details mapping, which lateinit.Connecter
//     reads: it copies the Secret reference from spec.initProvider or refuses
//     to adopt (TestAdoptionRefusesUnfillableMCPServers);
//   - in LateInitializer.IgnoredFields, or under an attribute that is, so
//     late-init never creates its parent.
//
// A top-level sensitive attribute needs neither: late-init creates no parent
// for it, and left out of the spec it stays null in the plan as in state.
func TestLateInitSensitiveRefused(t *testing.T) {
	schemas := loadSchemas(t)
	mappings := map[string]map[string]string{}
	for _, mg := range []resource.Terraformed{
		&v1alpha1.Agent{}, &v1alpha1.Environment{}, &v1alpha1.Vault{},
		&v1alpha1.VaultCredential{}, &v1alpha1.Skill{}, &v1alpha1.MemoryStore{},
	} {
		mappings[mg.GetTerraformResourceType()] = mg.GetConnectionDetailsMapping()
	}
	var found []string
	for name := range config.Kinds {
		mapping, ok := mappings[name]
		if !ok {
			t.Errorf("%s is served but not in this test's list of kinds", name)
			continue
		}
		for _, p := range sensitiveParams(schemas[name], nil, nil) {
			if len(p.path) < 2 {
				continue
			}
			key := strings.Join(p.mapped, ".")
			found = append(found, name+"."+key)
			if _, ok := mapping[key]; ok || ignoredBy(name, p.path) {
				continue
			}
			t.Errorf("%s.%s is sensitive under a parent late-init can create: map it to a Secret reference, or ignore a parent in LateInitializer.IgnoredFields", name, key)
		}
	}
	slices.Sort(found)
	t.Logf("nested sensitive attributes (%d):\n%s", len(found), strings.Join(found, "\n"))
	for _, want := range []string{
		"anthropic_beta_agent.mcp_servers[*].url.url",
		"anthropic_beta_vault_credential.auth.mcp_oauth.refresh.refresh_token_wo",
	} {
		if !slices.Contains(found, want) {
			t.Errorf("the walk does not find %s", want)
		}
	}
}

type sensitiveParam struct {
	// path is the Terraform path; mapped is the same path as the connection
	// details mapping writes it, a list's elements marked [*].
	path, mapped []string
}

// sensitiveParams lists every sensitive attribute under b that the spec can
// set: optional or required, not only computed.
func sensitiveParams(b tfBlock, prefix, mapped []string) []sensitiveParam {
	var out []sensitiveParam
	for name, a := range b.Attributes {
		path := append(slices.Clone(prefix), name)
		m := append(slices.Clone(mapped), name)
		if a.Sensitive && (a.Optional || a.Required) {
			out = append(out, sensitiveParam{path: path, mapped: m})
		}
		if a.NestedType != nil {
			if a.NestedType.NestingMode == "list" || a.NestedType.NestingMode == "set" {
				m[len(m)-1] += "[*]"
			}
			out = append(out, sensitiveParams(*a.NestedType, path, m)...)
		}
	}
	for name, bt := range b.BlockTypes {
		m := append(slices.Clone(mapped), name)
		if bt.NestingMode == "list" || bt.NestingMode == "set" {
			m[len(m)-1] += "[*]"
		}
		out = append(out, sensitiveParams(bt.Block, append(slices.Clone(prefix), name), m)...)
	}
	return out
}
