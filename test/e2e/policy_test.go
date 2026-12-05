// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
)

// The file in examples/policy, and the names it uses.
const (
	modelPolicyFile  = "agent-models.yaml"
	modelPolicyName  = "managedagents-agent-models"
	boundModelsLabel = "managedagents.agentkourier.dev/bound-models"
	allowedModelsKey = "managedagents.agentkourier.dev/allowed-models"
)

// The models the test's namespace allows, and one it does not.
const (
	allowedModel      = "claude-fake-model"
	otherAllowedModel = "claude-other-model"
	deniedModel       = "claude-denied-model"
)

// modelPolicyNSSuffix names the namespace the test binds: the run's namespace
// with this suffix.
const modelPolicyNSSuffix = "-models"

// agentModelPolicy installs examples/policy/agent-models.yaml as it is and
// checks it against the generated Agent CRD in a namespace it binds: the API
// server type-checks it without a warning; an Agent naming a model the
// namespace does not allow, in spec.forProvider or only in spec.initProvider,
// is refused at admission and never stored; an allowed one is admitted and
// the provider's own writes to it go through to Ready; changing its model to
// a denied one is refused; once the namespace stops allowing its model, an
// edit that leaves the model alone is still admitted. In the run's own
// namespace, which the binding does not select, the denied model is admitted.
func agentModelPolicy(t *testing.T) {
	policy, binding := modelPolicyObjects(t)
	for _, o := range []client.Object{binding, policy} {
		// A run that stopped before its cleanup may have left them.
		if err := client.IgnoreNotFound(e2e.kube.Delete(context.Background(), o)); err != nil {
			t.Fatalf("deleting a leftover %s: %v", o.GetName(), err)
		}
	}
	create(t, policy)
	create(t, binding)
	t.Cleanup(func() {
		for _, o := range []client.Object{binding, policy} {
			if err := client.IgnoreNotFound(e2e.kube.Delete(context.Background(), o)); err != nil {
				t.Errorf("deleting %s: %v", o.GetName(), err)
			}
		}
	})

	eventually(t, time.Minute, "the policy's type check", func() (bool, string) {
		get(t, policy)
		return policy.Status.ObservedGeneration == policy.Generation, fmt.Sprintf("observed generation %d of %d",
			policy.Status.ObservedGeneration, policy.Generation)
	})
	if tc := policy.Status.TypeChecking; tc != nil && len(tc.ExpressionWarnings) > 0 {
		t.Fatalf("the API server's type check of the policy against the Agent CRD warns: %+v", tc.ExpressionWarnings)
	}

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:        e2e.ns + modelPolicyNSSuffix,
		Labels:      map[string]string{runLabel: "true", boundModelsLabel: "true"},
		Annotations: map[string]string{allowedModelsKey: allowedModel + ", " + otherAllowedModel},
	}}
	create(t, ns)
	if err := setupProviderConfig(context.Background(), e2e.kube, ns.Name, e2e.apiURL); err != nil {
		t.Fatal(err)
	}
	agent := func(name, model string) *v1alpha1.Agent {
		a := agentCase.newMR(name).(*v1alpha1.Agent)
		a.Namespace = ns.Name
		a.Spec.ForProvider.Model.ID = str(model)
		return a
	}

	// The API server loads a new policy, binding and namespace from its
	// informers, so it may admit anything for a moment.
	waitRefused(t, ns.Name, deniedModel)

	t.Run("for-provider-refused", func(t *testing.T) {
		err := e2e.kube.Create(context.Background(), agent("policy-denied", deniedModel))
		assertModelRefused(t, err, deniedModel, ns.Name)
		assertNotStored(t, ns.Name, "policy-denied")
	})
	t.Run("init-provider-refused", func(t *testing.T) {
		a := agent("policy-denied-init", deniedModel)
		a.Spec.ForProvider.Model = nil
		a.Spec.InitProvider.Model = &v1alpha1.ModelInitParameters{ID: str(deniedModel)}
		assertModelRefused(t, e2e.kube.Create(context.Background(), a), deniedModel, ns.Name)
		assertNotStored(t, ns.Name, "policy-denied-init")
	})
	t.Run("unbound-namespace-admitted", func(t *testing.T) {
		a := agentCase.newMR("policy-unbound").(*v1alpha1.Agent)
		a.Spec.ForProvider.Model.ID = str(deniedModel)
		// A dry run passes admission and stores nothing, so the provider
		// never sees it.
		if err := e2e.kube.Create(context.Background(), a, client.DryRunAll); err != nil {
			t.Errorf("an Agent in %s, which the binding does not select, was refused: %v", e2e.ns, err)
		}
	})
	t.Run("allowed-admitted", func(t *testing.T) {
		mg := agent("policy-allowed", allowedModel)
		create(t, mg)
		// Ready and Synced: the provider's own writes (finalizer, external
		// name, late-initialized fields) were admitted too.
		id := ready(t, mg)

		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if err := e2e.kube.Get(context.Background(), key(mg), mg); err != nil {
				return err
			}
			mg.Spec.ForProvider.Model.ID = str(deniedModel)
			return e2e.kube.Update(context.Background(), mg)
		})
		assertModelRefused(t, err, deniedModel, ns.Name)

		// The namespace stops allowing the agent's model; an edit that
		// leaves the model as it was is still admitted.
		change(t, ns, func() { ns.Annotations[allowedModelsKey] = otherAllowedModel })
		waitRefused(t, ns.Name, allowedModel)
		change(t, mg, func() { mg.Spec.ForProvider.System = str(promptTwo) })
		eventually(t, 2*time.Minute, "the edit at the API", func() (bool, string) {
			return field(id, "system") == promptTwo, fmt.Sprint(field(id, "system"))
		})

		remove(t, mg)
		gone(t, mg)
	})
}

// modelPolicyObjects reads the policy and its binding from the example file.
func modelPolicyObjects(t *testing.T) (*admissionregistrationv1.ValidatingAdmissionPolicy, *admissionregistrationv1.ValidatingAdmissionPolicyBinding) {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(root, "examples", "policy", modelPolicyFile))
	if err != nil {
		t.Fatal(err)
	}
	var (
		policy  *admissionregistrationv1.ValidatingAdmissionPolicy
		binding *admissionregistrationv1.ValidatingAdmissionPolicyBinding
	)
	r := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(b)))
	for {
		doc, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		var tm metav1.TypeMeta
		if err := yaml.Unmarshal(doc, &tm); err != nil {
			t.Fatal(err)
		}
		switch tm.Kind {
		case "ValidatingAdmissionPolicy":
			policy = &admissionregistrationv1.ValidatingAdmissionPolicy{}
			err = yaml.UnmarshalStrict(doc, policy)
		case "ValidatingAdmissionPolicyBinding":
			binding = &admissionregistrationv1.ValidatingAdmissionPolicyBinding{}
			err = yaml.UnmarshalStrict(doc, binding)
		default:
			t.Fatalf("%s holds a %q; want only the policy and its binding", modelPolicyFile, tm.Kind)
		}
		if err != nil {
			t.Fatalf("decoding the %s in %s: %v", tm.Kind, modelPolicyFile, err)
		}
	}
	if policy == nil || binding == nil || policy.Name != modelPolicyName || binding.Spec.PolicyName != modelPolicyName {
		t.Fatalf("%s does not hold the policy %s and a binding of it", modelPolicyFile, modelPolicyName)
	}
	return policy, binding
}

// waitRefused waits until a dry-run create of an Agent naming model in the
// namespace ns is refused by the policy.
func waitRefused(t *testing.T, ns, model string) {
	t.Helper()
	eventually(t, time.Minute, fmt.Sprintf("the policy to refuse %s in %s", model, ns), func() (bool, string) {
		a := agentCase.newMR("policy-probe").(*v1alpha1.Agent)
		a.Namespace = ns
		a.Spec.ForProvider.Model.ID = str(model)
		err := e2e.kube.Create(context.Background(), a, client.DryRunAll)
		return err != nil && strings.Contains(err.Error(), modelPolicyName), fmt.Sprint(err)
	})
}

// assertModelRefused checks err is the policy's refusal of model in ns.
func assertModelRefused(t *testing.T, err error, model, ns string) {
	t.Helper()
	if err == nil {
		t.Fatalf("an Agent naming %s in %s was admitted", model, ns)
	}
	want := fmt.Sprintf("Agent model %s is not allowed in namespace %s", model, ns)
	if !kerrors.IsForbidden(err) || !strings.Contains(err.Error(), modelPolicyName) || !strings.Contains(err.Error(), want) {
		t.Fatalf("got %v; want a Forbidden refusal from %s saying %q", err, modelPolicyName, want)
	}
}

// assertNotStored checks no Agent named name exists in ns.
func assertNotStored(t *testing.T, ns, name string) {
	t.Helper()
	err := e2e.kube.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, &v1alpha1.Agent{})
	if !kerrors.IsNotFound(err) {
		t.Errorf("Agent %s/%s: %v; want it not stored", ns, name, err)
	}
}
