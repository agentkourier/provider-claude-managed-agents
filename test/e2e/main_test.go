// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

// Package e2e runs the provider's generated controllers against a kind
// cluster and the fake Managed Agents API. The cluster, provider-cma-e2e,
// holds only the CRDs; the provider and the fake run on the host, in this
// test process (the fake) and as a child process (the provider), so no
// image is built. Run it with make e2e.
package e2e

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

// clusterName is the only kind cluster this test creates or touches.
const clusterName = "provider-cma-e2e"

// poll is the provider's --poll; settling waits for three of them.
const poll = 10 * time.Second

// Fake values. None is a real credential, and each is kept below 3.2 bits of
// entropy per character so a secret scanner does not take it for one; each
// must never appear in a managed resource, an event or the provider's log. No
// value is a substring of another, so the scan names the one it found.
const (
	fakeAPIKey        = "sk-ant-api03-fake-0000-0000-0000-0000"
	fakeClusterAPIKey = "sk-ant-api03-fake-2222-2222-2222-2222"
	fakeTokenV1       = "fake-bearer-1111-1111"
	fakeTokenV2       = "fake-bearer-2222-2222"
	fakeMCPURL        = "https://mcp.invalid/0000-0000-0000-0000-0000"
	// The agent's MCP server URLs, which upstream marks sensitive.
	fakeAgentMCPURL    = "https://mcp.invalid/1111-1111-1111-1111-1111"
	fakeAgentMCPURLTwo = "https://mcp.invalid/2222-2222-2222-2222-2222"
	// The MCP server URL of an agent made outside the provider and adopted.
	fakeAdoptedMCPURL    = "https://mcp.invalid/4444-4444-4444-4444-4444"
	fakeAdoptedMCPURLTwo = "https://mcp.invalid/5555-5555-5555-5555-5555"
	// An OAuth credential's values.
	fakeAccessToken   = "fake-access-0000-0000"
	fakeRefreshToken  = "fake-refresh-0000-0000"
	fakeRefreshTwo    = "fake-refresh-2222-2222"
	fakeTokenEndpoint = "https://auth.invalid/0000-0000-0000-0000-0000"
	// An environment variable credential's value.
	fakeSecretValue = "fake-value-0000-0000"
	// The values the fake echoes back in a refusal.
	fakeEchoToken    = "fake-echoed-0000-0000"
	fakeEchoTokenTwo = "fake-echoed-2222-2222"
	fakeEchoMCPURL   = "https://mcp.invalid/3333-3333-3333-3333-3333"

	credsSecret  = "provider-creds"
	providerConf = "fake"
)

// credentialMCPURL is the MCP server URL of the static bearer or OAuth
// credential named name. The API holds one credential per MCP server URL in a
// vault, so each credential has its own: fakeMCPURL and the name. The scan
// for fakeMCPURL finds every one of them.
func credentialMCPURL(name string) string { return fakeMCPURL + "/" + name }

// fakeSecrets names every fake value noSecretLeaks looks for.
var fakeSecrets = map[string]string{
	"API key": fakeAPIKey, "cluster API key": fakeClusterAPIKey,
	"token v1": fakeTokenV1, "token v2": fakeTokenV2, "MCP URL": fakeMCPURL,
	"agent MCP URL": fakeAgentMCPURL, "agent MCP URL two": fakeAgentMCPURLTwo, "adopted MCP URL": fakeAdoptedMCPURL,
	"adopted MCP URL two": fakeAdoptedMCPURLTwo,
	"access token":        fakeAccessToken, "refresh token": fakeRefreshToken, "refresh token two": fakeRefreshTwo,
	"token endpoint": fakeTokenEndpoint, "secret value": fakeSecretValue,
	"echoed token": fakeEchoToken, "echoed token two": fakeEchoTokenTwo, "echoed MCP URL": fakeEchoMCPURL,
}

// suite is the state the tests share.
type suite struct {
	kube      client.Client
	api       *fakeapi.Server
	apiURL    string
	provider  *providerProcess
	artifacts string
	ns        string
}

var e2e suite

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx := context.Background()
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	e2e.artifacts = os.Getenv("E2E_ARTIFACTS")
	if e2e.artifacts == "" {
		e2e.artifacts = filepath.Join(root, ".cache", "e2e")
	}
	if err := os.MkdirAll(e2e.artifacts, 0o750); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	clusterDir, err := clusterStateDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	unlock, err := lockCluster(clusterDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer unlock()
	e2e.provider = &providerProcess{
		bin:     filepath.Join(e2e.artifacts, "provider"),
		logPath: filepath.Join(e2e.artifacts, "provider.log"), pidPath: filepath.Join(clusterDir, "provider.pid"),
	}
	if err := e2e.provider.stopLeftover(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	kubeconfig, err := ensureCluster(ctx, root, e2e.artifacts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cluster:", err)
		return 1
	}
	if e2e.kube, err = newKubeClient(kubeconfig); err != nil {
		fmt.Fprintln(os.Stderr, "kube client:", err)
		return 1
	}
	if err := removeOldRuns(ctx, e2e.kube); err != nil {
		fmt.Fprintln(os.Stderr, "removing an earlier run's namespaces:", err)
		return 1
	}

	fakeLog, err := os.Create(filepath.Join(e2e.artifacts, "fakeapi.log"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = fakeLog.Close() }()
	var logMu sync.Mutex
	e2e.api = fakeapi.New(fakeapi.WithRequestHook(func(r fakeapi.Request) {
		logMu.Lock()
		defer logMu.Unlock()
		_, _ = fmt.Fprintf(fakeLog, "%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), r)
	}))
	// The request hook logs an unexpected request too (marked so); TestE2E
	// and the check after m.Run fail the run on any.
	srv := httptest.NewServer(e2e.api)
	defer srv.Close()
	e2e.apiURL = srv.URL

	bin := e2e.provider.bin
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/provider")
	build.Dir, build.Stdout, build.Stderr = root, os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building the provider:", err)
		return 1
	}
	e2e.provider.kubeconfig = kubeconfig
	if err := e2e.provider.truncateLog(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := e2e.provider.start(); err != nil {
		fmt.Fprintln(os.Stderr, "starting the provider:", err)
		return 1
	}
	defer e2e.provider.stop()

	e2e.ns = fmt.Sprintf("e2e-%d", time.Now().Unix())
	if err := setupNamespace(ctx, e2e.kube, e2e.ns, e2e.apiURL); err != nil {
		fmt.Fprintln(os.Stderr, "namespace:", err)
		return 1
	}
	code := m.Run()
	if u := unexpectedRequests(); len(u) > 0 {
		fmt.Fprintf(os.Stderr, "the fake API had %d requests no route serves: %v\n", len(u), u)
		code = 1
	}
	if code != 0 {
		fmt.Fprintf(os.Stderr, "artifacts (provider log, fake API log): %s\n", e2e.artifacts)
	}
	// Stopped before the cleanup, so it cannot act on what the cleanup
	// strips.
	e2e.provider.stop()
	if os.Getenv("E2E_KEEP") == "" {
		if err := removeOldRuns(ctx, e2e.kube); err != nil {
			fmt.Fprintln(os.Stderr, "cleanup:", err)
		}
	}
	return code
}

func repoRoot() (string, error) {
	out, err := exec.CommandContext(context.Background(), "go", "env", "GOMOD").Output()
	if err != nil {
		return "", fmt.Errorf("go env GOMOD: %w", err)
	}
	return filepath.Dir(strings.TrimSpace(string(out))), nil
}

// ensureCluster creates the kind cluster if it is missing, applies the
// CRDs, and returns the path of a kubeconfig for it.
func ensureCluster(ctx context.Context, root, dir string) (string, error) {
	out, err := exec.CommandContext(ctx, "kind", "get", "clusters").Output()
	if err != nil {
		return "", fmt.Errorf("kind get clusters: %w", err)
	}
	path := filepath.Join(dir, "kubeconfig")
	if !slices.Contains(strings.Fields(string(out)), clusterName) {
		// --kubeconfig: kind writes the new context there, not into
		// ~/.kube/config, and does not change the current context.
		create := exec.CommandContext(ctx, "kind", "create", "cluster", "--name", clusterName, "--wait", "120s",
			"--kubeconfig", path)
		create.Stdout, create.Stderr = os.Stdout, os.Stderr
		if err := create.Run(); err != nil {
			return "", fmt.Errorf("kind create cluster: %w", err)
		}
	}
	kc, err := exec.CommandContext(ctx, "kind", "get", "kubeconfig", "--name", clusterName).Output()
	if err != nil {
		return "", fmt.Errorf("kind get kubeconfig: %w", err)
	}
	if err := os.WriteFile(path, kc, 0o600); err != nil {
		return "", err
	}
	for _, args := range [][]string{
		{"apply", "--server-side", "--force-conflicts", "-f", filepath.Join(root, "package", "crds")},
		{"wait", "--for", "condition=Established", "--timeout", "60s", "-f", filepath.Join(root, "package", "crds")},
	} {
		cmd := exec.CommandContext(ctx, "kubectl", append([]string{"--kubeconfig", path}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("kubectl %s: %w: %s", args[0], err, out)
		}
	}
	return path, nil
}

func newKubeClient(kubeconfig string) (client.Client, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return nil, err
	}
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, err
	}
	if err := namespaced.AddToScheme(s); err != nil {
		return nil, err
	}
	return client.New(cfg, client.Options{Scheme: s})
}

// runLabel marks the namespaces, ClusterProviderConfigs and admission
// policies and bindings this test makes, so a later run can remove
// what an earlier one left.
const runLabel = "e2e.agentkourier.dev/provider-cma"

// removeOldRuns deletes every namespace, ClusterProviderConfig and admission
// policy and binding this test made, after stripping the finalizers that would
// hold them: the managed resources', the ProviderConfigs' and
// ProviderConfigUsages' in each namespace, and the ClusterProviderConfigs'. No
// provider has to be running (the run stops its own first), and no API call is
// made for them.
func removeOldRuns(ctx context.Context, kube client.Client) error {
	var vapbs admissionregistrationv1.ValidatingAdmissionPolicyBindingList
	if err := kube.List(ctx, &vapbs, client.HasLabels{runLabel}); err != nil {
		return err
	}
	for i := range vapbs.Items {
		if err := client.IgnoreNotFound(kube.Delete(ctx, &vapbs.Items[i])); err != nil {
			return err
		}
	}
	var vaps admissionregistrationv1.ValidatingAdmissionPolicyList
	if err := kube.List(ctx, &vaps, client.HasLabels{runLabel}); err != nil {
		return err
	}
	for i := range vaps.Items {
		if err := client.IgnoreNotFound(kube.Delete(ctx, &vaps.Items[i])); err != nil {
			return err
		}
	}
	var cpcs v1beta1.ClusterProviderConfigList
	if err := kube.List(ctx, &cpcs, client.HasLabels{runLabel}); err != nil {
		return err
	}
	for i := range cpcs.Items {
		if err := stripAndDelete(ctx, kube, &cpcs.Items[i]); err != nil {
			return err
		}
	}
	var nss corev1.NamespaceList
	if err := kube.List(ctx, &nss, client.HasLabels{runLabel}); err != nil {
		return err
	}
	for _, ns := range nss.Items {
		var objs []client.Object
		for _, l := range managedLists() {
			if err := kube.List(ctx, l, client.InNamespace(ns.Name)); err != nil {
				return err
			}
			for _, mg := range items(l) {
				objs = append(objs, mg)
			}
		}
		var pcus v1beta1.ProviderConfigUsageList
		if err := kube.List(ctx, &pcus, client.InNamespace(ns.Name)); err != nil {
			return err
		}
		for i := range pcus.Items {
			objs = append(objs, &pcus.Items[i])
		}
		var pcs v1beta1.ProviderConfigList
		if err := kube.List(ctx, &pcs, client.InNamespace(ns.Name)); err != nil {
			return err
		}
		for i := range pcs.Items {
			objs = append(objs, &pcs.Items[i])
		}
		for _, o := range objs {
			if err := strip(ctx, kube, o); err != nil {
				return err
			}
		}
		if err := client.IgnoreNotFound(kube.Delete(ctx, &ns)); err != nil {
			return err
		}
	}
	return nil
}

// strip removes o's finalizers.
func strip(ctx context.Context, kube client.Client, o client.Object) error {
	if len(o.GetFinalizers()) == 0 {
		return nil
	}
	patch := client.MergeFrom(o.DeepCopyObject().(client.Object))
	o.SetFinalizers(nil)
	return client.IgnoreNotFound(kube.Patch(ctx, o, patch))
}

// stripAndDelete removes o's finalizers and deletes it.
func stripAndDelete(ctx context.Context, kube client.Client, o client.Object) error {
	if err := strip(ctx, kube, o); err != nil {
		return err
	}
	return client.IgnoreNotFound(kube.Delete(ctx, o))
}

// clusterStateDir is the directory that holds the run lock and the running
// provider's PID file for the cluster: under the user's cache directory
// (os.UserCacheDir), named after the cluster. It is the same for every
// checkout and worktree and does not move with TMPDIR, so every run against
// the cluster takes the same lock and finds any run's leftover provider.
func clusterStateDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("finding the user cache directory for the run lock: %w", err)
	}
	dir := filepath.Join(cache, "provider-claude-managed-agents", "e2e", clusterName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("creating %s: %w", dir, err)
	}
	return dir, nil
}

// lockCluster takes an exclusive lock on the cluster for this run, so two
// runs at once, from any checkout, fail fast instead of acting on each
// other's resources. The lock is the file run.lock in dir, and the kernel
// releases it when the process ends however it ends.
func lockCluster(dir string) (unlock func(), err error) {
	path := filepath.Join(dir, "run.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the run lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("another e2e run against %s holds %s; wait for it to finish: %w", clusterName, path, err)
	}
	return func() { _ = f.Close() }, nil
}

// unexpectedRequests returns the fake's log records of requests no route
// serves.
func unexpectedRequests() []string {
	var out []string
	for _, r := range e2e.api.Requests() {
		if r.Unexpected {
			out = append(out, r.String())
		}
	}
	return out
}
