// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kjson "k8s.io/apimachinery/pkg/runtime/serializer/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/kube-openapi/pkg/validation/spec"
	"k8s.io/kube-openapi/pkg/validation/strfmt"
	"k8s.io/kube-openapi/pkg/validation/validate"
	"sigs.k8s.io/yaml"

	"github.com/agentkourier/provider-claude-managed-agents/config"
)

// TestProviderConfigExamplesHaveRequiredFields checks that the ProviderConfig
// and ClusterProviderConfig examples set every field their CRDs require, which
// the API server would otherwise refuse when they are applied.
func TestProviderConfigExamplesHaveRequiredFields(t *testing.T) {
	crds := map[string]*apiextensionsv1.CustomResourceDefinition{}
	for _, name := range []string{"providerconfigs", "clusterproviderconfigs"} {
		b, err := os.ReadFile(filepath.Join("..", "package", "crds", "anthropic.m.agentkourier.dev_"+name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.Unmarshal(b, crd); err != nil {
			t.Fatal(err)
		}
		crds[crd.Spec.Names.Kind] = crd
	}

	examples, err := filepath.Glob(filepath.Join("..", "examples", "namespaced", "providerconfig", "*.yaml"))
	if err != nil || len(examples) == 0 {
		t.Fatalf("no ProviderConfig examples (err %v)", err)
	}
	for _, f := range examples {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var obj map[string]any
			if err := yaml.Unmarshal(b, &obj); err != nil {
				t.Fatal(err)
			}
			kind, _ := obj["kind"].(string)
			crd, ok := crds[kind]
			if !ok {
				t.Fatalf("no CRD for kind %q", kind)
			}
			for _, missing := range missingRequired(*crd.Spec.Versions[0].Schema.OpenAPIV3Schema, obj, kind) {
				t.Errorf("%s does not set %s, which the CRD requires", f, missing)
			}
		})
	}
}

// missingRequired lists the fields s requires that v, and each object in v
// that s describes, leaves out.
func missingRequired(s apiextensionsv1.JSONSchemaProps, v any, at string) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	for _, r := range s.Required {
		if _, ok := m[r]; !ok {
			out = append(out, at+"."+r)
		}
	}
	for k, child := range m {
		if p, ok := s.Properties[k]; ok {
			out = append(out, missingRequired(p, child, at+"."+k)...)
		}
	}
	return out
}

// managedGroup is the API group of every managed resource.
const managedGroup = config.ShortGroup + "." + config.RootGroup

// exampleSets are the directories under examples/ whose manifests are meant
// to be applied together, each with what it must hold.
var exampleSets = []struct {
	dir string
	// kinds are the managed resource kinds the set must hold.
	kinds []string
}{
	{dir: "namespaced", kinds: sortedKinds()},
	{dir: "demo", kinds: []string{"Agent", "Environment", "Vault", "VaultCredential"}},
	{dir: "policy"},
}

func sortedKinds() []string {
	var out []string
	for _, k := range config.Kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// example is one manifest of an example file.
type example struct {
	file string
	obj  map[string]any
}

func (e example) kind() string       { s, _ := e.obj["kind"].(string); return s }
func (e example) apiVersion() string { s, _ := e.obj["apiVersion"].(string); return s }
func (e example) name() string       { s, _ := nested(e.obj, "metadata", "name").(string); return s }
func (e example) namespace() string {
	s, _ := nested(e.obj, "metadata", "namespace").(string)
	return s
}
func (e example) String() string {
	return fmt.Sprintf("%s %s/%s (%s)", e.kind(), e.namespace(), e.name(), e.file)
}

// readExamples returns every manifest of the .yaml files under examples/dir.
// Only .yaml files count: the package build (crossplane xpkg build
// --examples-root) reads those, and a template such as secret.yaml.tmpl is
// for a person to copy.
func readExamples(t *testing.T, dir string) []example {
	t.Helper()
	var out []example
	root := filepath.Join("..", "examples", dir)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".yaml" {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		r := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(b)))
		for {
			doc, err := r.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			var obj map[string]any
			if err := yaml.Unmarshal(doc, &obj); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if obj == nil {
				// The package build refuses a document without a kind,
				// a comment-only one included.
				return fmt.Errorf("%s holds a document with no object", path)
			}
			rel, _ := filepath.Rel(filepath.Join("..", "examples"), path)
			out = append(out, example{file: rel, obj: obj})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("no examples under %s", root)
	}
	return out
}

// crdSchema is a served version of a CRD in package/crds, in the forms the
// checks below take.
type crdSchema struct {
	v1         *apiextensionsv1.JSONSchemaProps
	openAPI    *spec.Schema
	structural *structuralschema.Structural
}

// readCRDs returns every CRD in package/crds by group, version and kind.
func readCRDs(t *testing.T) map[schema.GroupVersionKind]crdSchema {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "package", "crds", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no CRDs (err %v)", err)
	}
	out := map[schema.GroupVersionKind]crdSchema{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.Unmarshal(b, crd); err != nil {
			t.Fatal(err)
		}
		for _, v := range crd.Spec.Versions {
			if !v.Served {
				continue
			}
			s := v.Schema.OpenAPIV3Schema
			var internal apiextensions.JSONSchemaProps
			if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(s, &internal, nil); err != nil {
				t.Fatal(err)
			}
			structural, err := structuralschema.NewStructural(&internal)
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			j, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			openAPI := &spec.Schema{}
			if err := json.Unmarshal(j, openAPI); err != nil {
				t.Fatal(err)
			}
			gvk := schema.GroupVersionKind{Group: crd.Spec.Group, Version: v.Name, Kind: crd.Spec.Names.Kind}
			out[gvk] = crdSchema{v1: s, openAPI: openAPI, structural: structural}
		}
	}
	return out
}

// TestExamplesApplyAgainstTheCRDs checks every manifest under examples/ the
// way the API server would on apply, without a cluster: an object of a CRD
// in package/crds against that CRD's schema (types, enums and required
// fields, unknown fields, which kubectl's strict field validation refuses,
// and the CRD's validation rules); any other object strictly against its
// built-in type.
func TestExamplesApplyAgainstTheCRDs(t *testing.T) {
	crds := readCRDs(t)
	strict := kjson.NewSerializerWithOptions(kjson.DefaultMetaFactory, clientgoscheme.Scheme, clientgoscheme.Scheme,
		kjson.SerializerOptions{Yaml: true, Strict: true})
	for _, set := range exampleSets {
		for _, e := range readExamples(t, set.dir) {
			t.Run(e.String(), func(t *testing.T) {
				gvk := schema.FromAPIVersionAndKind(e.apiVersion(), e.kind())
				crd, ok := crds[gvk]
				if !ok {
					b, err := yaml.Marshal(e.obj)
					if err != nil {
						t.Fatal(err)
					}
					if _, _, err := strict.Decode(b, nil, nil); err != nil {
						t.Errorf("not a CRD in package/crds, and not a valid built-in object: %v", err)
					}
					return
				}
				if res := validate.NewSchemaValidator(crd.openAPI, nil, "", strfmt.Default).Validate(e.obj); !res.IsValid() {
					for _, err := range res.Errors {
						t.Errorf("schema: %v", err)
					}
				}
				obj := deepCopyJSON(t, e.obj)
				if unknown := pruning.PruneWithOptions(obj, crd.structural, true,
					structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true}); len(unknown) > 0 {
					t.Errorf("fields the CRD does not have: %v", unknown)
				}
				for _, err := range ruleErrors(crd.v1, e.obj) {
					t.Error(err)
				}
			})
		}
	}
}

// requiredParameterRule is the only validation rule Upjet generates: a
// required argument may be given in spec.forProvider or spec.initProvider,
// and is required only under management policies that create or update.
var requiredParameterRule = regexp.MustCompile(`^!\('\*' in self\.managementPolicies \|\| 'Create' in self\.managementPolicies \|\| 'Update' in self\.managementPolicies\) \|\| has\(self\.forProvider\.(\w+)\) \|\| \(has\(self\.initProvider\) && has\(self\.initProvider\.(\w+)\)\)$`)

// ruleErrors evaluates the CRD's x-kubernetes-validations rules on obj. It
// knows only the rule Upjet generates on spec, and fails on any other, so a
// rule it cannot evaluate is never passed over.
func ruleErrors(s *apiextensionsv1.JSONSchemaProps, obj map[string]any) []error {
	var errs []error
	walkSchema(*s, "", func(path string, p apiextensionsv1.JSONSchemaProps) {
		for _, r := range p.XValidations {
			m := requiredParameterRule.FindStringSubmatch(r.Rule)
			if path != ".spec" || m == nil || m[1] != m[2] {
				errs = append(errs, fmt.Errorf("the CRD has a rule this test cannot evaluate, at %s: %s", path, r.Rule))
				continue
			}
			specObj, _ := obj["spec"].(map[string]any)
			policies := []any{"*"} // the CRD's default
			if p, ok := specObj["managementPolicies"].([]any); ok {
				policies = p
			}
			if !slices.ContainsFunc(policies, func(p any) bool { return p == "*" || p == "Create" || p == "Update" }) {
				continue
			}
			field := m[1]
			if nested(specObj, "forProvider", field) == nil && nested(specObj, "initProvider", field) == nil {
				errs = append(errs, fmt.Errorf("rule: %s", r.Message))
			}
		}
	})
	return errs
}

// walkSchema calls fn on s and every schema below it, with its path.
func walkSchema(s apiextensionsv1.JSONSchemaProps, path string, fn func(string, apiextensionsv1.JSONSchemaProps)) {
	fn(path, s)
	for k, p := range s.Properties {
		walkSchema(p, path+"."+k, fn)
	}
	if s.Items != nil && s.Items.Schema != nil {
		walkSchema(*s.Items.Schema, path+"[]", fn)
	}
	if s.AdditionalProperties != nil && s.AdditionalProperties.Schema != nil {
		walkSchema(*s.AdditionalProperties.Schema, path+"{}", fn)
	}
}

// TestExampleSetsPassThePreflightChecks checks that each example set, applied
// as it is, would not be refused by the provider before it calls the API:
// every Secret a managed resource names through a ...SecretRef is in the set,
// in the resource's namespace, with the key it names; every Skill file has
// content; every environment variable VaultCredential sets networking, with
// exactly one of unrestricted and limited, and allowed hosts for limited; and
// every ProviderConfig and Vault a resource refers to is in the set. It also
// checks each set holds the kinds it is for. Networking may be declared in
// spec.forProvider or spec.initProvider, not both, and is judged on its own.
// Unlike the provider, this does not skip a resource whose management
// policies allow neither Create nor Update: an example should be complete.
func TestExampleSetsPassThePreflightChecks(t *testing.T) {
	for _, set := range exampleSets {
		t.Run(set.dir, func(t *testing.T) {
			examples := readExamples(t, set.dir)
			has := func(kind, ns, name string) bool {
				return slices.ContainsFunc(examples, func(e example) bool {
					return e.kind() == kind && e.namespace() == ns && e.name() == name
				})
			}
			secretKeys := map[string][]string{} // namespace/name: keys
			for _, e := range examples {
				if e.kind() != "Secret" {
					continue
				}
				id := e.namespace() + "/" + e.name()
				for _, field := range []string{"data", "stringData"} {
					m, _ := e.obj[field].(map[string]any)
					for k := range m {
						secretKeys[id] = append(secretKeys[id], k)
					}
				}
			}
			var kinds []string
			for _, e := range examples {
				gvk := schema.FromAPIVersionAndKind(e.apiVersion(), e.kind())
				if gvk.Group != managedGroup {
					continue
				}
				if !slices.Contains(kinds, e.kind()) {
					kinds = append(kinds, e.kind())
				}
				specObj, _ := e.obj["spec"].(map[string]any)
				for _, ref := range secretRefs(specObj, "spec") {
					keys, ok := secretKeys[e.namespace()+"/"+ref.name]
					switch {
					case !ok:
						t.Errorf("%s: %s names Secret %s/%s, which the set does not make", e, ref.field, e.namespace(), ref.name)
					case !slices.Contains(keys, ref.key):
						t.Errorf("%s: %s names key %q of Secret %s, which has keys %v", e, ref.field, ref.key, ref.name, keys)
					}
				}
				if pc, ok := specObj["providerConfigRef"].(map[string]any); ok {
					kind, _ := pc["kind"].(string)
					name, _ := pc["name"].(string)
					ns := e.namespace()
					if kind == "ClusterProviderConfig" {
						ns = ""
					}
					if !has(kind, ns, name) {
						t.Errorf("%s names %s %s, which the set does not make", e, kind, name)
					}
				} else {
					t.Errorf("%s sets no providerConfigRef: name the set's own, not the cluster's default", e)
				}
				if name, ok := nested(specObj, "forProvider", "vaultIdRef", "name").(string); ok && !has("Vault", e.namespace(), name) {
					t.Errorf("%s: vaultIdRef names Vault %s, which the set does not make", e, name)
				}
				if name, ok := nested(specObj, "forProvider", "memoryStoreIdRef", "name").(string); ok && !has("MemoryStore", e.namespace(), name) {
					t.Errorf("%s: memoryStoreIdRef names MemoryStore %s, which the set does not make", e, name)
				}
				if e.kind() == "Skill" {
					for _, at := range []string{"forProvider", "initProvider"} {
						files, _ := nested(specObj, at, "file").([]any)
						for i, f := range files {
							if m, _ := f.(map[string]any); m["content"] == nil {
								t.Errorf("%s: spec.%s.file[%d] has no content, which the provider refuses", e, at, i)
							}
						}
					}
				}
				if e.kind() == "VaultCredential" {
					forEnv := nested(specObj, "forProvider", "auth", "environmentVariable")
					initEnv := nested(specObj, "initProvider", "auth", "environmentVariable")
					forNet, forSet := nested(specObj, "forProvider", "auth", "environmentVariable", "networking").(map[string]any)
					initNet, initSet := nested(specObj, "initProvider", "auth", "environmentVariable", "networking").(map[string]any)
					var problems []string
					switch {
					case forEnv == nil && initEnv == nil:
					case forSet && initSet:
						problems = append(problems, "networking is set in both spec.forProvider and spec.initProvider")
					case forSet:
						problems = append(problems, networkingProblem(forNet))
					case initSet:
						problems = append(problems, networkingProblem(initNet))
					default:
						problems = append(problems, "sets no networking")
					}
					for _, p := range problems {
						if p != "" {
							t.Errorf("%s: auth.environmentVariable %s, which the provider refuses", e, p)
						}
					}
				}
			}
			sort.Strings(kinds)
			if !slices.Equal(kinds, set.kinds) {
				t.Errorf("the set holds managed resource kinds %v, want %v", kinds, set.kinds)
			}
		})
	}
}

// networkingProblem says what the provider refuses in networking n, or "" if
// nothing.
func networkingProblem(n map[string]any) string {
	variants := 0
	for _, v := range []string{"unrestricted", "limited"} {
		if n[v] != nil {
			variants++
		}
	}
	hosts, _ := nested(n, "limited", "allowedHosts").([]any)
	switch {
	case variants != 1:
		return fmt.Sprintf("networking sets %d of unrestricted and limited, not exactly one", variants)
	case n["limited"] != nil && len(hosts) == 0:
		return "networking.limited sets no allowedHosts"
	}
	return ""
}

type ref struct{ field, name, key string }

// secretRefs returns every ...SecretRef under v, at any depth.
func secretRefs(v any, at string) []ref {
	var out []ref
	switch v := v.(type) {
	case map[string]any:
		for k, child := range v {
			if m, ok := child.(map[string]any); ok && strings.HasSuffix(k, "SecretRef") {
				name, _ := m["name"].(string)
				key, _ := m["key"].(string)
				out = append(out, ref{field: at + "." + k, name: name, key: key})
				continue
			}
			out = append(out, secretRefs(child, at+"."+k)...)
		}
	case []any:
		for i, child := range v {
			out = append(out, secretRefs(child, fmt.Sprintf("%s[%d]", at, i))...)
		}
	}
	return out
}

// policyObjectPath is a path into the admitted object in a CEL expression,
// optional selections (.?field) included.
var policyObjectPath = regexp.MustCompile(`\b(?:object|oldObject)((?:\.\??\w+)+)`)

// policyModelRoots are where the policy reads an Agent's parameters, as it
// spells them: forProvider is required, initProvider is selected optionally.
var policyModelRoots = map[string]string{
	"object.spec.forProvider":      "forProvider",
	"object.spec.?initProvider":    "initProvider",
	"oldObject.spec.forProvider":   "forProvider",
	"oldObject.spec.?initProvider": "initProvider",
}

// TestModelPolicyMatchesTheAgentCRD checks the admission policy example
// against the generated Agent CRD: its rule names the Agent's group, a served
// version and its resource; every field path its expressions read is in the
// Agent's schema; and it reads every field of the Agent that names a model,
// from forProvider and initProvider of both the object and the old object.
// The API server does not type-check a policy's variables, and an optional
// selection of a misspelt field is empty at run time rather than an error, so
// a misspelt or missing path would let a model through unchecked: this test
// catches those. It does not evaluate the expressions: how the variables are
// wired into the decision (denied, the validation) is checked only by the e2e,
// which installs the policy and checks what it admits.
func TestModelPolicyMatchesTheAgentCRD(t *testing.T) {
	crds := readCRDs(t)
	var agent *apiextensionsv1.JSONSchemaProps
	var version string
	for gvk, c := range crds {
		if gvk.Group == managedGroup && gvk.Kind == "Agent" {
			agent, version = c.v1, gvk.Version
		}
	}
	if agent == nil {
		t.Fatal("no Agent CRD")
	}
	params := map[string][][]string{}
	for _, at := range []string{"forProvider", "initProvider"} {
		fields, err := modelFields(agent.Properties["spec"].Properties[at], []string{at})
		if err != nil {
			t.Fatal(err)
		}
		for i, f := range fields {
			fields[i] = f[1:]
			// modelRead spells one list level; a deeper model needs it extended.
			if n := slices.Index(f, "[]"); n >= 0 && slices.Contains(f[n+1:], "[]") {
				t.Fatalf("the Agent CRD's model field %s is in nested lists, which this test cannot match",
					strings.Join(f, "."))
			}
		}
		params[at] = fields
		if len(params[at]) == 0 {
			t.Fatalf("the Agent CRD's %s has no model field", at)
		}
	}
	var policies int
	for _, e := range readExamples(t, "policy") {
		if e.kind() != "ValidatingAdmissionPolicy" || e.name() != "managedagents-agent-models" {
			continue
		}
		policies++
		rules, _ := nested(e.obj, "spec", "matchConstraints", "resourceRules").([]any)
		if len(rules) != 1 {
			t.Fatalf("%s: %d resource rules, want 1", e, len(rules))
		}
		r, _ := rules[0].(map[string]any)
		for field, want := range map[string]string{"apiGroups": managedGroup, "apiVersions": version, "resources": "agents"} {
			// A wildcard version would also turn off the API server's
			// type check of the expressions.
			if got, _ := r[field].([]any); !slices.Equal(got, []any{want}) {
				t.Errorf("%s: resource rule %s = %v, want [%s]", e, field, got, want)
			}
		}
		var exprs []string
		vars, _ := nested(e.obj, "spec", "variables").([]any)
		vals, _ := nested(e.obj, "spec", "validations").([]any)
		for _, v := range append(vars, vals...) {
			m, _ := v.(map[string]any)
			for _, k := range []string{"expression", "messageExpression"} {
				if x, ok := m[k].(string); ok {
					exprs = append(exprs, x)
				}
			}
		}
		text := strings.Join(exprs, "\n")
		paths := policyObjectPath.FindAllStringSubmatchIndex(text, -1)
		if len(paths) == 0 {
			t.Fatalf("%s reads no field of the object", e)
		}
		for _, p := range paths {
			segs := strings.Split(strings.TrimPrefix(strings.ReplaceAll(text[p[2]:p[3]], ".?", "."), "."), ".")
			if p[1] < len(text) && text[p[1]] == '(' {
				segs = segs[:len(segs)-1] // the last is a method: .orValue(...)
			}
			if !schemaHas(*agent, segs) {
				t.Errorf("%s reads %s, which the Agent CRD does not have", e, text[p[0]:p[1]])
			}
		}
		// Whitespace is not significant in CEL; compare without it.
		compact := strings.Join(strings.Fields(text), "")
		for root, at := range policyModelRoots {
			for _, f := range params[at] {
				if want := modelRead(root, f); !strings.Contains(compact, want) {
					t.Errorf("%s does not read the model at %s.%s; want it to contain %s", e, root,
						strings.Join(f, "."), want)
				}
			}
		}
	}
	if policies == 0 {
		t.Fatal("no managedagents-agent-models ValidatingAdmissionPolicy under examples/policy")
	}
}

// modelFields returns the paths, from at, of the fields under s that name a
// model: a property named model that is a string, or the id of one that is an
// object. An array's items are the segment "[]". A property named model of any
// other shape is an error, so an upstream schema change fails the test rather
// than leaving a model unread.
func modelFields(s apiextensionsv1.JSONSchemaProps, at []string) ([][]string, error) {
	var out [][]string
	for _, k := range slices.Sorted(maps.Keys(s.Properties)) {
		child := s.Properties[k]
		here := append(slices.Clone(at), k)
		var more [][]string
		var err error
		switch {
		case k == "model" && child.Type == "string":
			more = [][]string{here}
		case k == "model" && child.Type == "object" && child.Properties["id"].Type == "string":
			more = [][]string{append(here, "id")}
		case k == "model":
			return nil, fmt.Errorf("the Agent CRD's %s has type %s in a shape this test does not know (a string, or "+
				"an object with a string id); teach modelFields and the policy to read it", strings.Join(here, "."), child.Type)
		case child.Type == "object":
			more, err = modelFields(child, here)
		case child.Type == "array" && child.Items != nil && child.Items.Schema != nil:
			more, err = modelFields(*child.Items.Schema, append(here, "[]"))
		}
		if err != nil {
			return nil, err
		}
		out = append(out, more...)
	}
	return out, nil
}

// modelRead is how the policy reads the model field f under root, without
// whitespace: each field selected optionally, and the items of a list (at
// most one) as list.orValue([]).filter(a, has(...)).map(a, a.field).
func modelRead(root string, f []string) string {
	i := slices.Index(f, "[]")
	if i < 0 {
		return root + ".?" + strings.Join(f, ".?")
	}
	list, item := f[:i], f[i+1:]
	var has []string
	for j := range item {
		has = append(has, "has(a."+strings.Join(item[:j+1], ".")+")")
	}
	return root + ".?" + strings.Join(list, ".?") + ".orValue([]).filter(a," + strings.Join(has, "&&") +
		").map(a,a." + strings.Join(item, ".") + ")"
}

// schemaHas reports whether the object property path is in s.
func schemaHas(s apiextensionsv1.JSONSchemaProps, path []string) bool {
	for _, p := range path {
		child, ok := s.Properties[p]
		if !ok {
			return false
		}
		s = child
	}
	return true
}

// nested returns the value at path in m, or nil.
func nested(m map[string]any, path ...string) any {
	var v any = m
	for _, p := range path {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[p]
	}
	return v
}

// deepCopyJSON copies a decoded JSON value.
func deepCopyJSON(t *testing.T, v map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
