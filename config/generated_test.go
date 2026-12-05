// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
)

// TestDeletionProtectionFromSpec runs the injector on the parameters Upjet
// builds from a generated Agent's spec, so the attribute name it sets is the
// one the generated type carries.
func TestDeletionProtectionFromSpec(t *testing.T) {
	inject := config.GetProviderNamespaced().Resources["anthropic_beta_agent"].TerraformConfigurationInjector
	for _, tc := range []struct {
		name string
		set  *bool
		want bool
	}{
		{name: "unset", set: nil, want: false},
		{name: "true", set: new(true), want: true},
		{name: "false", set: new(false), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &v1alpha1.Agent{}
			a.Spec.ForProvider.Name = new("triage")
			a.Spec.ForProvider.DeletionProtection = tc.set
			params, err := a.GetMergedParameters(true)
			if err != nil {
				t.Fatalf("GetMergedParameters() error = %v", err)
			}
			if err := inject(map[string]any{}, params); err != nil {
				t.Fatalf("injector error = %v", err)
			}
			if got := params["deletion_protection"]; got != tc.want {
				t.Errorf("deletion_protection = %v, want %v", got, tc.want)
			}
		})
	}
}

// lateInitializer is a generated kind's late-initialization from Terraform
// state attributes.
type lateInitializer interface {
	LateInitialize(attrs []byte) (bool, error)
}

// TestLateInitDoesNotRestoreDeletionProtection late-initializes each
// protected kind from a state that holds deletion_protection true, as it does
// after a spec set it true and then dropped the field. The spec must keep
// deletion_protection unset, so the injector sends false and protection is
// cleared; the object's name is late-initialized, showing late-init ran.
func TestLateInitDoesNotRestoreDeletionProtection(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		mr     lateInitializer
		nameTF string
	}{
		{kind: "Agent", mr: &v1alpha1.Agent{}, nameTF: "name"},
		{kind: "Environment", mr: &v1alpha1.Environment{}, nameTF: "name"},
		{kind: "Vault", mr: &v1alpha1.Vault{}, nameTF: "display_name"},
		{kind: "Skill", mr: &v1alpha1.Skill{}, nameTF: "display_name"},
		{kind: "MemoryStore", mr: &v1alpha1.MemoryStore{}, nameTF: "name"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			attrs := []byte(`{"id": "obj_1", "deletion_protection": true, "` + tc.nameTF + `": "adopted"}`)
			if _, err := tc.mr.LateInitialize(attrs); err != nil {
				t.Fatalf("LateInitialize() error = %v", err)
			}
			params, err := tc.mr.(interface {
				GetParameters() (map[string]any, error)
			}).GetParameters()
			if err != nil {
				t.Fatalf("GetParameters() error = %v", err)
			}
			if v, ok := params["deletion_protection"]; ok {
				t.Errorf("spec.forProvider.deletionProtection = %v after late-init, want unset", v)
			}
			if params[tc.nameTF] != "adopted" {
				t.Errorf("spec.forProvider %s = %v after late-init, want it late-initialized to adopted", tc.nameTF, params[tc.nameTF])
			}
		})
	}
}

// TestCRDsKeepSensitiveValuesInSecrets walks every attribute upstream's schema
// marks sensitive and checks the generated CRD takes it only from a Secret:
// spec.forProvider and spec.initProvider have <field>SecretRef and no
// <field>, and status.atProvider has neither.
func TestCRDsKeepSensitiveValuesInSecrets(t *testing.T) {
	crds := loadCRDs(t)
	schema := loadResourceSchemas(t)

	var found []string
	for name, kind := range config.Kinds {
		crd, ok := crds[kind]
		if !ok {
			t.Errorf("no CRD for %s", kind)
			continue
		}
		for _, path := range sensitivePaths(schema[name].Block, nil) {
			found = append(found, name+"."+strings.Join(path, "."))
			checkSecretRef(t, kind, crd, path)
		}
	}
	slices.Sort(found)
	t.Logf("sensitive attributes checked (%d):\n%s", len(found), strings.Join(found, "\n"))

	// A schema dump that lost its sensitive flags would pass the walk above
	// vacuously: the credentials and the MCP URLs must be among those found.
	for _, want := range []string{
		"anthropic_beta_agent.mcp_servers.url.url",
		"anthropic_beta_vault_credential.auth.environment_variable.secret_value_wo",
		"anthropic_beta_vault_credential.auth.mcp_oauth.access_token_wo",
		"anthropic_beta_vault_credential.auth.mcp_oauth.mcp_server_url",
		"anthropic_beta_vault_credential.auth.mcp_oauth.refresh.refresh_token_wo",
		"anthropic_beta_vault_credential.auth.mcp_oauth.refresh.token_endpoint",
		"anthropic_beta_vault_credential.auth.mcp_oauth.refresh.token_endpoint_auth.client_secret_basic.client_secret_wo",
		"anthropic_beta_vault_credential.auth.mcp_oauth.refresh.token_endpoint_auth.client_secret_post.client_secret_wo",
		"anthropic_beta_vault_credential.auth.static_bearer.mcp_server_url",
		"anthropic_beta_vault_credential.auth.static_bearer.token_wo",
	} {
		if !slices.Contains(found, want) {
			t.Errorf("upstream schema no longer marks %s sensitive", want)
		}
	}
}

func checkSecretRef(t *testing.T, kind string, crd *apiextensionsv1.CustomResourceDefinition, path []string) {
	t.Helper()
	root := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties
	leaf := lowerCamel(path[len(path)-1])
	where := kind + "." + strings.Join(path, ".")

	for _, section := range []string{"forProvider", "initProvider"} {
		parent, ok := descend(root["spec"].Properties[section], path[:len(path)-1])
		if !ok {
			t.Errorf("%s: spec.%s has no %v", where, section, path[:len(path)-1])
			continue
		}
		if _, ok := parent.Properties[leaf]; ok {
			t.Errorf("%s: spec.%s has the plain field %s", where, section, leaf)
		}
		if _, ok := parent.Properties[leaf+"SecretRef"]; !ok {
			t.Errorf("%s: spec.%s has no %sSecretRef", where, section, leaf)
		}
	}
	if parent, ok := descend(root["status"].Properties["atProvider"], path[:len(path)-1]); ok {
		if _, ok := parent.Properties[leaf]; ok {
			t.Errorf("%s: status.atProvider has the field %s", where, leaf)
		}
		if _, ok := parent.Properties[leaf+"SecretRef"]; ok {
			t.Errorf("%s: status.atProvider has the field %sSecretRef", where, leaf)
		}
	}
}

// descend follows path's attributes from s, through the items of lists.
func descend(s apiextensionsv1.JSONSchemaProps, path []string) (apiextensionsv1.JSONSchemaProps, bool) {
	for _, p := range path {
		if s.Type == "array" {
			if s.Items == nil || s.Items.Schema == nil {
				return s, false
			}
			s = *s.Items.Schema
		}
		next, ok := s.Properties[lowerCamel(p)]
		if !ok {
			return s, false
		}
		s = next
	}
	if s.Type == "array" && s.Items != nil && s.Items.Schema != nil {
		s = *s.Items.Schema
	}
	return s, true
}

// lowerCamel turns a Terraform attribute name into its CRD field name:
// mcp_server_url becomes mcpServerUrl.
func lowerCamel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
		}
	}
	return strings.Join(parts, "")
}

func loadCRDs(t *testing.T) map[string]*apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "package", "crds", "managedagents.*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no managed resource CRDs under package/crds (err %v); run make generate", err)
	}
	crds := map[string]*apiextensionsv1.CustomResourceDefinition{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.Unmarshal(b, crd); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if len(crd.Spec.Versions) != 1 {
			t.Fatalf("%s: %d versions, want 1", f, len(crd.Spec.Versions))
		}
		crds[crd.Spec.Names.Kind] = crd
	}
	return crds
}

type tfBlock struct {
	Attributes map[string]tfAttribute `json:"attributes"`
	BlockTypes map[string]struct {
		Block tfBlock `json:"block"`
	} `json:"block_types"`
}

type tfAttribute struct {
	Sensitive  bool     `json:"sensitive"`
	Optional   bool     `json:"optional"`
	Required   bool     `json:"required"`
	Computed   bool     `json:"computed"`
	NestedType *tfBlock `json:"nested_type"`
}

type tfResourceSchema struct {
	Block tfBlock `json:"block"`
}

func loadResourceSchemas(t *testing.T) map[string]tfResourceSchema {
	t.Helper()
	b, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ProviderSchemas map[string]struct {
			ResourceSchemas map[string]tfResourceSchema `json:"resource_schemas"`
		} `json:"provider_schemas"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.ProviderSchemas) != 1 {
		t.Fatalf("schema.json has %d provider schemas, want 1", len(doc.ProviderSchemas))
	}
	for _, p := range doc.ProviderSchemas {
		return p.ResourceSchemas
	}
	return nil
}

// sensitivePaths lists the paths of every attribute under b marked sensitive.
func sensitivePaths(b tfBlock, prefix []string) [][]string {
	var out [][]string
	for name, a := range b.Attributes {
		path := append(slices.Clone(prefix), name)
		if a.Sensitive {
			out = append(out, path)
		}
		if a.NestedType != nil {
			out = append(out, sensitivePaths(*a.NestedType, path)...)
		}
	}
	for name, bt := range b.BlockTypes {
		out = append(out, sensitivePaths(bt.Block, append(slices.Clone(prefix), name))...)
	}
	return out
}

// TestSkillHasNoFileSource: neither the generated Skill types nor its CRD
// have a file's source (a path on the provider's disk) or source_sha256, so
// a Skill cannot carry one to the Terraform provider.
func TestSkillHasNoFileSource(t *testing.T) {
	for _, typ := range []any{v1alpha1.FileParameters{}, v1alpha1.FileInitParameters{}, v1alpha1.FileObservation{}} {
		rt := reflect.TypeOf(typ)
		for i := range rt.NumField() {
			if tag := rt.Field(i).Tag.Get("json"); strings.Split(tag, ",")[0] == "source" {
				t.Errorf("%s has the field %s (json %q)", rt.Name(), rt.Field(i).Name, tag)
			}
		}
		if _, ok := rt.FieldByName("Content"); !ok {
			t.Errorf("%s has no Content: the walk above checks the wrong type", rt.Name())
		}
	}
	if _, ok := reflect.TypeOf(v1alpha1.SkillObservation{}).FieldByName("SourceSha256"); ok {
		t.Error("SkillObservation has SourceSha256")
	}

	crd := loadCRDs(t)["Skill"]
	root := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties
	for _, section := range []struct {
		name  string
		props apiextensionsv1.JSONSchemaProps
	}{
		{"spec.forProvider", root["spec"].Properties["forProvider"]},
		{"spec.initProvider", root["spec"].Properties["initProvider"]},
		{"status.atProvider", root["status"].Properties["atProvider"]},
	} {
		file, ok := descend(section.props, []string{"file"})
		if !ok {
			t.Errorf("%s has no file", section.name)
			continue
		}
		if _, ok := file.Properties["content"]; !ok {
			t.Errorf("%s.file has no content: the check below looks in the wrong place", section.name)
		}
		if _, ok := file.Properties["source"]; ok {
			t.Errorf("%s.file has source", section.name)
		}
		if _, ok := section.props.Properties["sourceSha256"]; ok {
			t.Errorf("%s has sourceSha256", section.name)
		}
	}
}

// adoptionTested lists the nested attributes with an empty variant, under no
// ignored or required attribute, that connectortest's
// TestAdoptionKeepsTheObject adopts: late-init fills them, and the generated
// controllers' lateinit.Connecter copies the empty variant late-init skips.
var adoptionTested = []string{
	"anthropic_beta_agent.multiagent.coordinator.agents",
	"anthropic_beta_agent.tools.agent_toolset_20260401.configs.web_fetch.url_sources.client_tool_results",
	"anthropic_beta_agent.tools.agent_toolset_20260401.configs.web_fetch.url_sources.server_tool_results",
}

// TestLateInitEmptyVariantsCovered walks every served resource's schema for a
// nested attribute with a variant that is an object with no attributes
// (execution_identity's service_account, a coordinator agent's self). Upjet's
// late-init allocates such a parent and skips the empty variant. Each must be
// one of:
//   - in LateInitializer.IgnoredFields, or under an attribute that is: for
//     an optional+computed parent, which Terraform keeps from state when the
//     spec leaves it out;
//   - under a required attribute: the spec always sets it, and late-init does
//     not descend into what the spec sets;
//   - in adoptionTested, adopted by a connector test that proves the value
//     survives.
func TestLateInitEmptyVariantsCovered(t *testing.T) {
	schema := loadResourceSchemas(t)
	pc := config.GetProviderNamespaced()
	var found []string
	for name := range config.Kinds {
		ignored := map[string]bool{}
		for _, f := range pc.Resources[name].LateInitializer.IgnoredFields {
			ignored[f] = true
		}
		for _, p := range emptyVariantParents(schema[name].Block, nil, false) {
			path := strings.Join(p.path, ".")
			found = append(found, name+"."+path)
			switch {
			case coveredBy(p.path, ignored), p.underRequired, slices.Contains(adoptionTested, name+"."+path):
			case p.computed:
				t.Errorf("%s.%s is optional and computed with an empty variant: add it, or a parent, to LateInitializer.IgnoredFields", name, path)
			default:
				t.Errorf("%s.%s has an empty variant: adopt it in connectortest's TestAdoptionKeepsTheObject and list it in adoptionTested", name, path)
			}
		}
	}
	slices.Sort(found)
	t.Logf("attributes with an empty variant (%d):\n%s", len(found), strings.Join(found, "\n"))

	// A schema dump that lost its flags or nested types would pass the walk
	// above vacuously.
	for _, want := range append([]string{
		"anthropic_beta_agent.execution_identity",
		"anthropic_beta_agent.multiagent.multiagent_20261001.advisor",
		"anthropic_beta_agent.multiagent.multiagent_20261001.subagents",
		"anthropic_beta_agent.multiagent.multiagent_20261001.subagents.enabled.predefined_agents",
		"anthropic_beta_agent.multiagent.multiagent_20261001.workflows",
		"anthropic_beta_environment.config",
		"anthropic_beta_environment.config.cloud.networking",
		"anthropic_beta_vault_credential.auth.environment_variable.networking",
		"anthropic_beta_vault_credential.auth.mcp_oauth.refresh.token_endpoint_auth",
	}, adoptionTested...) {
		if !slices.Contains(found, want) {
			t.Errorf("the walk no longer finds %s", want)
		}
	}
}

type emptyVariantParent struct {
	path          []string
	computed      bool
	underRequired bool
}

// emptyVariantParents lists every nested attribute under b that has a nested
// attribute with no attributes of its own. underRequired is whether b is
// under a required attribute.
func emptyVariantParents(b tfBlock, prefix []string, underRequired bool) []emptyVariantParent {
	var out []emptyVariantParent
	for name, a := range b.Attributes {
		if a.NestedType == nil {
			continue
		}
		path := append(slices.Clone(prefix), name)
		required := underRequired || a.Required
		if slices.ContainsFunc(slices.Collect(maps.Values(a.NestedType.Attributes)),
			func(v tfAttribute) bool { return v.NestedType != nil && len(v.NestedType.Attributes) == 0 }) {
			out = append(out, emptyVariantParent{path: path, computed: a.Optional && a.Computed, underRequired: required})
		}
		out = append(out, emptyVariantParents(*a.NestedType, path, required)...)
	}
	for name, bt := range b.BlockTypes {
		out = append(out, emptyVariantParents(bt.Block, append(slices.Clone(prefix), name), underRequired)...)
	}
	return out
}

// coveredBy reports whether path, or an attribute above it, is ignored.
func coveredBy(path []string, ignored map[string]bool) bool {
	for i := range path {
		if ignored[strings.Join(path[:i+1], ".")] {
			return true
		}
	}
	return false
}
