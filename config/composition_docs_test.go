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
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	xpapiextv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	xpapiextv2 "github.com/crossplane/crossplane/apis/v2/apiextensions/v2"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kjson "k8s.io/apimachinery/pkg/runtime/serializer/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/kube-openapi/pkg/validation/spec"
	"k8s.io/kube-openapi/pkg/validation/strfmt"
	"k8s.io/kube-openapi/pkg/validation/validate"
	"sigs.k8s.io/yaml"
)

// ptResources models the subset of pt.fn.crossplane.io/v1beta1 Resources input
// used by docs/composition/composition.yaml. Strict decoding catches typos in
// patch definitions.
type ptResources struct {
	APIVersion string       `json:"apiVersion"`
	Kind       string       `json:"kind"`
	Resources  []ptResource `json:"resources"`
}

type ptResource struct {
	Name    string         `json:"name"`
	Base    map[string]any `json:"base"`
	Patches []ptPatch      `json:"patches"`
}

type ptPatch struct {
	Type          string        `json:"type"`
	FromFieldPath string        `json:"fromFieldPath"`
	ToFieldPath   string        `json:"toFieldPath"`
	Transforms    []ptTransform `json:"transforms,omitempty"`
}

type ptTransform struct {
	Type   string             `json:"type"`
	String *ptStringTransform `json:"string,omitempty"`
}

type ptStringTransform struct {
	Type string `json:"type"`
	Fmt  string `json:"fmt,omitempty"`
}

func crossplaneStrictSerializer(t *testing.T) *kjson.Serializer {
	t.Helper()
	sc := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(sc); err != nil {
		t.Fatal(err)
	}
	if err := xpapiextv1.AddToScheme(sc); err != nil {
		t.Fatal(err)
	}
	if err := xpapiextv2.AddToScheme(sc); err != nil {
		t.Fatal(err)
	}
	return kjson.NewSerializerWithOptions(kjson.DefaultMetaFactory, sc, sc, kjson.SerializerOptions{
		Yaml:   true,
		Strict: true,
	})
}

func readYAMLDocs(t *testing.T, path string) [][]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var docs [][]byte
	r := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(b)))
	for {
		doc, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var check map[string]any
		if err := yaml.Unmarshal(doc, &check); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if check == nil {
			t.Fatalf("%s contains an empty YAML document", path)
		}
		docs = append(docs, doc)
	}
	if len(docs) == 0 {
		t.Fatalf("%s contains no YAML documents", path)
	}
	return docs
}

// TestCompositionDocsValidateAgainstCRDs verifies docs/composition/{xrd,composition,xr}.yaml
// against the Crossplane v2 API types, the XRD's own OpenAPI schema, every
// composed managed resource's CRD schema and validation rules in package/crds,
// and the namespace model-bounding policy in examples/policy/namespace.yaml.
func TestCompositionDocsValidateAgainstCRDs(t *testing.T) {
	dir := filepath.Join("..", "docs", "composition")
	strict := crossplaneStrictSerializer(t)
	crds := readCRDs(t)

	// 1. Decode and validate the Crossplane v2 XRD.
	xrdDocs := readYAMLDocs(t, filepath.Join(dir, "xrd.yaml"))
	if len(xrdDocs) != 1 {
		t.Fatalf("xrd.yaml has %d documents, want 1", len(xrdDocs))
	}
	rawXRD, gvk, err := strict.Decode(xrdDocs[0], nil, nil)
	if err != nil {
		t.Fatalf("strictly decoding xrd.yaml: %v", err)
	}
	xrd, ok := rawXRD.(*xpapiextv2.CompositeResourceDefinition)
	if !ok {
		t.Fatalf("xrd.yaml decoded as %T (%v), want *apiextensions/v2.CompositeResourceDefinition", rawXRD, gvk)
	}
	wantXRDName := xrd.Spec.Names.Plural + "." + xrd.Spec.Group
	if xrd.Name != wantXRDName {
		t.Errorf("xrd metadata.name = %q, want %q", xrd.Name, wantXRDName)
	}
	if xrd.Spec.Scope != xpapiextv2.CompositeResourceScopeNamespaced {
		t.Errorf("xrd spec.scope = %q, want %q", xrd.Spec.Scope, xpapiextv2.CompositeResourceScopeNamespaced)
	}
	var rawXRDMap map[string]any
	if err := yaml.Unmarshal(xrdDocs[0], &rawXRDMap); err != nil {
		t.Fatalf("unmarshaling xrd.yaml map: %v", err)
	}
	if nested(rawXRDMap, "spec", "claimNames") != nil {
		t.Errorf("xrd sets claimNames, which apiextensions.crossplane.io/v2 forbids")
	}
	if nested(rawXRDMap, "spec", "connectionSecretKeys") != nil {
		t.Errorf("xrd sets connectionSecretKeys, which apiextensions.crossplane.io/v2 forbids")
	}
	if xrd.Spec.DefaultCompositionRef == nil || xrd.Spec.DefaultCompositionRef.Name == "" {
		t.Fatal("xrd spec.defaultCompositionRef.name must be set")
	}

	var refVersion *xpapiextv2.CompositeResourceDefinitionVersion
	for i := range xrd.Spec.Versions {
		v := &xrd.Spec.Versions[i]
		if v.Referenceable {
			if refVersion != nil {
				t.Fatalf("xrd has multiple referenceable versions")
			}
			if !v.Served {
				t.Errorf("xrd referenceable version %q must also be served", v.Name)
			}
			refVersion = v
		}
	}
	if refVersion == nil || refVersion.Schema == nil {
		t.Fatal("xrd must have one referenceable version with a schema")
	}

	var xrSchema apiextensionsv1.JSONSchemaProps
	if err := json.Unmarshal(refVersion.Schema.OpenAPIV3Schema.Raw, &xrSchema); err != nil {
		t.Fatalf("unmarshaling xrd openAPIV3Schema: %v", err)
	}
	// Crossplane injects apiVersion, kind, and metadata onto every XR CRD.
	xrFullSchema := xrSchema.DeepCopy()
	if xrFullSchema.Properties == nil {
		xrFullSchema.Properties = map[string]apiextensionsv1.JSONSchemaProps{}
	}
	xrFullSchema.Properties["apiVersion"] = apiextensionsv1.JSONSchemaProps{Type: "string"}
	xrFullSchema.Properties["kind"] = apiextensionsv1.JSONSchemaProps{Type: "string"}
	xrFullSchema.Properties["metadata"] = apiextensionsv1.JSONSchemaProps{Type: "object"}

	xrCompiled := compileSchema(t, "xrd.yaml", xrFullSchema)

	for _, col := range refVersion.AdditionalPrinterColumns {
		p := strings.TrimPrefix(col.JSONPath, ".")
		if !schemaHasPath(*xrFullSchema, p) {
			t.Errorf("xrd additionalPrinterColumns %q references %q, which is not in XRD schema", col.Name, col.JSONPath)
		}
	}

	// 2. Decode and validate the Crossplane v2 pipeline Composition.
	compDocs := readYAMLDocs(t, filepath.Join(dir, "composition.yaml"))
	if len(compDocs) != 1 {
		t.Fatalf("composition.yaml has %d documents, want 1", len(compDocs))
	}
	rawComp, compGVK, err := strict.Decode(compDocs[0], nil, nil)
	if err != nil {
		t.Fatalf("strictly decoding composition.yaml: %v", err)
	}
	comp, ok := rawComp.(*xpapiextv1.Composition)
	if !ok {
		t.Fatalf("composition.yaml decoded as %T (%v), want *apiextensions/v1.Composition", rawComp, compGVK)
	}
	if comp.Name != xrd.Spec.DefaultCompositionRef.Name {
		t.Errorf("composition name = %q, want xrd defaultCompositionRef %q", comp.Name, xrd.Spec.DefaultCompositionRef.Name)
	}
	xrGVK := xrd.GetCompositeGroupVersionKind()
	if comp.Spec.CompositeTypeRef.APIVersion != xrGVK.GroupVersion().String() || comp.Spec.CompositeTypeRef.Kind != xrGVK.Kind {
		t.Errorf("composition compositeTypeRef = %+v, want %s %s", comp.Spec.CompositeTypeRef, xrGVK.GroupVersion(), xrGVK.Kind)
	}
	if comp.Spec.Mode != xpapiextv1.CompositionModePipeline {
		t.Errorf("composition mode = %q, want %q", comp.Spec.Mode, xpapiextv1.CompositionModePipeline)
	}
	if len(comp.Spec.Pipeline) == 0 {
		t.Fatal("composition spec.pipeline must not be empty")
	}

	var pt ptResources
	step := comp.Spec.Pipeline[0]
	if step.Input == nil {
		t.Fatal("composition pipeline[0].input is nil")
	}
	dec := json.NewDecoder(bytes.NewReader(step.Input.Raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&pt); err != nil {
		t.Fatalf("decoding pipeline[0].input as pt.fn.crossplane.io/v1beta1 Resources: %v", err)
	}
	if pt.APIVersion != "pt.fn.crossplane.io/v1beta1" || pt.Kind != "Resources" {
		t.Errorf("pipeline[0].input is %s %s, want pt.fn.crossplane.io/v1beta1 Resources", pt.APIVersion, pt.Kind)
	}

	// 3. Decode and validate docs/composition/xr.yaml (Secret + XR).
	xrDocs := readYAMLDocs(t, filepath.Join(dir, "xr.yaml"))
	secretKeys := map[string][]string{}
	var xrObj map[string]any
	for _, doc := range xrDocs {
		var obj map[string]any
		if err := yaml.Unmarshal(doc, &obj); err != nil {
			t.Fatalf("unmarshaling xr.yaml: %v", err)
		}
		docGVK := schema.FromAPIVersionAndKind(asString(obj["apiVersion"]), asString(obj["kind"]))
		switch {
		case docGVK == xrGVK:
			if xrObj != nil {
				t.Fatal("xr.yaml contains multiple ManagedAgentWorkspace objects")
			}
			xrObj = obj
			validateAgainstSchema(t, "xr.yaml", xrCompiled, xrObj)
		case docGVK.Group == "" && docGVK.Kind == "Secret":
			if _, _, err := strict.Decode(doc, nil, nil); err != nil {
				t.Fatalf("strictly decoding Secret in xr.yaml: %v", err)
			}
			id := asString(nested(obj, "metadata", "namespace")) + "/" + asString(nested(obj, "metadata", "name"))
			for _, field := range []string{"data", "stringData"} {
				if m, ok := obj[field].(map[string]any); ok {
					for k := range m {
						secretKeys[id] = append(secretKeys[id], k)
					}
				}
			}
		default:
			t.Fatalf("unexpected object %v in xr.yaml", docGVK)
		}
	}
	if xrObj == nil {
		t.Fatal("xr.yaml has no ManagedAgentWorkspace object")
	}
	xrNS := asString(nested(xrObj, "metadata", "namespace"))
	if xrNS == "" {
		t.Fatal("ManagedAgentWorkspace in xr.yaml must set metadata.namespace")
	}

	// 4. Simulate the composition pipeline on xrObj and validate every rendered MR.
	var composedKinds []string
	var renderedAgent map[string]any
	for _, res := range pt.Resources {
		t.Run(res.Name, func(t *testing.T) {
			rendered := deepCopyJSON(t, res.Base)
			// Crossplane v2 places composed namespaced resources in the XR's namespace.
			meta, _ := rendered["metadata"].(map[string]any)
			if meta == nil {
				meta = map[string]any{}
				rendered["metadata"] = meta
			}
			meta["namespace"] = xrNS
			if asString(meta["name"]) == "" {
				meta["name"] = asString(nested(xrObj, "metadata", "name")) + "-" + res.Name
			}

			mrGVK := schema.FromAPIVersionAndKind(asString(rendered["apiVersion"]), asString(rendered["kind"]))
			crd, ok := crds[mrGVK]
			if !ok {
				t.Fatalf("composed resource %q has unknown GVK %v", res.Name, mrGVK)
			}
			composedKinds = append(composedKinds, mrGVK.Kind)

			for _, p := range res.Patches {
				switch p.Type {
				case "FromCompositeFieldPath":
					val, found := getFieldPath(xrObj, p.FromFieldPath)
					if !found {
						t.Errorf("patch %s -> %s: source path missing on XR", p.FromFieldPath, p.ToFieldPath)
						continue
					}
					val, err := applyTransforms(val, p.Transforms)
					if err != nil {
						t.Errorf("patch %s -> %s: %v", p.FromFieldPath, p.ToFieldPath, err)
						continue
					}
					if err := setFieldPath(rendered, p.ToFieldPath, val); err != nil {
						t.Errorf("patch %s -> %s: %v", p.FromFieldPath, p.ToFieldPath, err)
					}
				case "ToCompositeFieldPath":
					if !schemaHasPath(*crd.v1, p.FromFieldPath) {
						t.Errorf("ToCompositeFieldPath source %q is not in %s CRD schema", p.FromFieldPath, mrGVK.Kind)
					}
					if !schemaHasPath(*xrFullSchema, p.ToFieldPath) {
						t.Errorf("ToCompositeFieldPath target %q is not in XRD schema", p.ToFieldPath)
					}
				default:
					t.Errorf("unsupported patch type %q", p.Type)
				}
			}

			validateAgainstSchema(t, res.Name, crd, rendered)
			for _, err := range ruleErrors(crd.v1, rendered) {
				t.Error(err)
			}

			// Verify tenant isolation: every composed MR uses a namespaced ProviderConfig.
			if kind := asString(nested(rendered, "spec", "providerConfigRef", "kind")); kind != "ProviderConfig" {
				t.Errorf("spec.providerConfigRef.kind = %q, want ProviderConfig", kind)
			}
			if name := asString(nested(rendered, "spec", "providerConfigRef", "name")); name == "" {
				t.Errorf("spec.providerConfigRef.name is empty")
			}

			// Verify every *SecretRef points to a Secret and key defined in xr.yaml.
			specObj, _ := rendered["spec"].(map[string]any)
			for _, ref := range secretRefs(specObj, "spec") {
				keys, ok := secretKeys[xrNS+"/"+ref.name]
				switch {
				case !ok:
					t.Errorf("%s names Secret %s/%s, which xr.yaml does not define", ref.field, xrNS, ref.name)
				case !slices.Contains(keys, ref.key):
					t.Errorf("%s names key %q of Secret %s/%s, which has keys %v", ref.field, ref.key, xrNS, ref.name, keys)
				}
			}

			// Resource-specific invariants matching provider preflight and runtime behavior.
			switch mrGVK.Kind {
			case "Environment":
				hosts, _ := nested(rendered, "spec", "forProvider", "config", "cloud", "networking", "limited", "allowedHosts").([]any)
				if len(hosts) == 0 {
					t.Errorf("Environment must set at least one allowed host")
				}
			case "VaultCredential":
				if match, _ := nested(rendered, "spec", "forProvider", "vaultIdSelector", "matchControllerRef").(bool); !match {
					t.Errorf("VaultCredential must bind to the composed Vault via vaultIdSelector.matchControllerRef: true")
				}
			case "Agent":
				renderedAgent = rendered
				serverNameVal, _ := getFieldPath(rendered, "spec.forProvider.mcpServers[0].url.name")
				toolServerVal, _ := getFieldPath(rendered, "spec.forProvider.tools[1].mcpToolset.mcpServerName")
				serverName := asString(serverNameVal)
				toolServer := asString(toolServerVal)
				if serverName == "" || serverName != toolServer {
					t.Errorf("Agent mcpServers[0].url.name = %q, tools[1].mcpToolset.mcpServerName = %q; must match and be non-empty", serverName, toolServer)
				}
			}
		})
	}

	sort.Strings(composedKinds)
	wantKinds := []string{"Agent", "Environment", "Vault", "VaultCredential"}
	if !slices.Equal(composedKinds, wantKinds) {
		t.Errorf("composition composes kinds %v, want %v", composedKinds, wantKinds)
	}

	// 5. Verify the composed Agent's model is admitted by examples/policy/namespace.yaml.
	nsDocs := readYAMLDocs(t, filepath.Join("..", "examples", "policy", "namespace.yaml"))
	var policyNS map[string]any
	if err := yaml.Unmarshal(nsDocs[0], &policyNS); err != nil {
		t.Fatal(err)
	}
	if wantNS := asString(nested(policyNS, "metadata", "name")); xrNS != wantNS {
		t.Errorf("xr.yaml namespace = %q, want %q from examples/policy/namespace.yaml", xrNS, wantNS)
	}
	allowedRaw := asString(nested(policyNS, "metadata", "annotations", "managedagents.agentkourier.dev/allowed-models"))
	var allowedModels []string
	for m := range strings.SplitSeq(allowedRaw, ",") {
		if trimmed := strings.TrimSpace(m); trimmed != "" {
			allowedModels = append(allowedModels, trimmed)
		}
	}
	agentModel := asString(nested(renderedAgent, "spec", "forProvider", "model", "id"))
	if !slices.Contains(allowedModels, agentModel) {
		t.Errorf("composed Agent model %q is not in examples/policy/namespace.yaml allowed-models %v", agentModel, allowedModels)
	}
}

func compileSchema(t *testing.T, name string, s *apiextensionsv1.JSONSchemaProps) crdSchema {
	t.Helper()
	var internal apiextensions.JSONSchemaProps
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(s, &internal, nil); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	structural, err := structuralschema.NewStructural(&internal)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	j, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	openAPI := &spec.Schema{}
	if err := json.Unmarshal(j, openAPI); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return crdSchema{v1: s, openAPI: openAPI, structural: structural}
}

func validateAgainstSchema(t *testing.T, label string, s crdSchema, obj map[string]any) {
	t.Helper()
	if res := validate.NewSchemaValidator(s.openAPI, nil, "", strfmt.Default).Validate(obj); !res.IsValid() {
		for _, err := range res.Errors {
			t.Errorf("%s schema: %v", label, err)
		}
	}
	cp := deepCopyJSON(t, obj)
	if unknown := pruning.PruneWithOptions(cp, s.structural, true,
		structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true}); len(unknown) > 0 {
		t.Errorf("%s has fields not in schema: %v", label, unknown)
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

type pathStep struct {
	key   string
	index int // -1 for map key
}

func parseFieldPath(p string) ([]pathStep, error) {
	var steps []pathStep
	for seg := range strings.SplitSeq(p, ".") {
		if seg == "" {
			return nil, fmt.Errorf("empty segment in path %q", p)
		}
		if idx := strings.IndexByte(seg, '['); idx >= 0 {
			if !strings.HasSuffix(seg, "]") {
				return nil, fmt.Errorf("malformed index in %q", p)
			}
			key := seg[:idx]
			if key != "" {
				steps = append(steps, pathStep{key: key, index: -1})
			}
			n, err := strconv.Atoi(seg[idx+1 : len(seg)-1])
			if err != nil || n < 0 {
				return nil, fmt.Errorf("invalid array index in %q", p)
			}
			steps = append(steps, pathStep{index: n})
			continue
		}
		steps = append(steps, pathStep{key: seg, index: -1})
	}
	return steps, nil
}

func getFieldPath(obj map[string]any, p string) (any, bool) {
	steps, err := parseFieldPath(p)
	if err != nil {
		return nil, false
	}
	var cur any = obj
	for _, st := range steps {
		if st.index >= 0 {
			arr, ok := cur.([]any)
			if !ok || st.index >= len(arr) {
				return nil, false
			}
			cur = arr[st.index]
			continue
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		v, ok := m[st.key]
		if !ok {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

func setFieldPath(obj map[string]any, p string, val any) error {
	steps, err := parseFieldPath(p)
	if err != nil {
		return err
	}
	var cur any = obj
	for i, st := range steps {
		last := i == len(steps)-1
		if st.index >= 0 {
			arr, ok := cur.([]any)
			if !ok || st.index >= len(arr) {
				return fmt.Errorf("cannot index [%d] at %q", st.index, p)
			}
			if last {
				arr[st.index] = val
				return nil
			}
			cur = arr[st.index]
			continue
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return fmt.Errorf("expected map before %q in %q", st.key, p)
		}
		if last {
			m[st.key] = val
			return nil
		}
		next, ok := m[st.key]
		if !ok {
			next = map[string]any{}
			m[st.key] = next
		}
		cur = next
	}
	return nil
}

func applyTransforms(val any, transforms []ptTransform) (any, error) {
	for _, tr := range transforms {
		switch tr.Type {
		case "string":
			if tr.String == nil || tr.String.Type != "Format" {
				return nil, fmt.Errorf("unsupported string transform %+v", tr.String)
			}
			val = fmt.Sprintf(tr.String.Fmt, val)
		default:
			return nil, fmt.Errorf("unsupported transform type %q", tr.Type)
		}
	}
	return val, nil
}

func schemaHasPath(s apiextensionsv1.JSONSchemaProps, p string) bool {
	steps, err := parseFieldPath(p)
	if err != nil {
		return false
	}
	cur := s
	for _, st := range steps {
		if st.index >= 0 {
			if cur.Items == nil || cur.Items.Schema == nil {
				return false
			}
			cur = *cur.Items.Schema
			continue
		}
		child, ok := cur.Properties[st.key]
		if !ok {
			return false
		}
		cur = child
	}
	return true
}
