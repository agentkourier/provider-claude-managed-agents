// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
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

// A run that fails still cleans up: in the cluster, the namespace it made and
// the managed resources in it, finalizers and all; in the API, every object
// named with the run's prefix. Here the setup fails after the namespace is
// made, as the provider's credentials Secret is already in it, beside a
// resource the provider holds by its finalizer.
func TestRunCleansUpAfterAFailure(t *testing.T) {
	const prefix = "livecheck-22222222"
	held := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: prefix + "-vault", Namespace: prefix,
		Finalizers: []string{"finalizer.managedresource.crossplane.io"}}}
	kube := newFakeKube(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: credsSecret, Namespace: prefix}}, held)
	api, ws := newFakeWorkspace(t)
	made := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": prefix + "-vault"})
	kept := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": "not the run's"})

	l := testRun(t, kube, ws, prefix)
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

// A namespace of the run's name that was already there is not the run's: the
// setup fails on it, and the cleanup leaves it and what is in it alone, but
// still sweeps the API.
func TestRunLeavesANamespaceItDidNotMake(t *testing.T) {
	const prefix = "livecheck-44444444"
	theirs := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: "theirs", Namespace: prefix,
		Finalizers: []string{"finalizer.managedresource.crossplane.io"}}}
	kube := newFakeKube(t, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: prefix}}, theirs)
	api, ws := newFakeWorkspace(t)
	made := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": prefix + "-vault"})

	l := testRun(t, kube, ws, prefix)
	if err := l.run(testContext(t)); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("run = %v, want the setup's failure", err)
	}
	if err := kube.Get(context.Background(), client.ObjectKeyFromObject(theirs), theirs); err != nil ||
		len(theirs.Finalizers) != 1 || theirs.DeletionTimestamp != nil {
		t.Errorf("the namespace's vault resource was touched: %v, finalizers %v", err, theirs.Finalizers)
	}
	if err := kube.Get(context.Background(), client.ObjectKey{Name: prefix}, &corev1.Namespace{}); err != nil {
		t.Errorf("the namespace is gone: %v", err)
	}
	if !api.Deleted(made) {
		t.Errorf("the run's vault %s was not deleted", made)
	}
}

// A check that panics fails, and the run still cleans up.
func TestRunCleansUpAfterAPanic(t *testing.T) {
	const prefix = "livecheck-66666666"
	saved := onceChecks
	t.Cleanup(func() { onceChecks = saved })
	onceChecks = append(slices.Clone(saved), check{name: "panics", group: "panics",
		run: func(context.Context, *livecheck) { panic("a bug in a check") }})
	kube := newFakeKube(t)
	api, ws := newFakeWorkspace(t)
	made := seed(t, api, fakeapi.Vaults, "", map[string]any{"display_name": prefix + "-vault"})

	l := testRun(t, kube, ws, prefix)
	l.cfg.only = []string{"panics"}
	if err := l.run(testContext(t)); err != nil {
		t.Fatalf("run = %v", err)
	}
	l.rep.summary()
	if !l.rep.failed() || !strings.Contains(l.rep.out.(*bytes.Buffer).String(), "fail panics: panic: a bug in a check") {
		t.Errorf("the panic is not a failed check:\n%s", l.rep.out)
	}
	var nss corev1.NamespaceList
	if err := kube.List(context.Background(), &nss); err != nil || len(nss.Items) != 0 {
		t.Errorf("namespaces left: %v %v", nss.Items, err)
	}
	if !api.Deleted(made) {
		t.Errorf("the run's vault %s was not deleted", made)
	}
}

// testRun returns a run with the test's config, printing to a buffer.
func testRun(t *testing.T, kube client.Client, ws *workspace, prefix string) *livecheck {
	t.Helper()
	cfg, err := loadConfig(getenv(testVars), false)
	if err != nil {
		t.Fatal(err)
	}
	return &livecheck{cfg: cfg, kube: kube, ws: ws, rep: newReport(&bytes.Buffer{}), t: fast, prefix: prefix, ns: prefix,
		values: map[string]string{}}
}

// A run through run(): it connects, checks the CRDs, makes its namespace and
// ProviderConfig, runs the checks LIVECHECK_ONLY names (none here), scans for
// secrets, cleans up, and never prints the key.
func TestRunWithNoChecks(t *testing.T) {
	kube := newFakeKube(t)
	_, ws := newFakeWorkspace(t)
	vars := map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test", envOnly: "nothing"}
	var out bytes.Buffer
	code := run(testContext(t), env{lookup: lookup(vars), out: &out,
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

// A held resource is deleted before its finalizers are stripped: stripped
// first, a live resource's reconciler would put its finalizer back before the
// delete.
func TestDeleteAndStrip(t *testing.T) {
	held := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: "held", Namespace: "ns",
		Finalizers: []string{"finalizer.managedresource.crossplane.io"}}}
	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	kube := fake.NewClientBuilder().WithScheme(s).WithObjects(held).WithInterceptorFuncs(interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
			calls = append(calls, "delete")
			return c.Delete(ctx, o, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, o client.Object, p client.Patch, opts ...client.PatchOption) error {
			calls = append(calls, "patch")
			return c.Patch(ctx, o, p, opts...)
		},
	}).Build()
	if err := deleteAndStrip(context.Background(), kube, held.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(calls) != "[delete patch]" {
		t.Errorf("calls = %v, want the delete, then the patch that strips the finalizers", calls)
	}
	if err := kube.Get(context.Background(), client.ObjectKeyFromObject(held), held); !kerrors.IsNotFound(err) {
		t.Errorf("the held resource is still there: %v", err)
	}
}

// The run's output hides the key, the values and the credentials JSON in
// base64 too, as a Secret's data shows them.
func TestRunSecretsCoverBase64(t *testing.T) {
	cfg, err := loadConfig(getenv(testVars), false)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{keyToken: "fake-token-9999-9999"}
	creds, err := credentialsJSON(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s := newScrubber(&out, runSecrets(cfg, values)...)
	b64 := base64.StdEncoding.EncodeToString
	leaks := []string{testAPIKey, b64([]byte(testAPIKey)), values[keyToken], b64([]byte(values[keyToken])), b64(creds)}
	_, _ = fmt.Fprintln(s, strings.Join(leaks, " "))
	for _, leak := range leaks {
		if strings.Contains(out.String(), leak) {
			t.Errorf("the output shows %q: %s", leak, out.String())
		}
	}
}

// A panic in the run's own goroutine, after its namespace is made, still
// unwinds through the cleanup, prints through the scrubber, and exits 1.
func TestRunPanicIsScrubbedAndCleansUp(t *testing.T) {
	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
			if _, ok := l.(*corev1.EventList); ok {
				panic("a bug near " + testAPIKey)
			}
			return c.List(ctx, l, opts...)
		},
	}).Build()
	_, ws := newFakeWorkspace(t)
	vars := map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test", envOnly: "nothing"}
	var out bytes.Buffer
	code := run(testContext(t), env{lookup: lookup(vars), out: &out,
		connect: func(context.Context, *config) (*session, error) {
			return &session{kube: kube, ws: ws, close: func() {}}, nil
		}}, false)
	if code != 1 {
		t.Errorf("run = %d, want 1", code)
	}
	if !strings.Contains(out.String(), "livecheck: panic: a bug near [redacted]") || strings.Contains(out.String(), testAPIKey) {
		t.Errorf("the panic is not printed scrubbed:\n%s", out.String())
	}
	var nss corev1.NamespaceList
	if err := kube.List(context.Background(), &nss); err != nil || len(nss.Items) != 0 {
		t.Errorf("namespaces left: %v %v", nss.Items, err)
	}
	if !strings.Contains(out.String(), "removing the API objects named livecheck-") {
		t.Errorf("the API was not swept:\n%s", out.String())
	}
}

// A namespace create that fails other than for an existing name, after the
// server made the namespace (a timeout, say), is the run's when the
// namespace carries the run's label; one without it is not.
func TestSetupOwnsANamespaceItsFailedCreateMade(t *testing.T) {
	const prefix = "livecheck-77777777"
	for _, tc := range []struct {
		label string
		owned bool
	}{{prefix, true}, {"another-run", false}} {
		s, err := newScheme()
		if err != nil {
			t.Fatal(err)
		}
		kube := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
				if ns, ok := o.(*corev1.Namespace); ok {
					ns.Labels = map[string]string{runLabel: tc.label}
					if err := c.Create(ctx, ns, opts...); err != nil {
						return err
					}
					return kerrors.NewTimeoutError("the create's answer was lost", 1)
				}
				return c.Create(ctx, o, opts...)
			},
		}).Build()
		cfg, err := loadConfig(getenv(testVars), false)
		if err != nil {
			t.Fatal(err)
		}
		var m made
		err = setupNamespace(context.Background(), kube, prefix, prefix, cfg, map[string]string{}, &m)
		if err == nil || m.namespace != tc.owned {
			t.Errorf("label %q: setup = owned %t, %v; want owned %t and the create's error", tc.label, m.namespace, err, tc.owned)
		}
	}
}

// client-go's klog lines and controller-runtime's log lines go through the
// run's scrubber, not straight to stderr.
func TestLogsAreScrubbed(t *testing.T) {
	t.Cleanup(klog.ClearLogger)
	const secret = "fake-token-6666-6666"
	var out bytes.Buffer
	routeLogs(newScrubber(&out, secret))
	klog.Infof("Waited before sending request near %s due to client-side throttling", secret)
	ctrllog.Log.Info("a controller-runtime line", "value", secret)
	for _, want := range []string{"Waited before sending request near [redacted]", "a controller-runtime line"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the scrubbed output does not hold %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), secret) {
		t.Errorf("the output shows the secret:\n%s", out.String())
	}
}

// A resource that never got Ready asks whether the provider runs only when it
// has no condition at all; with the provider's own condition, the error stands
// on its message.
func TestReadyHintsOnlyWithoutConditions(t *testing.T) {
	const ns = "livecheck-12121212"
	bare := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: "bare", Namespace: ns}}
	refused := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: "refused", Namespace: ns}}
	refused.SetConditions(xpv2.ReconcileError(errors.New("the provider's own refusal")))
	kube := newFakeKube(t, bare, refused)
	l := &livecheck{kube: kube, rep: newReport(io.Discard), t: fast, prefix: ns, ns: ns}
	for _, tc := range []struct {
		mg   *v1alpha1.Vault
		hint bool
	}{{bare, true}, {refused, false}} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		_, _, err := l.ready(ctx, tc.mg, kVault, "")
		cancel()
		if err == nil {
			t.Fatalf("%s: ready, want a timeout", tc.mg.Name)
		}
		if got := strings.Contains(err.Error(), "is the provider running"); got != tc.hint {
			t.Errorf("%s: %v; hint %t, want %t", tc.mg.Name, err, got, tc.hint)
		}
		if !tc.hint && !strings.Contains(err.Error(), "the provider's own refusal") {
			t.Errorf("%s: %v, want the provider's message", tc.mg.Name, err)
		}
	}
}

// testBaseURL is a base URL for the offline tests. Nothing is sent to it: their
// API is the fake workspace's.
const testBaseURL = "http://127.0.0.1:1"

// clusterProviderConfigs returns the names of the cluster's
// ClusterProviderConfigs.
func clusterProviderConfigs(t *testing.T, kube client.Client) []string {
	t.Helper()
	var l v1beta1.ClusterProviderConfigList
	if err := kube.List(context.Background(), &l); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, pc := range l.Items {
		out = append(out, pc.Name)
	}
	return out
}

// theirs is a ClusterProviderConfig the run did not make, held by a
// finalizer.
func theirs(name string) *v1beta1.ClusterProviderConfig {
	return &v1beta1.ClusterProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: name,
		Finalizers: []string{"in-use.crossplane.io"}}}
}

// A run with a base URL names, in every resource, a ClusterProviderConfig it
// makes under its prefix, labelled with it and reading the Secret in the
// run's namespace, and makes no namespaced ProviderConfig: the provider
// accepts base_url only from a ClusterProviderConfig. It removes that
// ClusterProviderConfig on exit and leaves every other one alone.
func TestRunWithABaseURLUsesItsOwnClusterProviderConfig(t *testing.T) {
	var created []client.Object
	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(s).WithObjects(theirs("default")).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			// The preflight's dry run makes nothing.
			if !slices.Contains((&client.CreateOptions{}).ApplyOptions(opts).DryRun, metav1.DryRunAll) {
				created = append(created, o.DeepCopyObject().(client.Object))
			}
			return c.Create(ctx, o, opts...)
		},
	}).Build()
	_, ws := newFakeWorkspace(t)
	vars := map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test", envOnly: "nothing", envBaseURL: testBaseURL}
	var out bytes.Buffer
	code := run(testContext(t), env{lookup: lookup(vars), out: &out,
		connect: func(context.Context, *config) (*session, error) {
			return &session{kube: kube, ws: ws, close: func() {}}, nil
		}}, false)
	if code != 0 {
		t.Fatalf("run = %d, want 0; output:\n%s", code, out.String())
	}
	var ns string
	var pcs []*v1beta1.ClusterProviderConfig
	for _, o := range created {
		switch o := o.(type) {
		case *corev1.Namespace:
			ns = o.Name
		case *v1beta1.ClusterProviderConfig:
			pcs = append(pcs, o)
		case *v1beta1.ProviderConfig:
			t.Errorf("the run made a namespaced ProviderConfig, %s", o.Name)
		}
	}
	if len(pcs) != 1 {
		t.Fatalf("the run made %d ClusterProviderConfigs, want 1", len(pcs))
	}
	pc := pcs[0]
	if pc.Name != ns || pc.Labels[runLabel] != ns {
		t.Errorf("ClusterProviderConfig %s labelled %q, want it named and labelled with the run's prefix %s", pc.Name, pc.Labels[runLabel], ns)
	}
	if ref := pc.Spec.Credentials.SecretRef; ref == nil || ref.Namespace != ns || ref.Name != credsSecret {
		t.Errorf("ClusterProviderConfig reads %+v, want the Secret %s/%s", ref, ns, credsSecret)
	}
	if got := clusterProviderConfigs(t, kube); !slices.Equal(got, []string{"default"}) {
		t.Errorf("ClusterProviderConfigs left: %v, want only the one the run did not make", got)
	}
	if !strings.Contains(out.String(), "ClusterProviderConfig "+ns) {
		t.Errorf("the output does not name the ClusterProviderConfig:\n%s", out.String())
	}
}

// Every resource names the run's ClusterProviderConfig with a base URL, and the
// namespaced ProviderConfig without one.
func TestSpecNamesTheRunsProviderConfig(t *testing.T) {
	const prefix = "livecheck-13131313"
	l := &livecheck{prefix: prefix, ns: prefix}
	if got := l.spec().ProviderConfigReference; got.Kind != v1beta1.ProviderConfigKind || got.Name != providerConfig {
		t.Errorf("without a base URL: %+v, want ProviderConfig %s", got, providerConfig)
	}
	l.cfg.baseURL = testBaseURL
	if got := l.spec().ProviderConfigReference; got.Kind != v1beta1.ClusterProviderConfigKind || got.Name != prefix {
		t.Errorf("with a base URL: %+v, want ClusterProviderConfig %s", got, prefix)
	}
}

// A ClusterProviderConfig of the run's name that was already there is not the
// run's: the setup fails on it, and the cleanup leaves it alone while still
// removing the namespace the run made.
func TestRunLeavesAClusterProviderConfigItDidNotMake(t *testing.T) {
	const prefix = "livecheck-55555555"
	kube := newFakeKube(t, theirs(prefix))
	_, ws := newFakeWorkspace(t)
	l := testRun(t, kube, ws, prefix)
	l.cfg.baseURL = testBaseURL
	if err := l.run(testContext(t)); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("run = %v, want the setup's failure", err)
	}
	pc := &v1beta1.ClusterProviderConfig{}
	if err := kube.Get(context.Background(), client.ObjectKey{Name: prefix}, pc); err != nil ||
		len(pc.Finalizers) != 1 || pc.DeletionTimestamp != nil {
		t.Errorf("the ClusterProviderConfig the run did not make was touched: %v, finalizers %v", err, pc.Finalizers)
	}
	if err := kube.Get(context.Background(), client.ObjectKey{Name: prefix}, &corev1.Namespace{}); !kerrors.IsNotFound(err) {
		t.Errorf("the run's namespace is still there: %v", err)
	}
}

// A ClusterProviderConfig create that fails other than for an existing name,
// after the server made it, is the run's when it carries the run's label; one
// without it is not.
func TestSetupOwnsAClusterProviderConfigItsFailedCreateMade(t *testing.T) {
	const prefix = "livecheck-88888888"
	for _, tc := range []struct {
		label string
		owned bool
	}{{prefix, true}, {"another-run", false}} {
		s, err := newScheme()
		if err != nil {
			t.Fatal(err)
		}
		kube := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
				if pc, ok := o.(*v1beta1.ClusterProviderConfig); ok {
					pc.Labels = map[string]string{runLabel: tc.label}
					if err := c.Create(ctx, pc, opts...); err != nil {
						return err
					}
					return kerrors.NewTimeoutError("the create's answer was lost", 1)
				}
				return c.Create(ctx, o, opts...)
			},
		}).Build()
		cfg, err := loadConfig(getenv(testVars), false)
		if err != nil {
			t.Fatal(err)
		}
		cfg.baseURL = testBaseURL
		var m made
		err = setupNamespace(context.Background(), kube, prefix, prefix, cfg, map[string]string{}, &m)
		if err == nil || m.clusterProviderConfig != tc.owned || !m.namespace {
			t.Errorf("label %q: setup = %+v, %v; want the namespace and ClusterProviderConfig owned %t, and the create's error",
				tc.label, m, err, tc.owned)
		}
	}
}

// With a base URL, the run removes its ClusterProviderConfig, finalizer and
// all, on every way out: a failure after the setup, a check's panic, and a
// panic in the run's own goroutine.
func TestRunRemovesItsClusterProviderConfigOnEveryExit(t *testing.T) {
	saved := onceChecks
	t.Cleanup(func() { onceChecks = saved })
	onceChecks = append(slices.Clone(saved), check{name: "panics", group: "panics",
		run: func(context.Context, *livecheck) { panic("a bug in a check") }})
	// hold puts the in-use finalizer on the run's ClusterProviderConfig, as
	// the provider does while resources name it.
	hold := func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
		if pc, ok := o.(*v1beta1.ClusterProviderConfig); ok {
			pc.Finalizers = []string{"in-use.crossplane.io"}
		}
		return c.Create(ctx, o, opts...)
	}
	for _, tc := range []struct {
		name  string
		only  string
		funcs interceptor.Funcs
	}{
		{name: "a failure", only: string(kCredential), funcs: interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
				if _, ok := o.(*v1alpha1.Vault); ok {
					return errors.New("the cluster refused the vault")
				}
				return hold(ctx, c, o, opts...)
			},
		}},
		{name: "a check's panic", only: "panics", funcs: interceptor.Funcs{Create: hold}},
		{name: "a panic in the run", only: "nothing", funcs: interceptor.Funcs{
			Create: hold,
			List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
				if _, ok := l.(*corev1.EventList); ok {
					panic("a bug in the scan")
				}
				return c.List(ctx, l, opts...)
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := newScheme()
			if err != nil {
				t.Fatal(err)
			}
			kube := fake.NewClientBuilder().WithScheme(s).WithObjects(theirs("default")).WithInterceptorFuncs(tc.funcs).Build()
			_, ws := newFakeWorkspace(t)
			vars := map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test", envOnly: tc.only, envBaseURL: testBaseURL}
			var out bytes.Buffer
			code := run(testContext(t), env{lookup: lookup(vars), out: &out,
				connect: func(context.Context, *config) (*session, error) {
					return &session{kube: kube, ws: ws, close: func() {}}, nil
				}}, false)
			if code != 1 {
				t.Errorf("run = %d, want 1; output:\n%s", code, out.String())
			}
			if !strings.Contains(out.String(), "removing ClusterProviderConfig livecheck-") {
				t.Errorf("the cleanup did not remove the ClusterProviderConfig:\n%s", out.String())
			}
			if got := clusterProviderConfigs(t, kube); !slices.Equal(got, []string{"default"}) {
				t.Errorf("ClusterProviderConfigs left: %v, want only the one the run did not make", got)
			}
		})
	}
}

// mergingClient decodes what Get reads into the caller's object without
// clearing it first, as a real API server's JSON decode into a reused object
// does: a map the object already holds keeps its keys. The fake client clears
// the object before it decodes, which would hide that.
type mergingClient struct{ client.Client }

func (c mergingClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	fresh, ok := obj.DeepCopyObject().(client.Object)
	if !ok {
		return errors.New("mergingClient: not a client.Object")
	}
	if err := c.Client.Get(ctx, key, fresh, opts...); err != nil {
		return err
	}
	b, err := json.Marshal(fresh)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, obj)
}

// A create that fails other than for an existing name (a timeout, say) while
// an object of that name, with no run label at all, is already there leaves
// that object not the run's, even when reading it back merges into a copy that
// carries the run's label. A run then fails with the create's error, and its
// cleanup leaves that object (and, for a namespace, what is in it) alone,
// without an error about a label, while still removing the namespace the run
// made.
func TestSetupDoesNotOwnAnUnlabelledObjectAfterAFailedCreate(t *testing.T) {
	const prefix = "livecheck-99999999"
	for _, tc := range []struct {
		name     string
		existing func() client.Object
		baseURL  string
		owned    func(made) bool
	}{
		{name: "namespace", existing: func() client.Object {
			return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: prefix}}
		}, owned: func(m made) bool { return m.namespace }},
		{name: "ClusterProviderConfig", existing: func() client.Object {
			return &v1beta1.ClusterProviderConfig{ObjectMeta: metav1.ObjectMeta{Name: prefix}}
		}, baseURL: testBaseURL, owned: func(m made) bool { return m.clusterProviderConfig }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// newKube is a cluster holding the unlabelled object, and in the
			// namespace a resource held by its finalizer, where the object's
			// create times out and Get merges as a server's decode does.
			newKube := func() client.Client {
				s, err := newScheme()
				if err != nil {
					t.Fatal(err)
				}
				held := &v1alpha1.Vault{ObjectMeta: metav1.ObjectMeta{Name: "theirs", Namespace: prefix,
					Finalizers: []string{"finalizer.managedresource.crossplane.io"}}}
				existing := tc.existing()
				return mergingClient{fake.NewClientBuilder().WithScheme(s).WithObjects(existing, held).
					WithInterceptorFuncs(interceptor.Funcs{
						Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
							if reflect.TypeOf(o) == reflect.TypeOf(existing) {
								return kerrors.NewTimeoutError("the create's answer was lost", 1)
							}
							return c.Create(ctx, o, opts...)
						},
					}).Build()}
			}

			kube := newKube()
			// The precondition: a decode into the run's own object keeps its label.
			probe := tc.existing()
			probe.SetLabels(map[string]string{runLabel: prefix})
			if err := kube.Get(context.Background(), client.ObjectKeyFromObject(probe), probe); err != nil ||
				probe.GetLabels()[runLabel] != prefix {
				t.Fatalf("mergingClient does not merge: %v, labels %v", err, probe.GetLabels())
			}
			cfg, err := loadConfig(getenv(testVars), false)
			if err != nil {
				t.Fatal(err)
			}
			cfg.baseURL = tc.baseURL
			var m made
			if err := setupNamespace(context.Background(), kube, prefix, prefix, cfg, map[string]string{}, &m); err == nil || tc.owned(m) {
				t.Fatalf("setup = %+v, %v; want the create's error and the %s not owned", m, err, tc.name)
			}

			// A whole run, on a cluster of its own in the same state.
			kube = newKube()
			_, ws := newFakeWorkspace(t)
			l := testRun(t, kube, ws, prefix)
			l.cfg.baseURL = tc.baseURL
			err = l.run(testContext(t))
			if err == nil || !strings.Contains(err.Error(), "the create's answer was lost") {
				t.Fatalf("run = %v, want the create's timeout", err)
			}
			if strings.Contains(err.Error(), "does not carry the run's label") {
				t.Errorf("the cleanup took the %s for the run's: %v", tc.name, err)
			}
			existing := tc.existing()
			if err := kube.Get(context.Background(), client.ObjectKeyFromObject(existing), existing); err != nil ||
				existing.GetDeletionTimestamp() != nil || len(existing.GetLabels()) != 0 {
				t.Errorf("the %s the run did not make was touched: %v, labels %v", tc.name, err, existing.GetLabels())
			}
			held := &v1alpha1.Vault{}
			heldErr := kube.Get(context.Background(), client.ObjectKey{Namespace: prefix, Name: "theirs"}, held)
			nsErr := kube.Get(context.Background(), client.ObjectKey{Name: prefix}, &corev1.Namespace{})
			if tc.name == "namespace" {
				if heldErr != nil || len(held.Finalizers) != 1 || held.DeletionTimestamp != nil {
					t.Errorf("the namespace's vault resource was touched: %v, finalizers %v", heldErr, held.Finalizers)
				}
			} else if !kerrors.IsNotFound(nsErr) {
				// The namespace is the run's: its cleanup removed it.
				t.Errorf("the run's namespace is still there: %v", nsErr)
			}
		})
	}
}

// A panic in the setup after it made the namespace still leaves the cleanup
// knowing the namespace is the run's: the cleanup removes it.
func TestSetupPanicStillCleansUpTheNamespace(t *testing.T) {
	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(s).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			if _, ok := o.(*corev1.Secret); ok {
				panic("a bug in the setup")
			}
			return c.Create(ctx, o, opts...)
		},
	}).Build()
	_, ws := newFakeWorkspace(t)
	vars := map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test", envOnly: "nothing"}
	var out bytes.Buffer
	code := run(testContext(t), env{lookup: lookup(vars), out: &out,
		connect: func(context.Context, *config) (*session, error) {
			return &session{kube: kube, ws: ws, close: func() {}}, nil
		}}, false)
	if code != 1 || !strings.Contains(out.String(), "panic: a bug in the setup") {
		t.Errorf("run = %d, want 1 and the panic printed:\n%s", code, out.String())
	}
	var nss corev1.NamespaceList
	if err := kube.List(context.Background(), &nss); err != nil || len(nss.Items) != 0 {
		t.Errorf("namespaces left: %v %v", nss.Items, err)
	}
}

// With a base URL, the preflight also lists ClusterProviderConfigs and dry-runs
// the create of the run's own, which makes nothing; a list it may not make, or
// a ClusterProviderConfig of the run's name already there, stops the run
// before it makes anything. Without a base URL it does neither.
func TestPreflightChecksTheClusterProviderConfig(t *testing.T) {
	const prefix = "livecheck-14141414"
	forbidCPCList := interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
			if _, ok := l.(*v1beta1.ClusterProviderConfigList); ok {
				return kerrors.NewForbidden(v1beta1.SchemeGroupVersion.WithResource("clusterproviderconfigs").GroupResource(), "", errors.New("no list"))
			}
			return c.List(ctx, l, opts...)
		},
	}
	forbidDryRun := func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
		if _, ok := o.(*v1beta1.ClusterProviderConfig); ok {
			return kerrors.NewForbidden(v1beta1.SchemeGroupVersion.WithResource("clusterproviderconfigs").GroupResource(), o.GetName(), errors.New("no create"))
		}
		return c.Create(ctx, o, opts...)
	}
	withBase := config{baseURL: testBaseURL}
	for _, tc := range []struct {
		name  string
		cfg   config
		objs  []client.Object
		funcs interceptor.Funcs
		want  string
		// dryRuns is how many dry-run creates of the run's
		// ClusterProviderConfig the preflight should make.
		dryRuns int
	}{
		{name: "base URL, all allowed", cfg: withBase, dryRuns: 1},
		{name: "base URL, list forbidden", cfg: withBase, funcs: forbidCPCList, want: "ClusterProviderConfigList"},
		{name: "base URL, name taken", cfg: withBase, objs: []client.Object{theirs(prefix)}, want: "already there"},
		{name: "base URL, create forbidden", cfg: withBase, funcs: interceptor.Funcs{Create: forbidDryRun},
			want: "dry run of the ClusterProviderConfig", dryRuns: 1},
		{name: "no base URL, list forbidden", funcs: forbidCPCList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := newScheme()
			if err != nil {
				t.Fatal(err)
			}
			funcs := tc.funcs
			next := funcs.Create
			dryRuns, writes := 0, 0
			funcs.Create = func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
				if _, ok := o.(*v1beta1.ClusterProviderConfig); ok && o.GetName() == prefix {
					if slices.Contains((&client.CreateOptions{}).ApplyOptions(opts).DryRun, metav1.DryRunAll) {
						dryRuns++
					} else {
						writes++
					}
				}
				if next != nil {
					return next(ctx, c, o, opts...)
				}
				return c.Create(ctx, o, opts...)
			}
			kube := fake.NewClientBuilder().WithScheme(s).WithObjects(tc.objs...).WithInterceptorFuncs(funcs).Build()
			err = preflight(context.Background(), kube, tc.cfg, prefix)
			if tc.want == "" && err != nil {
				t.Fatalf("preflight = %v, want nil", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("preflight = %v, want an error naming %q", err, tc.want)
			}
			if dryRuns != tc.dryRuns || writes != 0 {
				t.Errorf("%d dry-run creates and %d creates of ClusterProviderConfig %s, want %d and 0", dryRuns, writes, prefix, tc.dryRuns)
			}
			err = kube.Get(context.Background(), client.ObjectKey{Name: prefix}, &v1beta1.ClusterProviderConfig{})
			if len(tc.objs) == 0 && !kerrors.IsNotFound(err) {
				t.Errorf("after the preflight, ClusterProviderConfig %s: %v; the dry run made it", prefix, err)
			}
		})
	}
}
