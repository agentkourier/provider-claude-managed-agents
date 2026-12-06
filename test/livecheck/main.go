// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Command livecheck runs the provider's scenarios against the real Claude
// Managed Agents API, through a cluster that already runs the provider and
// its CRDs. For each kind it creates a resource and waits for it to settle,
// changes one field (exactly one update), adopts the object with a second
// resource (no write) and orphans it, and deletes the first (archived or
// deleted); then it checks what the e2e's fake API only guessed: an agent's
// MCP server URL from a Secret, an adoption refused for MCP servers declared
// nowhere, a credential of each auth type, deletion protection, and a forced
// replacement refused. It reports each check as pass, fail, loop or skip, and
// what it observed of the API.
//
//	LIVECHECK_CLUSTER_CONTEXT=kind-provider-cma-e2e make livecheck   # from the root; the key from .env
//
// It reads .env in its working directory (--env-file for another) for the
// variables the environment leaves unset, and says where the key came from.
//
// It refuses to start, before any call, unless ANTHROPIC_API_KEY and
// LIVECHECK_CLUSTER_CONTEXT are set. It makes API calls only and starts no
// session. On exit, even after a failure or an interrupt, it deletes the
// namespace it made and archives or deletes every API object whose name starts
// with the run's prefix. See README.md.
//
// With --fake it serves test/fakeapi itself and points the run's
// ClusterProviderConfig at it, so the flow runs with no API key; the provider
// must then run on the host, where it can reach the fake.
package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"syscall"
	"time"

	"github.com/go-logr/logr/funcr"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

func main() {
	fake := flag.Bool("fake", false, "run against test/fakeapi, served by the livecheck on 127.0.0.1, instead of the real API")
	envFile := flag.String("env-file", ".env",
		"an env file of NAME=value lines that fills the variables the environment leaves unset; empty for none")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, env{lookup: os.LookupEnv, envFile: *envFile, out: os.Stdout, connect: connect,
		pause: environmentKeyPause}, *fake)
	stop()
	os.Exit(code)
}

// env is what a run takes from outside: the variables and the env file, where
// it prints, and how it makes its clients.
type env struct {
	lookup func(string) (string, bool)
	// envFile is the env file's path; "" for none.
	envFile string
	out     io.Writer
	connect func(ctx context.Context, cfg *config) (*session, error)
	// pause is how long the run waits, after its banner and before it makes
	// anything, when the key came from the environment; 0 for no wait.
	pause time.Duration
}

// environmentKeyPause is the wait a key from the environment gets: time to
// read the banner and Ctrl-C a run with a key that was not meant.
const environmentKeyPause = 5 * time.Second

// session is a run's clients.
type session struct {
	kube client.Client
	ws   *workspace
	// close stops what connect started (the fake API).
	close func()
}

// run runs the livecheck and returns its exit code: 0 when every check passed,
// 1 when one failed or looped or the run could not finish, 2 when it refused to
// start.
func run(ctx context.Context, e env, fake bool) (code int) {
	// Everything the run prints goes through out: an error of the API's or
	// the cluster's can quote the key, a value or the workspace's ID, and a
	// Secret's data shows them in base64. It learns the secrets as the run
	// makes or reads them.
	out := newScrubber(e.out)
	// client-go logs through klog (client-side throttling, say), and
	// controller-runtime through its own logger, to stderr by default: both
	// go through out instead, before any client is made.
	routeLogs(out)
	// A panic outside the checks (which record their own) still unwinds
	// through the run's cleanup; it is then printed through out, not by the
	// runtime, and the run exits 1.
	defer func() {
		if r := recover(); r != nil {
			_, _ = fmt.Fprintf(out, "livecheck: panic: %v\n%s", r, debug.Stack())
			code = 1
		}
	}()
	v := vars{lookup: e.lookup, file: map[string]string{}, path: e.envFile}
	if e.envFile != "" {
		file, err := readEnvFile(e.envFile)
		if err != nil {
			_, _ = fmt.Fprintln(out, "livecheck:", err)
			return 2
		}
		v.file = file
	}
	// The key is a secret before it is checked: an error about another
	// variable can quote a value that is the key, pasted in the wrong place.
	if key := v.get(envAPIKey); key != "" {
		out.add(key, base64.StdEncoding.EncodeToString([]byte(key)))
	}
	cfg, err := loadConfig(v, fake)
	if err != nil {
		_, _ = fmt.Fprintln(out, "livecheck:", err)
		return 2
	}
	prefix, values, err := newRun()
	if err != nil {
		_, _ = fmt.Fprintln(out, "livecheck:", err)
		return 1
	}
	out.add(runSecrets(cfg, values)...)
	s, err := e.connect(ctx, &cfg)
	if err != nil {
		_, _ = fmt.Fprintln(out, "livecheck:", err)
		return 1
	}
	defer s.close()
	if err := preflight(ctx, s.kube, cfg, prefix); err != nil {
		_, _ = fmt.Fprintln(out, "livecheck:", err)
		return 1
	}
	l := &livecheck{
		cfg: cfg, kube: s.kube, ws: s.ws, rep: newReport(out), t: timing{poll: cfg.poll, tick: 2 * time.Second},
		prefix: prefix, ns: prefix, values: values,
	}
	if cfg.providerLog != "" {
		l.log = newProviderLog(cfg.providerLog)
	}
	_, _ = fmt.Fprintf(out, "livecheck run %s against %s, cluster context %s, %s\n", prefix, cfg.target(),
		cfg.clusterContext, cfg.keySource)
	if cfg.keySource == keyFromEnvironment {
		_, _ = fmt.Fprintf(out, "The key is the environment's, which wins over %s: starting in %s; Ctrl-C now if it is "+
			"not the key you meant\n", cmp.Or(e.envFile, "an env file"), e.pause)
		select {
		case <-ctx.Done():
			_, _ = fmt.Fprintln(out, "livecheck: stopped before it made anything")
			return 1
		case <-time.After(e.pause):
		}
	}
	err = l.run(ctx)
	l.rep.summary()
	if err != nil {
		_, _ = fmt.Fprintln(out, "livecheck:", err)
		return 1
	}
	if l.rep.failed() {
		return 1
	}
	return 0
}

// routeLogs sends klog's lines, and controller-runtime's, to w, one line a
// write, in place of stderr. controller-runtime takes only the first logger it
// is given, so it is given klog's, which follows each klog.SetLogger.
func routeLogs(w io.Writer) {
	logger := funcr.New(func(prefix, args string) {
		if prefix != "" {
			_, _ = fmt.Fprintf(w, "log: %s: %s\n", prefix, args)
			return
		}
		_, _ = fmt.Fprintf(w, "log: %s\n", args)
	}, funcr.Options{})
	klog.SetLogger(logger)
	ctrllog.SetLogger(klog.NewKlogr())
}

// runSecrets is what the run's output must never show: the key, the made-up
// values, and the base64 of each and of the credentials JSON, as a Secret's
// data holds them.
func runSecrets(cfg config, values map[string]string) []string {
	plain := []string{string(cfg.apiKey)}
	for _, v := range values {
		plain = append(plain, v)
	}
	if creds, err := credentialsJSON(cfg); err == nil {
		plain = append(plain, string(creds))
	}
	secrets := slices.Clone(plain)
	for _, v := range plain {
		if v != "" {
			secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(v)))
		}
	}
	return secrets
}

// connect makes the cluster's client and the API's, and for a fake run
// starts the fake API first and points cfg at it.
func connect(ctx context.Context, cfg *config) (*session, error) {
	stop := func() {}
	if cfg.fake {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			return nil, fmt.Errorf("listen for the fake API: %w", err)
		}
		srv := &http.Server{Handler: fakeapi.New(), ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = srv.Serve(ln) }()
		cfg.baseURL = "http://" + ln.Addr().String()
		stop = func() { _ = srv.Close() }
	}
	kube, err := newKube(*cfg)
	if err != nil {
		stop()
		return nil, err
	}
	return &session{kube: kube, ws: newWorkspace(cfg.apiKey, cfg.baseURL), close: stop}, nil
}

// newRun returns a run-unique prefix and the run's made-up values: tokens and
// URLs that are not credentials for anything, and differ every run.
func newRun() (string, map[string]string, error) {
	random := func() (string, error) {
		b := make([]byte, 8)
		if _, err := rand.Read(b); err != nil {
			return "", fmt.Errorf("make a random value: %w", err)
		}
		return hex.EncodeToString(b), nil
	}
	id, err := random()
	if err != nil {
		return "", nil, err
	}
	prefix := "livecheck-" + id[:8]
	values := map[string]string{}
	for key, format := range map[string]string{
		keyToken:      "livecheck-token-%s",
		keyKindURL:    "https://mcp.example.com/" + prefix + "/vaultcredential-%s",
		keyBearerURL:  "https://mcp.example.com/" + prefix + "/static-bearer-%s",
		keyOAuthURL:   "https://mcp.example.com/" + prefix + "/mcp-oauth-%s",
		keyReplaceURL: "https://mcp.example.com/" + prefix + "/replace-%s",
		keyAgentURL:   "https://mcp.example.com/" + prefix + "/agent-%s",
		keySeededURL:  "https://mcp.example.com/" + prefix + "/seeded-%s",
		keyAccess:     "livecheck-access-%s",
		keyRefresh:    "livecheck-refresh-%s",
		keyEndpoint:   "https://auth.example.com/" + prefix + "/token-%s",
		keyValue:      "livecheck-value-%s",
	} {
		r, err := random()
		if err != nil {
			return "", nil, err
		}
		values[key] = fmt.Sprintf(format, r)
	}
	return prefix, values, nil
}
