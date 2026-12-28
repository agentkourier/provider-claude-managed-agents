// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Command provider runs the Crossplane provider for Claude Managed Agents. The
// Anthropic Terraform provider runs in process; no Terraform CLI is used.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/alecthomas/kingpin/v2"
	changelogsv1alpha1 "github.com/crossplane/crossplane-runtime/v2/apis/changelogs/proto/v1alpha1"
	xpcontroller "github.com/crossplane/crossplane-runtime/v2/pkg/controller"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/gate"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/customresourcesgate"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/statemetrics"
	tjcontroller "github.com/crossplane/upjet/v2/pkg/controller"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/leaderelection/resourcelock"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	clientgoscheme "k8s.io/client-go/kubernetes/scheme"

	apisNamespaced "github.com/agentkourier/provider-claude-managed-agents/apis/namespaced"
	"github.com/agentkourier/provider-claude-managed-agents/config"
	"github.com/agentkourier/provider-claude-managed-agents/internal/clients"
	controllerNamespaced "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced"
	"github.com/agentkourier/provider-claude-managed-agents/internal/features"
	"github.com/agentkourier/provider-claude-managed-agents/internal/version"
)

const (
	webhookTLSCertDirEnvVar = "WEBHOOK_TLS_CERT_DIR"
	tlsServerCertDirEnvVar  = "TLS_SERVER_CERTS_DIR"
	certsDirEnvVar          = "CERTS_DIR"
	tlsServerCertDir        = "/tls/server"

	leaderElectionID = "crossplane-leader-election-provider-claude-managed-agents"
	leaseDuration    = 60 * time.Second
	renewDeadline    = 50 * time.Second

	safeStartRBACTimeout      = 15 * time.Second
	safeStartRBACPollInterval = 500 * time.Millisecond
)

type providerOptions struct {
	debug                   bool
	syncPeriod              time.Duration
	pollInterval            time.Duration
	pollStateMetricInterval time.Duration
	leaderElection          bool
	leaderElectionNamespace string
	maxReconcileRate        int
	webhookPort             int
	metricsBindAddress      string
	changelogsSocketPath    string
	enableChangeLogs        bool
	enableSecretCache       bool
	certsDir                string
	certsDirSet             bool
}

func newApp(name string) (*kingpin.Application, *providerOptions) {
	opts := &providerOptions{}
	app := kingpin.New(name, "Crossplane provider for Claude Managed Agents").DefaultEnvars()

	app.Flag("debug", "Run with debug logging.").Short('d').BoolVar(&opts.debug)
	app.Flag("sync", "Controller manager sync period such as 300ms, 1.5h, or 2h45m").Short('s').Default("1h").DurationVar(&opts.syncPeriod)
	app.Flag("poll", "Poll interval controls how often an individual resource should be checked for drift.").Default("5m").DurationVar(&opts.pollInterval)
	app.Flag("poll-state-metric", "State metric recording interval").Default("5s").DurationVar(&opts.pollStateMetricInterval)
	// Leader election defaults to true because resource creates are
	// non-idempotent (IdentifierFromProvider with synchronous creates): two
	// concurrent replicas (e.g. when scaled above 1 or during a provider
	// revision upgrade overlap) could otherwise create duplicate remote
	// Anthropic objects. In-cluster, Crossplane's RBAC manager grants Lease
	// permissions to the provider ServiceAccount and controller-runtime detects
	// the pod namespace from /var/run/secrets/kubernetes.io/serviceaccount/namespace.
	// Out-of-cluster runs can pass --no-leader-election (or LEADER_ELECTION=false)
	// or set --leader-election-namespace.
	app.Flag("leader-election", "Use leader election for the controller manager.").Short('l').Default("true").Envar("LEADER_ELECTION").BoolVar(&opts.leaderElection)
	app.Flag("leader-election-namespace", "Namespace for the leader election lease; defaults to the in-cluster service account namespace.").Envar("LEADER_ELECTION_NAMESPACE").StringVar(&opts.leaderElectionNamespace)
	app.Flag("max-reconcile-rate", "The global maximum rate per second at which resources may be checked for drift from the desired state.").Default("10").IntVar(&opts.maxReconcileRate)

	app.Flag("webhook-port", "The port the webhook listens on").Default("9443").Envar("WEBHOOK_PORT").IntVar(&opts.webhookPort)
	app.Flag("metrics-bind-address", "The address the metrics server listens on").Default(":8080").Envar("METRICS_BIND_ADDRESS").StringVar(&opts.metricsBindAddress)
	app.Flag("changelogs-socket-path", "Path for changelogs socket (if enabled)").Default("/var/run/changelogs/changelogs.sock").Envar("CHANGELOGS_SOCKET_PATH").StringVar(&opts.changelogsSocketPath)

	app.Flag("enable-changelogs", "Enable support for capturing change logs during reconciliation.").Default("false").Envar("ENABLE_CHANGE_LOGS").BoolVar(&opts.enableChangeLogs)
	app.Flag("enable-secret-cache", "Enable caching of Secret objects. When true, Secrets are served from the informer cache instead of direct API calls. This reduces API server load but increases memory usage.").Default("true").Envar("ENABLE_SECRET_CACHE").BoolVar(&opts.enableSecretCache)

	// Record whether the command-line option "--certs-dir" was supplied
	// in the registered PreAction for the flag.
	app.Flag("certs-dir", "The directory that contains the server key and certificate.").Default(tlsServerCertDir).Envar(certsDirEnvVar).PreAction(func(_ *kingpin.ParseContext) error {
		opts.certsDirSet = true
		return nil
	}).StringVar(&opts.certsDir)

	return app, opts
}

func (o *providerOptions) resolveCertsDir(getenv func(string) string) {
	// Get the TLS certs directory from the environment variables set by
	// Crossplane if they're available.
	// In older XP versions we used WEBHOOK_TLS_CERT_DIR, in newer versions
	// we use TLS_SERVER_CERTS_DIR. If an explicit certs dir is not supplied
	// via the command-line options, then these environment variables are used
	// instead.
	if o.certsDirSet {
		return
	}
	// backwards-compatibility concerns
	xpCertsDir := getenv(certsDirEnvVar)
	if xpCertsDir == "" {
		xpCertsDir = getenv(tlsServerCertDirEnvVar)
	}
	if xpCertsDir == "" {
		xpCertsDir = getenv(webhookTLSCertDirEnvVar)
	}
	// we probably don't need this condition but just to be on the
	// safe side, if we are missing any kingpin machinery details...
	if xpCertsDir != "" {
		o.certsDir = xpCertsDir
	}
}

func newManagerOptions(scheme *runtime.Scheme, opts *providerOptions) ctrl.Options {
	var clientOpts client.Options
	if !opts.enableSecretCache {
		// Secret caching is on by default (--enable-secret-cache).
		// When it is turned off, configure the client to bypass the cache
		// for Secret objects, so Get/List calls for Secrets go directly to
		// the API server.
		clientOpts = client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{&corev1.Secret{}},
			},
		}
	}

	ld := leaseDuration
	rd := renewDeadline
	return ctrl.Options{
		Scheme:                  scheme,
		LeaderElection:          opts.leaderElection,
		LeaderElectionID:        leaderElectionID,
		LeaderElectionNamespace: opts.leaderElectionNamespace,
		// Release the lease on graceful shutdown so a replacement pod during a
		// ProviderRevision rollout takes over immediately instead of waiting up
		// to leaseDuration (60s). Safe because controller-runtime stops all
		// runnables before canceling the leader elector, and main exits
		// immediately once mgr.Start(ctx) returns.
		LeaderElectionReleaseOnCancel: opts.leaderElection,
		Cache: cache.Options{
			SyncPeriod: &opts.syncPeriod,
			ByObject: map[client.Object]cache.ByObject{
				&apiextensionsv1.CustomResourceDefinition{}: {
					Transform: customresourcesgate.TransformStripCRDSchema,
				},
			},
		},
		Client: clientOpts,
		Metrics: metricsserver.Options{
			BindAddress: opts.metricsBindAddress,
		},
		// Intentional no-op while all managed resources are v1alpha1:
		// controller-runtime only adds and starts the webhook server when a
		// handler calls mgr.GetWebhookServer(), and none is registered yet.
		// Kept wired for future v1alpha1 -> v1beta1 conversion webhooks
		// (see cmd/generator/main.go).
		WebhookServer: webhook.NewServer(
			webhook.Options{
				CertDir: opts.certsDir,
				Port:    opts.webhookPort,
			}),
		LeaderElectionResourceLock: resourcelock.LeasesResourceLock,
		LeaseDuration:              &ld,
		RenewDeadline:              &rd,
	}
}

func main() {
	app, opts := newApp(filepath.Base(os.Args[0]))
	kingpin.MustParse(app.Parse(os.Args[1:]))

	zl := zap.New(zap.UseDevMode(opts.debug))
	log := logging.NewLogrLogger(zl.WithName("provider-claude-managed-agents"))
	if opts.debug {
		// The controller-runtime runs with a no-op logger by default. It is
		// *very* verbose even at info level, so we only provide it a real
		// logger when we're running in debug mode.
		ctrl.SetLogger(zl)
	}

	log.Debug("Starting",
		"sync-period", opts.syncPeriod.String(),
		"poll-interval", opts.pollInterval.String(),
		"max-reconcile-rate", opts.maxReconcileRate,
		"leader-election", opts.leaderElection,
		"leader-election-namespace", opts.leaderElectionNamespace,
	)

	cfg, err := ctrl.GetConfig()
	kingpin.FatalIfError(err, "Cannot get API server rest config")

	opts.resolveCertsDir(os.Getenv)

	scheme := runtime.NewScheme()
	kingpin.FatalIfError(clientgoscheme.AddToScheme(scheme), "Cannot add clientgo scheme")
	kingpin.FatalIfError(apisNamespaced.AddToScheme(scheme), "Cannot add the provider APIs to scheme")
	kingpin.FatalIfError(apiextensionsv1.AddToScheme(scheme), "Cannot add CustomResourceDefinition to scheme")
	kingpin.FatalIfError(authv1.AddToScheme(scheme), "Cannot add k8s authorization APIs to scheme")

	mgr, err := ctrl.NewManager(cfg, newManagerOptions(scheme, opts))
	kingpin.FatalIfError(err, "Cannot create controller manager")

	metricRecorder := managed.NewMRMetricRecorder()
	stateMetrics := statemetrics.NewMRStateMetrics()

	metrics.Registry.MustRegister(metricRecorder)
	metrics.Registry.MustRegister(stateMetrics)

	// Management policies are always on, with no flag to turn them off: the
	// provider depends on spec.initProvider, which Upjet merges into the
	// parameters it sends, and whose paths it keeps from state once the
	// object exists, only with them on. A VaultCredential's auth and an
	// Agent's MCP servers may be given there alone, and with management
	// policies off they would be planned null and removed. The setup
	// function's pre-flight checks read the parameters the same way.
	flags := &feature.Flags{}
	flags.Enable(features.EnableBetaManagementPolicies)

	o := tjcontroller.Options{
		Options: xpcontroller.Options{
			Logger:                  log,
			GlobalRateLimiter:       ratelimiter.NewGlobal(opts.maxReconcileRate),
			PollInterval:            opts.pollInterval,
			MaxConcurrentReconciles: opts.maxReconcileRate,
			Features:                flags,
			MetricOptions: &xpcontroller.MetricOptions{
				PollStateMetricInterval: opts.pollStateMetricInterval,
				MRMetrics:               metricRecorder,
				MRStateMetrics:          stateMetrics,
			},
		},
		Provider: config.GetProviderNamespaced(),
		// The operation store keeps each resource's Terraform state
		// between reconciles; it is rebuilt from status.atProvider and the
		// external name after a restart.
		OperationTrackerStore: tjcontroller.NewOperationStore(log),
		SetupFn:               clients.TerraformSetupBuilder(),
		// Kept wired with WebhookServer above for future v1alpha1 -> v1beta1
		// conversion webhooks; currently a no-op with no conversion handlers.
		StartWebhooks: opts.certsDir != "",
	}

	if opts.enableChangeLogs {
		o.Features.Enable(feature.EnableAlphaChangeLogs)
		log.Info("Alpha feature enabled", "flag", feature.EnableAlphaChangeLogs)

		conn, err := grpc.NewClient("unix://"+opts.changelogsSocketPath, grpc.WithTransportCredentials(insecure.NewCredentials()))
		kingpin.FatalIfError(err, "failed to create change logs client connection at %s", opts.changelogsSocketPath)

		o.ChangeLogOptions = &xpcontroller.ChangeLogOptions{
			ChangeLogger: managed.NewGRPCChangeLogger(
				changelogsv1alpha1.NewChangeLogServiceClient(conn),
				managed.WithProviderVersion(fmt.Sprintf("provider-claude-managed-agents:%s", version.Version))),
		}
	}

	ctx := ctrl.SetupSignalHandler()

	// Crossplane's crossplane-rbac-manager reconciles the provider revision's
	// ClusterRole asynchronously with pod startup, so the initial CRD watch
	// precheck can transiently report Allowed=false for a few seconds. Retry
	// briefly before permanently disabling SafeStart.
	canSafeStart, err := waitForCanWatchCRD(ctx, mgr.GetClient(), safeStartRBACTimeout, safeStartRBACPollInterval)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			log.Info("Shutdown signal received during SafeStart precheck")
			return
		}
		kingpin.FatalIfError(err, "SafeStart precheck failed")
	}
	if canSafeStart {
		crdGate := new(gate.Gate[schema.GroupVersionKind])
		o.Gate = crdGate
		kingpin.FatalIfError(customresourcesgate.Setup(mgr, xpcontroller.Options{
			Logger:                  log,
			Gate:                    crdGate,
			MaxConcurrentReconciles: 1,
		}), "Cannot setup CRD gate")
		kingpin.FatalIfError(controllerNamespaced.SetupGated(mgr, o), "Cannot setup controllers")
	} else {
		log.Info("Provider has missing RBAC permissions for watching CRDs, controller SafeStart capability will be disabled")
		kingpin.FatalIfError(controllerNamespaced.Setup(mgr, o), "Cannot setup controllers")
	}

	kingpin.FatalIfError(mgr.Start(ctx), "Cannot start controller manager")
}

// waitForCanWatchCRD polls canWatchCRD until RBAC allows watching CRDs or
// timeout elapses. The entire precheck (including any in-flight SAR Create) is
// bounded by timeout. Transient API errors are retried within the timeout
// window. It returns immediately when RBAC allows watching CRDs or when the
// parent ctx is canceled; after timeout elapses it returns the latest API error
// (if the last check failed) or (false, nil) if permission remained denied.
func waitForCanWatchCRD(ctx context.Context, c client.Writer, timeout, interval time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if timeout <= 0 {
		return canWatchCRD(ctx, c)
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	allowed, lastErr := canWatchCRD(waitCtx, c)
	if allowed {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if waitCtx.Err() != nil || interval <= 0 {
		return false, lastErr
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			return false, lastErr
		case <-ticker.C:
			if waitCtx.Err() != nil {
				if ctx.Err() != nil {
					return false, ctx.Err()
				}
				return false, lastErr
			}
			allowed, err := canWatchCRD(waitCtx, c)
			if allowed {
				return true, nil
			}
			lastErr = err
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if waitCtx.Err() != nil {
				return false, lastErr
			}
		}
	}
}

func canWatchCRD(ctx context.Context, c client.Writer) (bool, error) {
	verbs := []string{"get", "list", "watch"}
	for _, verb := range verbs {
		sar := &authv1.SelfSubjectAccessReview{
			Spec: authv1.SelfSubjectAccessReviewSpec{
				ResourceAttributes: &authv1.ResourceAttributes{
					Group:    "apiextensions.k8s.io",
					Resource: "customresourcedefinitions",
					Verb:     verb,
				},
			},
		}
		if err := c.Create(ctx, sar); err != nil {
			return false, fmt.Errorf("unable to perform RBAC check for verb %s on CustomResourceDefinitions: %w", verb, err)
		}
		if !sar.Status.Allowed {
			return false, nil
		}
	}
	return true, nil
}
