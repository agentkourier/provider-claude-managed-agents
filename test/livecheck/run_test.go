// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

func newFakeKube(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

// A run that fails still cleans up: in the cluster, the namespace and the
// managed resources in it, finalizers and all; in the API, every object named
// with the run's prefix. Here the setup fails, as the namespace is already
// there with a resource the provider holds by its finalizer.
func TestRunCleansUpAfterAFailure(t *testing.T) {
	const prefix = "livecheck-22222222"
	held := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: prefix + "-vault", Namespace: prefix,
		Finalizers: []string{"finalizer.managedresource.crossplane.io"}}}
	kube := newFakeKube(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: prefix}}, held)
	api, ws := newFakeWorkspace(t)
	made := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": prefix + "-vault"})
	kept := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": "not the run's"})

	var out bytes.Buffer
	cfg, err := loadConfig(getenv(testVars), false)
	if err != nil {
		t.Fatal(err)
	}
	l := &livecheck{cfg: cfg, kube: kube, ws: ws, rep: newReport(&out), t: fast, prefix: prefix, ns: prefix,
		values: map[string]string{}}
	// The caller's context is already cancelled: the cleanup runs anyway.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.run(ctx); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("run = %v, want the setup's failure", err)
	}
	if err := kube.Get(context.Background(), client.ObjectKeyFromObject(held), held); !kerrors.IsNotFound(err) {
		t.Errorf("the held vault resource is still there: %v", err)
	}
	ns := &corev1.Namespace{}
	if err := kube.Get(context.Background(), client.ObjectKey{Name: prefix}, ns); !kerrors.IsNotFound(err) {
		t.Errorf("the namespace is still there: %v", err)
	}
	if !api.Deleted(made) {
		t.Errorf("the run's vault %s was not deleted", made)
	}
	if api.Deleted(kept) {
		t.Errorf("vault %s, not the run's, was deleted", kept)
	}
}

// A run through run(): it connects, checks the CRDs, makes its namespace and
// ProviderConfig, runs the checks LIVECHECK_ONLY names (none here), scans for
// secrets, cleans up, and never prints the key.
func TestRunWithNoChecks(t *testing.T) {
	kube := newFakeKube(t)
	_, ws := newFakeWorkspace(t)
	vars := map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test", envOnly: "nothing"}
	var out bytes.Buffer
	code := run(testContext(t), env{getenv: getenv(vars), out: &out,
		connect: func(context.Context, *config) (*session, error) {
			return &session{kube: kube, ws: ws, close: func() {}}, nil
		}}, false)
	if code != 0 {
		t.Fatalf("run = %d, want 0; output:\n%s", code, out.String())
	}
	for _, want := range []string{"pass no-secret-leaks", "credential scope: a workspace API key", "Summary"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not say %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), testAPIKey) {
		t.Error("the output shows the API key")
	}
	var nss corev1.NamespaceList
	if err := kube.List(context.Background(), &nss); err != nil || len(nss.Items) != 0 {
		t.Errorf("namespaces left: %v %v", nss.Items, err)
	}
}

// The scan for secrets finds a value in a resource and names the value's key,
// never the value.
func TestNoSecretLeaksNamesWhatItFound(t *testing.T) {
	const ns = "livecheck-33333333"
	leaky := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: "leaky", Namespace: ns,
		Annotations: map[string]string{"note": "fake-token-5555-5555"}}}
	kube := newFakeKube(t, leaky)
	cfg, err := loadConfig(getenv(testVars), false)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	l := &livecheck{cfg: cfg, kube: kube, rep: newReport(&out), t: fast, prefix: ns, ns: ns,
		values: map[string]string{keyToken: "fake-token-5555-5555"}}
	err = l.noSecretLeaks(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the value "+keyToken) || strings.Contains(err.Error(), "fake-token-5555-5555") {
		t.Errorf("noSecretLeaks = %v, want it to name the token's key and not show it", err)
	}
}

// The report counts each status, fails the run on a fail or a loop, and lists
// the facts.
func TestReport(t *testing.T) {
	var out bytes.Buffer
	r := newReport(&out)
	start := time.Now()
	r.record("agent/create-settle", start, nil)
	if r.failed() {
		t.Error("a pass failed the run")
	}
	r.record("agent/change", start, &loopError{msg: "2 updates in three polls"})
	r.skipped("agent/adopt", "after change failed")
	r.note("a fact", "%s", "seen")
	if !r.failed() {
		t.Error("a loop did not fail the run")
	}
	r.summary()
	for _, want := range []string{"loop agent/change: 2 updates", "skip agent/adopt: after change failed",
		"1 pass, 0 fail, 1 loop, 1 skip", "a fact: seen"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("summary does not say %q:\n%s", want, out.String())
		}
	}
}
