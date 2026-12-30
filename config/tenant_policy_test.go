// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config_test

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/ext"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	kjson "k8s.io/apimachinery/pkg/runtime/serializer/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/yaml"
)

const tenantPolicyFile = "tenant-providerconfig.yaml"

func readTenantPolicy(t *testing.T) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
	t.Helper()
	path := filepath.Join("..", "examples", "policy", tenantPolicyFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	strict := kjson.NewSerializerWithOptions(kjson.DefaultMetaFactory, clientgoscheme.Scheme, clientgoscheme.Scheme,
		kjson.SerializerOptions{Yaml: true, Strict: true})

	var policy *admissionregistrationv1.ValidatingAdmissionPolicy
	var binding *admissionregistrationv1.ValidatingAdmissionPolicyBinding
	r := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(b)))
	for {
		doc, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		obj, _, err := strict.Decode(doc, nil, nil)
		if err != nil {
			t.Fatalf("%s: strict decode failed: %v", path, err)
		}
		switch v := obj.(type) {
		case *admissionregistrationv1.ValidatingAdmissionPolicy:
			if policy != nil {
				t.Fatalf("%s holds more than one ValidatingAdmissionPolicy", path)
			}
			policy = v
		case *admissionregistrationv1.ValidatingAdmissionPolicyBinding:
			if binding != nil {
				t.Fatalf("%s holds more than one ValidatingAdmissionPolicyBinding", path)
			}
			binding = v
		default:
			t.Fatalf("%s holds unexpected object type %T", path, obj)
		}
	}
	if policy == nil || binding == nil {
		t.Fatalf("%s must hold one ValidatingAdmissionPolicy and one ValidatingAdmissionPolicyBinding", path)
	}
	return policy, binding
}

// TestTenantProviderConfigPolicyStructure verifies the policy and binding YAML
// structure, its namespace selector against examples/policy/namespace.yaml,
// and that every managed resource CRD has spec.providerConfigRef.kind.
func TestTenantProviderConfigPolicyStructure(t *testing.T) {
	policy, binding := readTenantPolicy(t)

	const wantName = "managedagents-tenant-providerconfig"
	if policy.Name != wantName {
		t.Errorf("policy metadata.name = %q, want %q", policy.Name, wantName)
	}
	if binding.Name != wantName {
		t.Errorf("binding metadata.name = %q, want %q", binding.Name, wantName)
	}
	if binding.Spec.PolicyName != policy.Name {
		t.Errorf("binding spec.policyName = %q, want %q", binding.Spec.PolicyName, policy.Name)
	}
	if policy.Spec.FailurePolicy == nil || *policy.Spec.FailurePolicy != admissionregistrationv1.Fail {
		t.Errorf("policy spec.failurePolicy = %v, want Fail", policy.Spec.FailurePolicy)
	}
	if policy.Spec.MatchConstraints == nil {
		t.Fatal("policy spec.matchConstraints is nil")
	}
	if policy.Spec.MatchConstraints.MatchPolicy == nil || *policy.Spec.MatchConstraints.MatchPolicy != admissionregistrationv1.Equivalent {
		t.Errorf("policy spec.matchConstraints.matchPolicy = %v, want Equivalent", policy.Spec.MatchConstraints.MatchPolicy)
	}
	rules := policy.Spec.MatchConstraints.ResourceRules
	if len(rules) != 1 {
		t.Fatalf("policy has %d resourceRules, want 1", len(rules))
	}
	rule := rules[0]
	if !slices.Equal(rule.APIGroups, []string{managedGroup}) {
		t.Errorf("resourceRule apiGroups = %v, want [%s]", rule.APIGroups, managedGroup)
	}
	if !slices.Equal(rule.APIVersions, []string{"v1alpha1"}) {
		t.Errorf("resourceRule apiVersions = %v, want [v1alpha1]", rule.APIVersions)
	}
	wantOps := []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update}
	if !slices.Equal(rule.Operations, wantOps) {
		t.Errorf("resourceRule operations = %v, want %v", rule.Operations, wantOps)
	}
	if !slices.Equal(rule.Resources, []string{"*"}) {
		t.Errorf("resourceRule resources = %v, want [*]", rule.Resources)
	}
	if !slices.Equal(binding.Spec.ValidationActions, []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}) {
		t.Errorf("binding spec.validationActions = %v, want [Deny]", binding.Spec.ValidationActions)
	}
	if binding.Spec.MatchResources == nil || binding.Spec.MatchResources.NamespaceSelector == nil ||
		len(binding.Spec.MatchResources.NamespaceSelector.MatchLabels) == 0 {
		t.Fatal("binding must set spec.matchResources.namespaceSelector.matchLabels")
	}

	// Verify examples/policy/namespace.yaml carries every label selected by the binding.
	nsBytes, err := os.ReadFile(filepath.Join("..", "examples", "policy", "namespace.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var ns corev1.Namespace
	if err := yaml.Unmarshal(nsBytes, &ns); err != nil {
		t.Fatal(err)
	}
	for k, want := range binding.Spec.MatchResources.NamespaceSelector.MatchLabels {
		if got := ns.Labels[k]; got != want {
			t.Errorf("examples/policy/namespace.yaml label %q = %q, want %q to match binding namespaceSelector", k, got, want)
		}
	}

	// Verify every managed resource CRD in package/crds has spec.providerConfigRef.kind.
	crds := readCRDs(t)
	checked := 0
	for gvk, c := range crds {
		if gvk.Group != managedGroup {
			continue
		}
		checked++
		if !schemaHas(*c.v1, []string{"spec", "providerConfigRef", "kind"}) {
			t.Errorf("CRD %s does not define spec.providerConfigRef.kind", gvk)
		}
	}
	if checked == 0 {
		t.Fatalf("no CRDs found for managed group %q", managedGroup)
	}
}

type compiledPolicy struct {
	variables   []compiledVariable
	validations []compiledValidation
}

type compiledVariable struct {
	name string
	prg  cel.Program
}

type compiledValidation struct {
	prg    cel.Program
	msgPrg cel.Program
	reason *string
}

func compileValidatingPolicy(t *testing.T, policy *admissionregistrationv1.ValidatingAdmissionPolicy) *compiledPolicy {
	t.Helper()
	env, err := cel.NewEnv(
		cel.OptionalTypes(),
		ext.Strings(),
		cel.Variable("object", cel.DynType),
		cel.Variable("oldObject", cel.DynType),
		cel.Variable("namespaceObject", cel.DynType),
		cel.Variable("variables", cel.MapType(cel.StringType, cel.DynType)),
	)
	if err != nil {
		t.Fatalf("cel.NewEnv: %v", err)
	}
	compile := func(label, expr string) cel.Program {
		t.Helper()
		ast, iss := env.Compile(expr)
		if iss.Err() != nil {
			t.Fatalf("compiling %s (%q): %v", label, expr, iss.Err())
		}
		prg, err := env.Program(ast)
		if err != nil {
			t.Fatalf("building program for %s: %v", label, err)
		}
		return prg
	}

	out := &compiledPolicy{}
	for _, v := range policy.Spec.Variables {
		out.variables = append(out.variables, compiledVariable{
			name: v.Name,
			prg:  compile("variable "+v.Name, v.Expression),
		})
	}
	if len(policy.Spec.Validations) == 0 {
		t.Fatal("policy has no validations")
	}
	for _, val := range policy.Spec.Validations {
		cv := compiledValidation{
			prg: compile("validation", val.Expression),
		}
		if val.MessageExpression != "" {
			cv.msgPrg = compile("messageExpression", val.MessageExpression)
		}
		if val.Reason != nil {
			r := string(*val.Reason)
			cv.reason = &r
		}
		out.validations = append(out.validations, cv)
	}
	return out
}

func (p *compiledPolicy) eval(t *testing.T, object, oldObject, namespaceObject map[string]any) (bool, string) {
	t.Helper()
	vars := map[string]any{}
	var oldObj any
	if oldObject != nil {
		oldObj = oldObject
	}
	activation := map[string]any{
		"object":          object,
		"oldObject":       oldObj,
		"namespaceObject": namespaceObject,
		"variables":       vars,
	}
	for _, v := range p.variables {
		val, _, err := v.prg.Eval(activation)
		if err != nil {
			t.Fatalf("evaluating variable %s: %v", v.name, err)
		}
		vars[v.name] = val.Value()
	}
	for _, val := range p.validations {
		res, _, err := val.prg.Eval(activation)
		if err != nil {
			t.Fatalf("evaluating validation: %v", err)
		}
		allowed, ok := res.Value().(bool)
		if !ok {
			t.Fatalf("validation returned %T, want bool", res.Value())
		}
		if !allowed {
			var msg string
			if val.msgPrg != nil {
				m, _, err := val.msgPrg.Eval(activation)
				if err != nil {
					t.Fatalf("evaluating messageExpression: %v", err)
				}
				msg, _ = m.Value().(string)
			}
			return false, msg
		}
	}
	return true, ""
}

// TestTenantProviderConfigPolicyCEL compiles and evaluates the CEL expressions
// in examples/policy/tenant-providerconfig.yaml against representative managed
// resource objects.
func TestTenantProviderConfigPolicyCEL(t *testing.T) {
	policy, _ := readTenantPolicy(t)
	compiled := compileValidatingPolicy(t, policy)

	if len(policy.Spec.Validations) != 1 {
		t.Fatalf("got %d validations, want 1", len(policy.Spec.Validations))
	}
	if policy.Spec.Validations[0].Reason == nil || string(*policy.Spec.Validations[0].Reason) != "Forbidden" {
		t.Errorf("validation reason = %v, want Forbidden", policy.Spec.Validations[0].Reason)
	}

	nsObj := map[string]any{
		"metadata": map[string]any{
			"name": "team-agents",
			"labels": map[string]any{
				"managedagents.agentkourier.dev/bound-providerconfig": "true",
			},
		},
	}

	mr := func(kind string, pcRef any, hasRef bool, deletionTimestamp any) map[string]any {
		meta := map[string]any{
			"name":      "sample",
			"namespace": "team-agents",
		}
		if deletionTimestamp != nil {
			meta["deletionTimestamp"] = deletionTimestamp
		}
		spec := map[string]any{
			"forProvider": map[string]any{},
		}
		if hasRef {
			spec["providerConfigRef"] = pcRef
		}
		return map[string]any{
			"apiVersion": managedGroup + "/v1alpha1",
			"kind":       kind,
			"metadata":   meta,
			"spec":       spec,
		}
	}

	cases := []struct {
		name        string
		object      map[string]any
		oldObject   map[string]any
		wantAllowed bool
		wantMsgSub  []string
	}{
		{
			name: "create-explicit-providerconfig",
			object: mr("Agent", map[string]any{
				"kind": "ProviderConfig",
				"name": "team-a",
			}, true, nil),
			wantAllowed: true,
		},
		{
			name: "create-vault-explicit-providerconfig",
			object: mr("Vault", map[string]any{
				"kind": "ProviderConfig",
				"name": "default",
			}, true, nil),
			wantAllowed: true,
		},
		{
			name:        "create-omitted-providerconfigref",
			object:      mr("Vault", nil, false, nil),
			wantAllowed: false,
			wantMsgSub:  []string{"Vault", "team-agents", "ProviderConfig", "unset"},
		},
		{
			name:        "create-null-providerconfigref",
			object:      mr("Environment", nil, true, nil),
			wantAllowed: false,
			wantMsgSub:  []string{"Environment", "team-agents", "ProviderConfig", "unset"},
		},
		{
			name: "create-clusterproviderconfig",
			object: mr("Agent", map[string]any{
				"kind": "ClusterProviderConfig",
				"name": "default",
			}, true, nil),
			wantAllowed: false,
			wantMsgSub:  []string{"Agent", "team-agents", "ProviderConfig", "ClusterProviderConfig"},
		},
		{
			name: "create-missing-kind",
			object: mr("Skill", map[string]any{
				"name": "default",
			}, true, nil),
			wantAllowed: false,
			wantMsgSub:  []string{"Skill", "unset"},
		},
		{
			name: "create-empty-kind",
			object: mr("MemoryStore", map[string]any{
				"kind": "",
				"name": "default",
			}, true, nil),
			wantAllowed: false,
			wantMsgSub:  []string{"MemoryStore", "unset"},
		},
		{
			name: "update-to-clusterproviderconfig-rejected",
			object: mr("Agent", map[string]any{
				"kind": "ClusterProviderConfig",
				"name": "default",
			}, true, nil),
			oldObject: mr("Agent", map[string]any{
				"kind": "ProviderConfig",
				"name": "team-a",
			}, true, nil),
			wantAllowed: false,
			wantMsgSub:  []string{"ClusterProviderConfig"},
		},
		{
			name: "update-migrating-to-providerconfig-allowed",
			object: mr("Agent", map[string]any{
				"kind": "ProviderConfig",
				"name": "team-a",
			}, true, nil),
			oldObject: mr("Agent", map[string]any{
				"kind": "ClusterProviderConfig",
				"name": "default",
			}, true, nil),
			wantAllowed: true,
		},
		{
			name: "update-finalizer-removal-while-deleting-allowed",
			object: mr("VaultCredential", map[string]any{
				"kind": "ClusterProviderConfig",
				"name": "default",
			}, true, "2026-12-10T00:00:00Z"),
			oldObject: mr("VaultCredential", map[string]any{
				"kind": "ClusterProviderConfig",
				"name": "default",
			}, true, "2026-12-10T00:00:00Z"),
			wantAllowed: true,
		},
		{
			name: "update-kind-change-while-deleting-rejected",
			object: mr("VaultCredential", map[string]any{
				"kind": "ClusterProviderConfig",
				"name": "default",
			}, true, "2026-12-10T00:00:00Z"),
			oldObject: mr("VaultCredential", map[string]any{
				"kind": "ProviderConfig",
				"name": "team-a",
			}, true, "2026-12-10T00:00:00Z"),
			wantAllowed: false,
			wantMsgSub:  []string{"ClusterProviderConfig"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allowed, msg := compiled.eval(t, tc.object, tc.oldObject, nsObj)
			if allowed != tc.wantAllowed {
				t.Fatalf("allowed = %v (msg=%q), want %v", allowed, msg, tc.wantAllowed)
			}
			for _, sub := range tc.wantMsgSub {
				if !strings.Contains(msg, sub) {
					t.Errorf("denial message %q does not contain %q", msg, sub)
				}
			}
		})
	}
}
