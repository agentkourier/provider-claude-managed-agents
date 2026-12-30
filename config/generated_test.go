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

// TestCRDsStateDeletionProtectionDefault: every CRD with a deletionProtection
// field describes it, in spec.forProvider, spec.initProvider and
// status.atProvider, with the default this provider applies (false), once, and
// never with upstream's (true): a reader of kubectl explain could otherwise
// delete a resource believing it protected.
func TestCRDsStateDeletionProtectionDefault(t *testing.T) {
	want := map[string]string{
		"Agent": "archives the agent", "Environment": "deletes the environment", "MemoryStore": "deletes the memory store",
		"Skill": "deletes the skill", "Vault": "deletes the vault",
	}
	var protected []string
	for kind, crd := range loadCRDs(t) {
		root := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties
		if _, ok := root["spec"].Properties["forProvider"].Properties["deletionProtection"]; !ok {
			continue
		}
		protected = append(protected, kind)
		for _, section := range []struct {
			name  string
			props apiextensionsv1.JSONSchemaProps
		}{
			{"spec.forProvider", root["spec"].Properties["forProvider"]},
			{"spec.initProvider", root["spec"].Properties["initProvider"]},
			{"status.atProvider", root["status"].Properties["atProvider"]},
		} {
			field, ok := section.props.Properties["deletionProtection"]
			if !ok {
				t.Errorf("%s: %s has no deletionProtection", kind, section.name)
				continue
			}
			d := strings.Join(strings.Fields(field.Description), " ")
			for _, phrase := range []string{"Left unset, it is false in this provider", "deleting the resource " + want[kind],
				"Set it to true to have the provider refuse the delete"} {
				if !strings.Contains(d, phrase) {
					t.Errorf("%s %s.deletionProtection description %q lacks %q", kind, section.name, d, phrase)
				}
			}
			if n := strings.Count(d, "Whether the provider refuses"); n != 1 {
				t.Errorf("%s %s.deletionProtection description holds its text %d times, want once: %q", kind, section.name, n, d)
			}
			if l := strings.ToLower(d); strings.Contains(l, "defaults to true") || strings.Contains(l, "defaults to `true`") {
				t.Errorf("%s %s.deletionProtection description %q says it defaults to true", kind, section.name, d)
			}
		}
	}
	slices.Sort(protected)
	if !slices.Equal(protected, slices.Sorted(maps.Keys(want))) {
		t.Errorf("kinds with deletionProtection = %v, want %v", protected, slices.Sorted(maps.Keys(want)))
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
		"anthropic_beta_deployment.resources.github_repository.authorization_token_wo",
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
	for _, typ := range []any{v1alpha1.SkillFileParameters{}, v1alpha1.SkillFileInitParameters{}, v1alpha1.SkillFileObservation{}} {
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
