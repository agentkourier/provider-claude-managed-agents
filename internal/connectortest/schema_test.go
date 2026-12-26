// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crossplane/upjet/v2/pkg/resource"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	fwschema "github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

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

// ignoredBy returns the path of the attribute in the resource's
// LateInitializer.IgnoredFields that is path or above it, if any.
func ignoredBy(resource string, path []string) ([]string, bool) {
	ignored := config.GetProviderNamespaced().Resources[resource].LateInitializer.IgnoredFields
	for i := range path {
		if slices.Contains(ignored, strings.Join(path[:i+1], ".")) {
			return path[:i+1], true
		}
	}
	return nil, false
}

// safelyIgnored reports whether path is under an attribute the resource's
// late-init ignores that is optional and computed, or required and top-level.
// Left out of the spec, an optional and computed attribute keeps the API's
// value; a top-level required one is never left out, as the CRD requires it
// in forProvider or initProvider (Upjet makes a nested required attribute
// optional in the CRD). An optional attribute that is not computed is not
// safe to ignore: left out of the spec, Terraform plans it null.
func safelyIgnored(b tfBlock, resource string, path []string) bool {
	at, ok := ignoredBy(resource, path)
	if !ok {
		return false
	}
	a, ok := attributeAt(b, at)
	return ok && (a.Required && len(at) == 1 || a.Optional && a.Computed)
}

// attributeAt returns the attribute at path under b.
func attributeAt(b tfBlock, path []string) (tfAttribute, bool) {
	for i, name := range path {
		a, ok := b.Attributes[name]
		if !ok {
			return tfAttribute{}, false
		}
		if i == len(path)-1 {
			return a, true
		}
		if a.NestedType == nil {
			return tfAttribute{}, false
		}
		b = *a.NestedType
	}
	return tfAttribute{}, false
}

// TestLateInitEmptyVariantsCovered walks every served resource's schema for a
// nested attribute with a variant that is an object with no attributes
// (execution_identity's service_account, a coordinator agent's self). Upjet's
// late-init allocates such a parent and skips the empty variant;
// lateinit.Connecter copies it. Each must be one of:
//   - in LateInitializer.IgnoredFields, or under an attribute that is, when
//     that attribute is optional and computed, or required and top-level
//     (safelyIgnored);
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
			case safelyIgnored(schemas[name], name, p.path), covered[path]:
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

// emptyVariantParents lists every configurable nested attribute under b that
// has a nested attribute with no attributes of its own. Computed-only
// (read-only) attributes are skipped because they never appear in
// spec.forProvider or spec.initProvider and late-init never touches them.
func emptyVariantParents(b tfBlock, prefix []string) []emptyVariantParent {
	var out []emptyVariantParent
	for name, a := range b.Attributes {
		if a.NestedType == nil || (a.Computed && !a.Optional && !a.Required) {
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
// sensitive attribute the spec sets, nested under another attribute. Its value
// never reaches status.atProvider, and the spec takes it only from a Secret
// reference, which late-init cannot fill, so late-init would copy its parent
// without it, and the next update would remove the value. Each must be one of:
//   - under a path the resource's late-init ignores that is required and
//     top-level, or optional and computed (safelyIgnored): the spec always
//     holds a top-level required one, and Terraform keeps the API's value of
//     an optional and computed one the spec leaves out;
//   - under an ignored path that is optional and not computed, reached through
//     objects alone, and in the kind's connection details mapping: left out of
//     both spec.forProvider and spec.initProvider while the object holds a
//     value there, it would be planned null, and lateinit.Connecter refuses
//     that case (TestAdoptionRefusesUndeclaredMCPServers);
//   - not ignored, so late-init can create its parent, but never sent on
//     update, and optional: write-only (sent only when its version changes),
//     or one whose change Terraform plans as a replacement. The latter fails
//     closed but stuck: late-init copies its parent without it, the plan
//     differs from state, and Upjet refuses every update with "requires
//     replacement" until the spec declares it. A required one is excluded
//     whatever its kind: Upjet makes a required Secret reference a struct,
//     not a pointer, so late-init would persist it with no Secret name, and
//     every Connect after would fail the preflight check.
//
// A top-level sensitive attribute needs none of these: late-init creates no
// parent for it, and left out of the spec it stays null in the plan as in
// state.
//
// notSentOnUpdate does not see every way an attribute escapes an update: a
// plan modifier on a parent, the resource's own ModifyPlan, an attribute the
// API takes only on create (the upstream model's create_only tag) without a
// replacement, or a conditional RequiresReplaceIf. Each of those makes it
// call an attribute sent when it is not, so this test asks for an ignore it
// could do without: stricter than needed, never laxer.
func TestLateInitSensitiveRefused(t *testing.T) {
	schemas := loadSchemas(t)
	pc := config.GetProviderNamespaced()
	mappings := map[string]map[string]string{}
	for _, mg := range []resource.Terraformed{
		&v1alpha1.Agent{}, &v1alpha1.Deployment{}, &v1alpha1.Environment{}, &v1alpha1.Vault{},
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
		fw := frameworkSchema(t, pc.Resources[name].TerraformPluginFrameworkResource)
		for _, p := range sensitiveParams(schemas[name], nil, nil) {
			if len(p.path) < 2 {
				continue
			}
			key := strings.Join(p.mapped, ".")
			found = append(found, name+"."+key)
			if at, ok := ignoredBy(name, p.path); ok {
				_, mapped := mapping[key]
				switch {
				case safelyIgnored(schemas[name], name, p.path):
				case !mapped:
					t.Errorf("%s.%s is under %s, ignored, optional and not computed, and is not in the connection details mapping, so the connecter does not refuse a spec that leaves it out",
						name, key, strings.Join(at, "."))
				case strings.Contains(strings.Join(p.mapped[:len(at)-1], "."), "[*]"):
					t.Errorf("%s.%s is under %s, ignored, through a list, which the connecter's refusal does not follow",
						name, key, strings.Join(at, "."))
				}
				continue
			}
			a, _ := attributeAt(schemas[name], p.path)
			switch {
			case a.Required:
				t.Errorf("%s.%s is sensitive and required, and late-init can create its parent, persisting its Secret reference with no name: ignore a parent in LateInitializer.IgnoredFields", name, key)
			case notSentOnUpdate(t, fw, p.path) == "":
				t.Errorf("%s.%s is sensitive and sent on update, and late-init can create its parent without it: ignore a parent in LateInitializer.IgnoredFields", name, key)
			}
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

	// The checks on the framework schema find what they look for.
	cred := frameworkSchema(t, pc.Resources["anthropic_beta_vault_credential"].TerraformPluginFrameworkResource)
	for path, want := range map[string]string{
		"auth.static_bearer.token_wo":           "write-only",
		"auth.static_bearer.mcp_server_url":     "replaced on change",
		"auth.mcp_oauth.refresh.token_endpoint": "replaced on change",
	} {
		if got := notSentOnUpdate(t, cred, strings.Split(path, ".")); got != want {
			t.Errorf("anthropic_beta_vault_credential.%s: %q, want %q", path, got, want)
		}
	}
	// Upjet makes a required attribute's Secret reference a struct and an
	// optional one's a pointer, as the check on required attributes assumes.
	for _, c := range []struct {
		field reflect.StructField
		want  reflect.Kind
	}{
		{mustField(t, v1alpha1.RefreshParameters{}, "RefreshTokenWoSecretRef"), reflect.Struct},
		{mustField(t, v1alpha1.StaticBearerParameters{}, "TokenWoSecretRef"), reflect.Pointer},
	} {
		if got := c.field.Type.Kind(); got != c.want {
			t.Errorf("%s is a %s, want a %s", c.field.Name, got, c.want)
		}
	}
	agent := frameworkSchema(t, pc.Resources["anthropic_beta_agent"].TerraformPluginFrameworkResource)
	if got := notSentOnUpdate(t, agent, []string{"mcp_servers", "url", "url"}); got != "" {
		t.Errorf("anthropic_beta_agent.mcp_servers.url.url: %q, want it sent on update", got)
	}
}

func mustField(t *testing.T, v any, name string) reflect.StructField {
	t.Helper()
	f, ok := reflect.TypeOf(v).FieldByName(name)
	if !ok {
		t.Fatalf("%T has no field %s", v, name)
	}
	return f
}

// TestLateInitIgnoresAreSafe checks every path in a served resource's
// LateInitializer.IgnoredFields. Late-init does not copy an ignored path into
// a spec that leaves it out, so Terraform plans it from the spec. Each must be
// one of:
//   - required and top-level: the CRD requires it in forProvider or
//     initProvider, so the spec always holds it (Upjet makes a nested
//     required attribute optional in the CRD, so that guarantees nothing);
//   - optional and computed: left out, Terraform keeps the API's value;
//   - optional and not computed, above a Secret reference of the kind's
//     connection details mapping, and reached through single objects:
//     left out of both spec.forProvider and spec.initProvider while the
//     object holds a value there, it would be planned null, and
//     lateinit.Connecter refuses that case.
//
// Any other ignored path would be planned null on adoption, and the update
// would remove what the object holds there.
func TestLateInitIgnoresAreSafe(t *testing.T) {
	schemas := loadSchemas(t)
	pc := config.GetProviderNamespaced()
	mappings := map[string]map[string]string{}
	for _, mg := range []resource.Terraformed{
		&v1alpha1.Agent{}, &v1alpha1.Deployment{}, &v1alpha1.Environment{}, &v1alpha1.Vault{},
		&v1alpha1.VaultCredential{}, &v1alpha1.Skill{}, &v1alpha1.MemoryStore{},
	} {
		mappings[mg.GetTerraformResourceType()] = mg.GetConnectionDetailsMapping()
	}
	checked := 0
	for name := range config.Kinds {
		for _, f := range pc.Resources[name].LateInitializer.IgnoredFields {
			checked++
			path := strings.Split(f, ".")
			a, ok := attributeAt(schemas[name], path)
			switch {
			case !ok:
				t.Errorf("%s.%s is ignored by late-init but not in the schema", name, f)
			case a.Required && len(path) == 1, a.Optional && a.Computed:
			case !aboveRef(mappings[name], f):
				t.Errorf("%s.%s is ignored by late-init, optional and not computed, and above no Secret reference, so the connecter does not refuse a spec that leaves it out: an update would remove it", name, f)
			case !throughObjects(schemas[name], path):
				t.Errorf("%s.%s is ignored by late-init under a list, which the connecter's refusal does not follow", name, f)
			}
		}
	}
	if checked == 0 {
		t.Error("no resource ignores anything: the walk checks the wrong config")
	}
}

// aboveRef reports whether the Terraform path tf is above a key of mapping,
// a list's elements written [*].
func aboveRef(mapping map[string]string, tf string) bool {
	for k := range mapping {
		if strings.HasPrefix(strings.ReplaceAll(k, "[*]", "")+".", tf+".") && strings.ReplaceAll(k, "[*]", "") != tf {
			return true
		}
	}
	return false
}

// throughObjects reports whether every attribute above the last of path is
// a single nested object.
func throughObjects(b tfBlock, path []string) bool {
	for i := 1; i < len(path); i++ {
		a, ok := attributeAt(b, path[:i])
		if !ok || a.NestedType == nil || a.NestedType.NestingMode != "single" {
			return false
		}
	}
	return true
}

func frameworkSchema(t *testing.T, r fwresource.Resource) fwschema.Schema {
	t.Helper()
	if r == nil {
		t.Fatal("the resource has no Terraform plugin framework resource")
	}
	var resp fwresource.SchemaResponse
	r.Schema(context.Background(), fwresource.SchemaRequest{}, &resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("schema: %v", resp.Diagnostics)
	}
	return resp.Schema
}

// notSentOnUpdate returns why the attribute at path is never sent on update:
// "write-only", or "replaced on change" when one of its plan modifiers is
// stringplanmodifier.RequiresReplace, which requires a replacement for any
// change. It returns "" for an attribute an
// update sends.
func notSentOnUpdate(t *testing.T, s fwschema.Schema, path []string) string {
	t.Helper()
	attrs := s.Attributes
	var a fwschema.Attribute
	underList := false
	for i, name := range path {
		var ok bool
		if a, ok = attrs[name]; !ok {
			t.Fatalf("the framework schema has no %s", strings.Join(path[:i+1], "."))
		}
		switch n := a.(type) {
		case fwschema.SingleNestedAttribute:
			attrs = n.Attributes
		case fwschema.ListNestedAttribute:
			underList = true
			attrs = n.NestedObject.Attributes
		case fwschema.SetNestedAttribute:
			underList = true
			attrs = n.NestedObject.Attributes
		case fwschema.MapNestedAttribute:
			attrs = n.NestedObject.Attributes
		}
	}
	// A write-only attribute inside a list (such as Deployment's
	// resources[].github_repository.authorization_token_wo) is resent whenever
	// the parent list is replaced on update, so it is NOT exempt from late-init
	// protection.
	if a.IsWriteOnly() && !underList {
		return "write-only"
	}
	sa, ok := a.(fwschema.StringAttribute)
	if !ok {
		// Only string attributes are checked for a replacement: every
		// sensitive one is a string today.
		t.Fatalf("%s is a %T, not a string attribute", strings.Join(path, "."), a)
	}
	// stringplanmodifier.RequiresReplace, unconditional: its description,
	// and a replacement required for a change of a resource that exists,
	// from one value to another. A conditional modifier does not count.
	unconditional := stringplanmodifier.RequiresReplace().Description(context.Background())
	exists := tftypes.NewValue(tftypes.Object{AttributeTypes: map[string]tftypes.Type{}}, map[string]tftypes.Value{})
	for _, m := range sa.PlanModifiers {
		req := planmodifier.StringRequest{
			State:       tfsdk.State{Raw: exists},
			Plan:        tfsdk.Plan{Raw: exists},
			StateValue:  types.StringValue("https://one.example.invalid/"),
			PlanValue:   types.StringValue("https://two.example.invalid/"),
			ConfigValue: types.StringValue("https://two.example.invalid/"),
		}
		var resp planmodifier.StringResponse
		resp.PlanValue = req.PlanValue
		m.PlanModifyString(context.Background(), req, &resp)
		if resp.RequiresReplace && m.Description(context.Background()) == unconditional {
			return "replaced on change"
		}
	}
	return ""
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
