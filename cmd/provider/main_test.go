// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// clearProviderEnvs unsets environment variables read by provider flags for the
// duration of t, so host environment variables cannot affect flag tests.
func clearProviderEnvs(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"LEADER_ELECTION",
		"LEADER_ELECTION_NAMESPACE",
		"WEBHOOK_PORT",
		"METRICS_BIND_ADDRESS",
		"CHANGELOGS_SOCKET_PATH",
		"ENABLE_CHANGE_LOGS",
		"ENABLE_SECRET_CACHE",
		"CERTS_DIR",
		"TLS_SERVER_CERTS_DIR",
		"WEBHOOK_TLS_CERT_DIR",
		"PROVIDER_DEBUG",
		"PROVIDER_SYNC",
		"PROVIDER_POLL",
		"PROVIDER_POLL_STATE_METRIC",
		"PROVIDER_MAX_RECONCILE_RATE",
	} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatalf("unset %s: %v", k, err)
		}
	}
}

func parseTestOptions(t *testing.T, args []string) (*providerOptions, error) {
	t.Helper()
	app, opts := newApp("provider")
	app.Terminate(nil)
	_, err := app.Parse(args)
	return opts, err
}

func TestFlagDefaults(t *testing.T) {
	clearProviderEnvs(t)

	opts, err := parseTestOptions(t, nil)
	if err != nil {
		t.Fatalf("parse default args: %v", err)
	}
	if !opts.leaderElection {
		t.Errorf("leaderElection = false, want true")
	}
	if opts.leaderElectionNamespace != "" {
		t.Errorf("leaderElectionNamespace = %q, want empty", opts.leaderElectionNamespace)
	}
	if opts.debug {
		t.Errorf("debug = true, want false")
	}
	if opts.syncPeriod != time.Hour {
		t.Errorf("syncPeriod = %s, want 1h", opts.syncPeriod)
	}
	if opts.pollInterval != 5*time.Minute {
		t.Errorf("pollInterval = %s, want 5m", opts.pollInterval)
	}
	if opts.pollStateMetricInterval != 5*time.Second {
		t.Errorf("pollStateMetricInterval = %s, want 5s", opts.pollStateMetricInterval)
	}
	if opts.maxReconcileRate != 10 {
		t.Errorf("maxReconcileRate = %d, want 10", opts.maxReconcileRate)
	}
	if opts.webhookPort != 9443 {
		t.Errorf("webhookPort = %d, want 9443", opts.webhookPort)
	}
	if opts.metricsBindAddress != ":8080" {
		t.Errorf("metricsBindAddress = %q, want %q", opts.metricsBindAddress, ":8080")
	}
	if opts.enableChangeLogs {
		t.Errorf("enableChangeLogs = true, want false")
	}
	if !opts.enableSecretCache {
		t.Errorf("enableSecretCache = false, want true")
	}
	if opts.certsDir != tlsServerCertDir {
		t.Errorf("certsDir = %q, want %q", opts.certsDir, tlsServerCertDir)
	}
	if opts.certsDirSet {
		t.Errorf("certsDirSet = true, want false")
	}
}

func TestLeaderElectionFlagsAndEnv(t *testing.T) {
	cases := []struct {
		name    string
		env     string
		setEnv  bool
		args    []string
		want    bool
		wantErr bool
	}{
		{
			name: "default enabled",
			want: true,
		},
		{
			name: "cli disables with --no-leader-election",
			args: []string{"--no-leader-election"},
			want: false,
		},
		{
			name: "cli enables with --leader-election",
			args: []string{"--leader-election"},
			want: true,
		},
		{
			name: "cli enables with -l",
			args: []string{"-l"},
			want: true,
		},
		{
			name:   "env disables with LEADER_ELECTION=false",
			env:    "false",
			setEnv: true,
			want:   false,
		},
		{
			name:   "env enables with LEADER_ELECTION=true",
			env:    "true",
			setEnv: true,
			want:   true,
		},
		{
			name:   "cli --leader-election overrides LEADER_ELECTION=false",
			env:    "false",
			setEnv: true,
			args:   []string{"--leader-election"},
			want:   true,
		},
		{
			name:   "cli -l overrides LEADER_ELECTION=false",
			env:    "false",
			setEnv: true,
			args:   []string{"-l"},
			want:   true,
		},
		{
			name:   "cli --no-leader-election overrides LEADER_ELECTION=true",
			env:    "true",
			setEnv: true,
			args:   []string{"--no-leader-election"},
			want:   false,
		},
		{
			name:    "kingpin rejects --leader-election=false",
			args:    []string{"--leader-election=false"},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnvs(t)
			if tc.setEnv {
				t.Setenv("LEADER_ELECTION", tc.env)
			}

			opts, err := parseTestOptions(t, tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected parse error for args %v, got nil", tc.args)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if opts.leaderElection != tc.want {
				t.Errorf("leaderElection = %t, want %t", opts.leaderElection, tc.want)
			}
		})
	}
}

func TestLeaderElectionNamespaceFlagsAndEnv(t *testing.T) {
	cases := []struct {
		name   string
		env    string
		setEnv bool
		args   []string
		want   string
	}{
		{
			name: "default empty for in-cluster detection",
			want: "",
		},
		{
			name:   "env sets namespace",
			env:    "crossplane-system",
			setEnv: true,
			want:   "crossplane-system",
		},
		{
			name: "cli sets namespace",
			args: []string{"--leader-election-namespace=custom-ns"},
			want: "custom-ns",
		},
		{
			name:   "cli overrides env",
			env:    "crossplane-system",
			setEnv: true,
			args:   []string{"--leader-election-namespace=custom-ns"},
			want:   "custom-ns",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnvs(t)
			if tc.setEnv {
				t.Setenv("LEADER_ELECTION_NAMESPACE", tc.env)
			}

			opts, err := parseTestOptions(t, tc.args)
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if opts.leaderElectionNamespace != tc.want {
				t.Errorf("leaderElectionNamespace = %q, want %q", opts.leaderElectionNamespace, tc.want)
			}
		})
	}
}

func TestResolveCertsDir(t *testing.T) {
	t.Run("explicit empty certs-dir is preserved over env vars", func(t *testing.T) {
		clearProviderEnvs(t)
		opts, err := parseTestOptions(t, []string{"--certs-dir="})
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		opts.resolveCertsDir(func(k string) string {
			if k == tlsServerCertDirEnvVar {
				return "/from/env"
			}
			return ""
		})
		if opts.certsDir != "" {
			t.Errorf("certsDir = %q, want empty", opts.certsDir)
		}
	})

	t.Run("falls back to TLS_SERVER_CERTS_DIR then WEBHOOK_TLS_CERT_DIR", func(t *testing.T) {
		clearProviderEnvs(t)
		opts, err := parseTestOptions(t, nil)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		opts.resolveCertsDir(func(k string) string {
			if k == tlsServerCertDirEnvVar {
				return "/tls/xp"
			}
			if k == webhookTLSCertDirEnvVar {
				return "/tls/legacy"
			}
			return ""
		})
		if opts.certsDir != "/tls/xp" {
			t.Errorf("certsDir = %q, want %q", opts.certsDir, "/tls/xp")
		}
	})
}

func TestNewManagerOptions(t *testing.T) {
	clearProviderEnvs(t)
	scheme := runtime.NewScheme()

	opts, err := parseTestOptions(t, nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	mgrOpts := newManagerOptions(scheme, opts)

	if !mgrOpts.LeaderElection {
		t.Errorf("LeaderElection = false, want true")
	}
	if !mgrOpts.LeaderElectionReleaseOnCancel {
		t.Errorf("LeaderElectionReleaseOnCancel = false, want true")
	}
	if mgrOpts.LeaderElectionID != leaderElectionID {
		t.Errorf("LeaderElectionID = %q, want %q", mgrOpts.LeaderElectionID, leaderElectionID)
	}
	if mgrOpts.LeaderElectionNamespace != "" {
		t.Errorf("LeaderElectionNamespace = %q, want empty", mgrOpts.LeaderElectionNamespace)
	}
	if mgrOpts.LeaderElectionResourceLock != resourcelock.LeasesResourceLock {
		t.Errorf("LeaderElectionResourceLock = %q, want %q", mgrOpts.LeaderElectionResourceLock, resourcelock.LeasesResourceLock)
	}
	if mgrOpts.LeaseDuration == nil || *mgrOpts.LeaseDuration != leaseDuration {
		t.Errorf("LeaseDuration = %v, want %s", mgrOpts.LeaseDuration, leaseDuration)
	}
	if mgrOpts.RenewDeadline == nil || *mgrOpts.RenewDeadline != renewDeadline {
		t.Errorf("RenewDeadline = %v, want %s", mgrOpts.RenewDeadline, renewDeadline)
	}
	if mgrOpts.WebhookServer == nil {
		t.Errorf("WebhookServer = nil, want non-nil")
	}
	if mgrOpts.Client.Cache != nil {
		t.Errorf("Client.Cache = %+v, want nil when enableSecretCache=true", mgrOpts.Client.Cache)
	}

	optsOff, err := parseTestOptions(t, []string{
		"--no-leader-election",
		"--leader-election-namespace=crossplane-system",
		"--no-enable-secret-cache",
	})
	if err != nil {
		t.Fatalf("parse overrides: %v", err)
	}
	mgrOptsOff := newManagerOptions(scheme, optsOff)
	if mgrOptsOff.LeaderElection {
		t.Errorf("LeaderElection = true, want false")
	}
	if mgrOptsOff.LeaderElectionReleaseOnCancel {
		t.Errorf("LeaderElectionReleaseOnCancel = true, want false")
	}
	if mgrOptsOff.LeaderElectionNamespace != "crossplane-system" {
		t.Errorf("LeaderElectionNamespace = %q, want %q", mgrOptsOff.LeaderElectionNamespace, "crossplane-system")
	}
	if mgrOptsOff.Client.Cache == nil || len(mgrOptsOff.Client.Cache.DisableFor) != 1 {
		t.Fatalf("Client.Cache.DisableFor = %+v, want 1 entry (*corev1.Secret)", mgrOptsOff.Client.Cache)
	}
	if _, ok := mgrOptsOff.Client.Cache.DisableFor[0].(*corev1.Secret); !ok {
		t.Errorf("Client.Cache.DisableFor[0] = %T, want *corev1.Secret", mgrOptsOff.Client.Cache.DisableFor[0])
	}
}

func TestLeaderElectionReleaseOnCancel(t *testing.T) {
	scheme := runtime.NewScheme()
	cases := []struct {
		name   string
		env    string
		setEnv bool
		args   []string
		want   bool
	}{
		{
			name: "enabled by default",
			want: true,
		},
		{
			name: "disabled with --no-leader-election",
			args: []string{"--no-leader-election"},
			want: false,
		},
		{
			name:   "disabled with LEADER_ELECTION=false",
			env:    "false",
			setEnv: true,
			want:   false,
		},
		{
			name:   "enabled when cli overrides LEADER_ELECTION=false",
			env:    "false",
			setEnv: true,
			args:   []string{"--leader-election"},
			want:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearProviderEnvs(t)
			if tc.setEnv {
				t.Setenv("LEADER_ELECTION", tc.env)
			}
			opts, err := parseTestOptions(t, tc.args)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			mgrOpts := newManagerOptions(scheme, opts)
			if mgrOpts.LeaderElection != tc.want {
				t.Errorf("LeaderElection = %t, want %t", mgrOpts.LeaderElection, tc.want)
			}
			if mgrOpts.LeaderElectionReleaseOnCancel != tc.want {
				t.Errorf("LeaderElectionReleaseOnCancel = %t, want %t", mgrOpts.LeaderElectionReleaseOnCancel, tc.want)
			}
		})
	}
}

func TestOutOfClusterHostArgs(t *testing.T) {
	clearProviderEnvs(t)

	// Matches test/e2e/provider_test.go providerArgs.
	opts, err := parseTestOptions(t, []string{
		"--poll=10s",
		"--debug",
		"--no-leader-election",
		"--certs-dir=",
		"--metrics-bind-address=0",
	})
	if err != nil {
		t.Fatalf("parse out-of-cluster args: %v", err)
	}
	if opts.leaderElection {
		t.Errorf("leaderElection = true, want false")
	}
	if opts.pollInterval != 10*time.Second {
		t.Errorf("pollInterval = %s, want 10s", opts.pollInterval)
	}
	if !opts.debug {
		t.Errorf("debug = false, want true")
	}
	if opts.certsDir != "" {
		t.Errorf("certsDir = %q, want empty", opts.certsDir)
	}
	if opts.metricsBindAddress != "0" {
		t.Errorf("metricsBindAddress = %q, want %q", opts.metricsBindAddress, "0")
	}
}

type fakeSARClient struct {
	client.Writer
	respond func(ctx context.Context, sar *authv1.SelfSubjectAccessReview) error
}

func (f *fakeSARClient) Create(ctx context.Context, obj client.Object, _ ...client.CreateOption) error {
	sar, ok := obj.(*authv1.SelfSubjectAccessReview)
	if !ok {
		return errors.New("unexpected object type; expected *authv1.SelfSubjectAccessReview")
	}
	return f.respond(ctx, sar)
}

func TestWaitForCanWatchCRD(t *testing.T) {
	t.Run("immediate allow performs one check without sleeping", func(t *testing.T) {
		var verbs []string
		fc := &fakeSARClient{
			respond: func(_ context.Context, sar *authv1.SelfSubjectAccessReview) error {
				attrs := sar.Spec.ResourceAttributes
				if attrs == nil || attrs.Group != "apiextensions.k8s.io" || attrs.Resource != "customresourcedefinitions" {
					t.Fatalf("unexpected ResourceAttributes: %+v", attrs)
				}
				verbs = append(verbs, attrs.Verb)
				sar.Status.Allowed = true
				return nil
			},
		}

		// Large interval/timeout proves no sleep occurred.
		allowed, err := waitForCanWatchCRD(context.Background(), fc, time.Hour, time.Hour)
		if err != nil {
			t.Fatalf("waitForCanWatchCRD() error = %v, want nil", err)
		}
		if !allowed {
			t.Fatalf("waitForCanWatchCRD() = false, want true")
		}
		wantVerbs := []string{"get", "list", "watch"}
		if !reflect.DeepEqual(verbs, wantVerbs) {
			t.Errorf("checked verbs = %v, want %v", verbs, wantVerbs)
		}
	})

	t.Run("transient deny then allow on retry", func(t *testing.T) {
		// Simulate crossplane-rbac-manager creating the ClusterRole after two
		// denied checks (first denies "get", second denies "watch", third allows all).
		attempts := 0
		fc := &fakeSARClient{
			respond: func(_ context.Context, sar *authv1.SelfSubjectAccessReview) error {
				verb := sar.Spec.ResourceAttributes.Verb
				if verb == "get" {
					attempts++
				}
				switch attempts {
				case 1:
					sar.Status.Allowed = false
				case 2:
					sar.Status.Allowed = verb != "watch"
				default:
					sar.Status.Allowed = true
				}
				return nil
			},
		}

		allowed, err := waitForCanWatchCRD(context.Background(), fc, 5*time.Second, time.Millisecond)
		if err != nil {
			t.Fatalf("waitForCanWatchCRD() error = %v, want nil", err)
		}
		if !allowed {
			t.Fatalf("waitForCanWatchCRD() = false, want true")
		}
		if attempts != 3 {
			t.Errorf("attempts = %d, want 3", attempts)
		}
	})

	t.Run("transient API error then allow on retry", func(t *testing.T) {
		transientErr := errors.New("apiserver temporarily unavailable")
		attempts := 0
		fc := &fakeSARClient{
			respond: func(_ context.Context, sar *authv1.SelfSubjectAccessReview) error {
				if sar.Spec.ResourceAttributes.Verb == "get" {
					attempts++
				}
				if attempts <= 2 {
					return transientErr
				}
				sar.Status.Allowed = true
				return nil
			},
		}

		allowed, err := waitForCanWatchCRD(context.Background(), fc, 5*time.Second, time.Millisecond)
		if err != nil {
			t.Fatalf("waitForCanWatchCRD() error = %v, want nil", err)
		}
		if !allowed {
			t.Fatalf("waitForCanWatchCRD() = false, want true")
		}
		if attempts != 3 {
			t.Errorf("attempts = %d, want 3", attempts)
		}
	})

	t.Run("persistent API error returns error after timeout", func(t *testing.T) {
		wantErr := errors.New("apiserver unreachable")
		calls := 0
		fc := &fakeSARClient{
			respond: func(_ context.Context, _ *authv1.SelfSubjectAccessReview) error {
				calls++
				return wantErr
			},
		}

		allowed, err := waitForCanWatchCRD(context.Background(), fc, 30*time.Millisecond, time.Millisecond)
		if !errors.Is(err, wantErr) {
			t.Fatalf("waitForCanWatchCRD() error = %v, want wrapping %v", err, wantErr)
		}
		if allowed {
			t.Fatalf("waitForCanWatchCRD() = true, want false")
		}
		if calls < 2 {
			t.Errorf("calls = %d, want >= 2 (initial check plus at least one retry)", calls)
		}
	})

	t.Run("hung SAR create honors timeout cap", func(t *testing.T) {
		fc := &fakeSARClient{
			respond: func(ctx context.Context, _ *authv1.SelfSubjectAccessReview) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}

		start := time.Now()
		allowed, err := waitForCanWatchCRD(context.Background(), fc, 30*time.Millisecond, time.Millisecond)
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waitForCanWatchCRD() error = %v, want wrapping %v", err, context.DeadlineExceeded)
		}
		if allowed {
			t.Fatalf("waitForCanWatchCRD() = true, want false")
		}
		if elapsed > 2*time.Second {
			t.Errorf("hung SAR took %s, expected timeout cap ~30ms", elapsed)
		}
	})

	t.Run("persistent deny returns false nil after timeout", func(t *testing.T) {
		calls := 0
		fc := &fakeSARClient{
			respond: func(_ context.Context, sar *authv1.SelfSubjectAccessReview) error {
				calls++
				sar.Status.Allowed = false
				return nil
			},
		}

		allowed, err := waitForCanWatchCRD(context.Background(), fc, 30*time.Millisecond, time.Millisecond)
		if err != nil {
			t.Fatalf("waitForCanWatchCRD() error = %v, want nil", err)
		}
		if allowed {
			t.Fatalf("waitForCanWatchCRD() = true, want false")
		}
		if calls < 2 {
			t.Errorf("calls = %d, want >= 2 (initial check plus at least one retry)", calls)
		}
	})

	t.Run("parent context cancellation returns context.Canceled", func(t *testing.T) {
		t.Run("canceled during denied check", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			calls := 0
			fc := &fakeSARClient{
				respond: func(_ context.Context, sar *authv1.SelfSubjectAccessReview) error {
					calls++
					sar.Status.Allowed = false
					cancel()
					return nil
				},
			}

			allowed, err := waitForCanWatchCRD(ctx, fc, time.Hour, time.Hour)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waitForCanWatchCRD() error = %v, want %v", err, context.Canceled)
			}
			if allowed {
				t.Fatalf("waitForCanWatchCRD() = true, want false")
			}
			if calls != 1 {
				t.Errorf("calls = %d, want 1", calls)
			}
		})

		t.Run("canceled during hung SAR create", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			started := make(chan struct{})
			fc := &fakeSARClient{
				respond: func(callCtx context.Context, _ *authv1.SelfSubjectAccessReview) error {
					close(started)
					<-callCtx.Done()
					return callCtx.Err()
				},
			}

			go func() {
				<-started
				cancel()
			}()

			allowed, err := waitForCanWatchCRD(ctx, fc, time.Hour, time.Hour)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waitForCanWatchCRD() error = %v, want %v", err, context.Canceled)
			}
			if allowed {
				t.Fatalf("waitForCanWatchCRD() = true, want false")
			}
		})

		t.Run("canceled while waiting for next retry tick", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			firstDone := make(chan struct{})
			fc := &fakeSARClient{
				respond: func(_ context.Context, _ *authv1.SelfSubjectAccessReview) error {
					close(firstDone)
					return errors.New("transient error")
				},
			}

			go func() {
				<-firstDone
				time.Sleep(5 * time.Millisecond)
				cancel()
			}()

			allowed, err := waitForCanWatchCRD(ctx, fc, time.Hour, time.Hour)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waitForCanWatchCRD() error = %v, want %v", err, context.Canceled)
			}
			if allowed {
				t.Fatalf("waitForCanWatchCRD() = true, want false")
			}
		})
	})
}
