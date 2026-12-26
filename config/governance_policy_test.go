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

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kjson "k8s.io/apimachinery/pkg/runtime/serializer/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/yaml"
)

const governancePolicyFile = "agent-governance.yaml"

func readGovernancePolicy(t *testing.T) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
	t.Helper()
	path := filepath.Join("..", "examples", "policy", governancePolicyFile)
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

// TestAgentGovernancePolicyStructure verifies the policy and binding YAML
// structure, its namespace selector against examples/policy/namespace.yaml,
// and that every object field path referenced in its CEL expressions exists
// on the generated Agent CRD.
func TestAgentGovernancePolicyStructure(t *testing.T) {
	policy, binding := readGovernancePolicy(t)

	const wantName = "managedagents-agent-governance"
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
	if !slices.Equal(rule.Resources, []string{"agents"}) {
		t.Errorf("resourceRule resources = %v, want [agents]", rule.Resources)
	}
	if !slices.Equal(binding.Spec.ValidationActions, []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}) {
		t.Errorf("binding spec.validationActions = %v, want [Deny]", binding.Spec.ValidationActions)
	}
	if binding.Spec.MatchResources == nil || binding.Spec.MatchResources.NamespaceSelector == nil ||
		binding.Spec.MatchResources.NamespaceSelector.MatchLabels["managedagents.agentkourier.dev/bound-governance"] != "true" {
		t.Fatalf("binding must select namespaces labelled managedagents.agentkourier.dev/bound-governance: \"true\"")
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

	// Verify every object/oldObject field path in the CEL expressions exists on the Agent CRD.
	crds := readCRDs(t)
	var agent *apiextensionsv1.JSONSchemaProps
	for gvk, c := range crds {
		if gvk.Group == managedGroup && gvk.Kind == "Agent" {
			agent = c.v1
		}
	}
	if agent == nil {
		t.Fatal("no Agent CRD")
	}
	var exprs []string
	for _, v := range policy.Spec.Variables {
		exprs = append(exprs, v.Expression)
	}
	for _, val := range policy.Spec.Validations {
		exprs = append(exprs, val.Expression, val.MessageExpression)
	}
	text := strings.Join(exprs, "\n")
	paths := policyObjectPath.FindAllStringSubmatchIndex(text, -1)
	if len(paths) == 0 {
		t.Fatal("policy reads no field of object or oldObject")
	}
	for _, p := range paths {
		segs := strings.Split(strings.TrimPrefix(strings.ReplaceAll(text[p[2]:p[3]], ".?", "."), "."), ".")
		if p[1] < len(text) && text[p[1]] == '(' {
			segs = segs[:len(segs)-1] // trailing CEL method such as .hasValue() or .orValue()
		}
		if !schemaHas(*agent, segs) {
			t.Errorf("policy reads %s, which the Agent CRD does not have", text[p[0]:p[1]])
		}
	}
}

// TestAgentGovernancePolicyCEL compiles and evaluates the CEL expressions in
// examples/policy/agent-governance.yaml across CREATE, UPDATE, deletion
// finalizer updates, spec.forProvider, spec.initProvider, inlineAgents
// states, and model.speed values.
func TestAgentGovernancePolicyCEL(t *testing.T) {
	policy, _ := readGovernancePolicy(t)
	compiled := compileValidatingPolicy(t, policy)

	if len(policy.Spec.Validations) != 2 {
		t.Fatalf("got %d validations, want 2", len(policy.Spec.Validations))
	}
	for i, val := range policy.Spec.Validations {
		if val.Reason == nil || string(*val.Reason) != "Forbidden" {
			t.Errorf("validation[%d] reason = %v, want Forbidden", i, val.Reason)
		}
	}

	makeNS := func(annotations map[string]any) map[string]any {
		meta := map[string]any{
			"name": "team-agents",
			"labels": map[string]any{
				"managedagents.agentkourier.dev/bound-governance": "true",
			},
		}
		if annotations != nil {
			meta["annotations"] = annotations
		}
		return map[string]any{"metadata": meta}
	}

	makeAgent := func(forP, initP map[string]any, deletionTimestamp string) map[string]any {
		meta := map[string]any{
			"name":      "sample-agent",
			"namespace": "team-agents",
		}
		if deletionTimestamp != "" {
			meta["deletionTimestamp"] = deletionTimestamp
		}
		if forP == nil {
			forP = map[string]any{}
		}
		spec := map[string]any{"forProvider": forP}
		if initP != nil {
			spec["initProvider"] = initP
		}
		return map[string]any{
			"apiVersion": managedGroup + "/v1alpha1",
			"kind":       "Agent",
			"metadata":   meta,
			"spec":       spec,
		}
	}

	m26 := func(fields map[string]any) map[string]any {
		return map[string]any{
			"multiagent": map[string]any{
				"multiagent20261001": fields,
			},
		}
	}

	cases := []struct {
		name        string
		ns          map[string]any
		object      map[string]any
		oldObject   map[string]any
		wantAllowed bool
		wantMsgSub  []string
	}{
		// --- inlineAgents: CREATE ---
		{
			name:        "create-no-multiagent-allowed",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5"}}, nil, ""),
			wantAllowed: true,
		},
		{
			name: "create-coordinator-only-allowed",
			ns:   makeNS(nil),
			object: makeAgent(map[string]any{
				"multiagent": map[string]any{
					"coordinator": map[string]any{"agents": []any{}},
				},
			}, nil, ""),
			wantAllowed: true,
		},
		{
			name: "create-multiagent20261001-both-disabled-allowed",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"disabled": map[string]any{}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, ""),
			wantAllowed: true,
		},
		{
			name: "create-multiagent20261001-inline-disabled-on-both-allowed",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "disabled"}},
				"workflows": map[string]any{"enabled": map[string]any{"inlineAgents": "disabled"}},
			}), nil, ""),
			wantAllowed: true,
		},
		{
			name: "create-multiagent20261001-omitted-subagents-and-workflows-denied",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"advisor": map[string]any{"enabled": map[string]any{"model": "claude-opus-5-5"}},
			}), nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"subagents, workflows", "allow-inline-agents"},
		},
		{
			name: "create-multiagent20261001-subagents-enabled-omitted-inlineAgents-denied",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"subagents", "team-agents"},
		},
		{
			name: "create-multiagent20261001-workflows-inlineAgents-enabled-denied",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"disabled": map[string]any{}},
				"workflows": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
			}), nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"workflows", "team-agents"},
		},
		{
			name: "create-initProvider-multiagent20261001-inlineAgents-omitted-denied",
			ns:   makeNS(nil),
			object: makeAgent(map[string]any{}, m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{}},
				"workflows": map[string]any{"enabled": map[string]any{"inlineAgents": "disabled"}},
			}), ""),
			wantAllowed: false,
			wantMsgSub:  []string{"subagents"},
		},
		{
			name: "create-inlineAgents-allowed-with-annotation",
			ns:   makeNS(map[string]any{"managedagents.agentkourier.dev/allow-inline-agents": "true"}),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"enabled": map[string]any{}},
			}), nil, ""),
			wantAllowed: true,
		},
		{
			name: "create-inlineAgents-denied-when-annotation-false",
			ns:   makeNS(map[string]any{"managedagents.agentkourier.dev/allow-inline-agents": "false"}),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"subagents"},
		},

		// --- inlineAgents: UPDATE and deletion finalizer ---
		{
			name: "update-existing-inline-agent-metadata-or-prompt-allowed",
			ns:   makeNS(nil),
			object: makeAgent(map[string]any{
				"system": "updated prompt",
				"multiagent": map[string]any{
					"multiagent20261001": map[string]any{
						"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
						"workflows": map[string]any{"disabled": map[string]any{}},
					},
				},
			}, nil, ""),
			oldObject: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, ""),
			wantAllowed: true,
		},
		{
			name: "update-finalizer-removal-while-deleting-existing-inline-agent-allowed",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, "2026-12-26T00:00:00Z"),
			oldObject: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, "2026-12-26T00:00:00Z"),
			wantAllowed: true,
		},
		{
			name: "update-late-init-empty-multiagent20261001-with-disabled-initProvider-allowed",
			ns:   makeNS(nil),
			// Real provider late-init shape: multiagent20261001 switches are
			// ignored by late-init, so forProvider gets an empty
			// multiagent20261001: {} while initProvider holds the disabled switches.
			object: makeAgent(m26(map[string]any{}), m26(map[string]any{
				"subagents": map[string]any{"disabled": map[string]any{}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), ""),
			oldObject: makeAgent(map[string]any{}, m26(map[string]any{
				"subagents": map[string]any{"disabled": map[string]any{}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), ""),
			wantAllowed: true,
		},
		{
			name: "update-adoption-late-init-empty-multiagent20261001-with-disabled-atProvider-allowed",
			ns:   makeNS(nil),
			object: func() map[string]any {
				a := makeAgent(m26(map[string]any{}), nil, "")
				a["status"] = map[string]any{
					"atProvider": m26(map[string]any{
						"subagents": map[string]any{"disabled": map[string]any{}},
						"workflows": map[string]any{"enabled": map[string]any{"inlineAgents": "disabled"}},
					}),
				}
				return a
			}(),
			oldObject:   makeAgent(map[string]any{}, nil, ""),
			wantAllowed: true,
		},
		{
			name: "update-adoption-late-init-empty-multiagent20261001-with-inline-enabled-atProvider-denied",
			ns:   makeNS(nil),
			object: func() map[string]any {
				a := makeAgent(m26(map[string]any{}), nil, "")
				a["status"] = map[string]any{
					"atProvider": m26(map[string]any{
						"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
						"workflows": map[string]any{"disabled": map[string]any{}},
					}),
				}
				return a
			}(),
			oldObject:   makeAgent(map[string]any{}, nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"subagents"},
		},
		{
			name:        "update-adding-empty-multiagent20261001-without-atProvider-denied",
			ns:          makeNS(nil),
			object:      makeAgent(m26(map[string]any{}), nil, ""),
			oldObject:   makeAgent(map[string]any{}, nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"subagents", "workflows"},
		},
		{
			name: "update-late-init-copying-initProvider-inline-to-forProvider-allowed",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), ""),
			oldObject: makeAgent(map[string]any{}, m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), ""),
			wantAllowed: true,
		},
		{
			name: "update-widening-existing-inline-agent-to-add-workflows-denied",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
			}), nil, ""),
			oldObject: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"workflows"},
		},
		{
			name: "update-enabling-inline-agents-on-previously-disabled-agent-denied",
			ns:   makeNS(nil),
			object: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "enabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, ""),
			oldObject: makeAgent(m26(map[string]any{
				"subagents": map[string]any{"enabled": map[string]any{"inlineAgents": "disabled"}},
				"workflows": map[string]any{"disabled": map[string]any{}},
			}), nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"subagents"},
		},

		// --- model.speed: CREATE ---
		{
			name:        "create-speed-unset-allowed",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5"}}, nil, ""),
			wantAllowed: true,
		},
		{
			name:        "create-speed-standard-allowed-by-default",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "standard"}}, nil, ""),
			wantAllowed: true,
		},
		{
			name:        "create-speed-fast-denied-by-default",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"model.speed fast", "standard", "allowed-model-speeds"},
		},
		{
			name:        "create-initProvider-speed-fast-denied-by-default",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{}, map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"model.speed fast"},
		},
		{
			name:        "create-speed-fast-allowed-when-annotated",
			ns:          makeNS(map[string]any{"managedagents.agentkourier.dev/allowed-model-speeds": "standard, fast"}),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, nil, ""),
			wantAllowed: true,
		},
		{
			name:        "create-speed-fast-denied-when-annotation-empty",
			ns:          makeNS(map[string]any{"managedagents.agentkourier.dev/allowed-model-speeds": " , "}),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"model.speed fast", "standard"},
		},

		// --- model.speed: UPDATE and deletion finalizer ---
		{
			name:        "update-speed-standard-to-fast-denied",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, nil, ""),
			oldObject:   makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "standard"}}, nil, ""),
			wantAllowed: false,
			wantMsgSub:  []string{"model.speed fast"},
		},
		{
			name:        "update-existing-fast-agent-prompt-allowed",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{"system": "new", "model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, nil, ""),
			oldObject:   makeAgent(map[string]any{"system": "old", "model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, nil, ""),
			wantAllowed: true,
		},
		{
			name:        "update-finalizer-removal-while-deleting-fast-agent-allowed",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, nil, "2026-12-26T00:00:00Z"),
			oldObject:   makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "fast"}}, nil, "2026-12-26T00:00:00Z"),
			wantAllowed: true,
		},
		{
			name:        "update-late-init-copying-initProvider-fast-to-forProvider-allowed",
			ns:          makeNS(nil),
			object:      makeAgent(map[string]any{"model": map[string]any{"speed": "fast"}}, map[string]any{"model": map[string]any{"speed": "fast"}}, ""),
			oldObject:   makeAgent(map[string]any{}, map[string]any{"model": map[string]any{"speed": "fast"}}, ""),
			wantAllowed: true,
		},
		{
			name:        "update-late-init-filling-standard-speed-when-namespace-allows-only-fast-allowed",
			ns:          makeNS(map[string]any{"managedagents.agentkourier.dev/allowed-model-speeds": "fast"}),
			object:      makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5", "speed": "standard"}}, nil, ""),
			oldObject:   makeAgent(map[string]any{"model": map[string]any{"id": "claude-sonnet-4-5"}}, nil, ""),
			wantAllowed: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allowed, msg := compiled.eval(t, tc.object, tc.oldObject, tc.ns)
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
