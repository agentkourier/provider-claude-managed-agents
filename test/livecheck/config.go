// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"k8s.io/client-go/tools/clientcmd"
)

// The variables the livecheck reads. It reads none but these, and only through
// the vars it is given: the environment's, or the env file's where the
// environment leaves one unset. The SDK's own ANTHROPIC_BASE_URL is not among them:
// a stray one in a shell must not send the key elsewhere, so another endpoint
// has to be named with the livecheck's LIVECHECK_BASE_URL.
const (
	envAPIKey      = "ANTHROPIC_API_KEY" //nolint:gosec // G101: a variable's name, not a credential
	envBaseURL     = "LIVECHECK_BASE_URL"
	envContext     = "LIVECHECK_CLUSTER_CONTEXT"
	envKubeconfig  = "KUBECONFIG"
	envPoll        = "LIVECHECK_POLL"
	envModel       = "LIVECHECK_MODEL"
	envOnly        = "LIVECHECK_ONLY"
	envProviderLog = "LIVECHECK_PROVIDER_LOG"
)

// keyFromEnvironment is the banner's keySource for a key the environment set:
// such a key may be a profile-wide one rather than the test key in .env.
const keyFromEnvironment = "key from the environment"

// Defaults for the optional variables.
const (
	defaultPoll  = 15 * time.Second
	defaultModel = "claude-haiku-4-5"
)

// fakeAPIKey is the key a --fake run puts in the ProviderConfig's Secret and
// sends the fake, which checks none. It is not a credential, and is kept below
// 3.2 bits of entropy per character so a secret scanner does not take it for
// one.
const fakeAPIKey = "sk-ant-api03-fake-0000-0000-0000-0000-0000" //nolint:gosec // G101: a made-up, low-entropy value

// redacted is a value that must never be printed: fmt shows a placeholder for it.
type redacted string

// String hides the value from %s and %v.
func (redacted) String() string { return "[redacted]" }

// GoString hides the value from %#v.
func (redacted) GoString() string { return "[redacted]" }

// config is what the livecheck runs with.
type config struct {
	// apiKey goes into the ProviderConfig's Secret and the SDK's client, and
	// nowhere else.
	apiKey redacted
	// baseURL, when set, is where both the provider and the livecheck's own
	// client send their calls, from LIVECHECK_BASE_URL.
	baseURL string
	// clusterContext names the kubeconfig context of a cluster that runs the
	// provider and holds its CRDs.
	clusterContext string
	// kubeconfig is the list of files the context is read from.
	kubeconfig []string
	// poll is the provider's --poll: settling waits for three of them.
	poll time.Duration
	// model is the agents' model.
	model string
	// only, when not empty, names the checks to run (kinds or check names).
	only []string
	// providerLog, when set, is the provider's --debug log: it proves the
	// polls and is scanned for secrets.
	providerLog string
	// fake runs against test/fakeapi, served by the livecheck itself.
	fake bool
	// keySource says where the key came from, for the banner: never any part
	// of the key.
	keySource string
}

// String describes the config without the key: fmt cannot call the key's own
// String through an unexported field, so the config hides it itself.
func (c config) String() string {
	return fmt.Sprintf("{context %s, kubeconfig %v, base URL %q, poll %s, model %s, only %v, provider log %q, fake %t}",
		c.clusterContext, c.kubeconfig, c.baseURL, c.poll, c.model, c.only, c.providerLog, c.fake)
}

// GoString is String, for %#v.
func (c config) GoString() string { return c.String() }

// target names the API a run calls, for its banner: the production API, or the
// host of the base URL (the fake's, or LIVECHECK_BASE_URL's), never its path or
// query.
func (c config) target() string {
	if c.baseURL == "" {
		return "the real API"
	}
	host := c.baseURL
	if u, err := url.Parse(c.baseURL); err == nil {
		host = u.Host
	}
	if c.fake {
		return "the fake API at " + host
	}
	return "the API at " + host
}

// required is what a run cannot start without: the API key and the cluster's
// context, or for a --fake run the context alone.
func required(fake bool) []string {
	if fake {
		return []string{envContext}
	}
	return []string{envAPIKey, envContext}
}

// loadConfig reads the run's configuration from v. It refuses, before
// anything else happens, unless every variable required names is set, and
// names those that are not. Its error never holds the key.
func loadConfig(v vars, fake bool) (config, error) {
	getenv := v.get
	need := required(fake)
	var missing, shadowed []string
	for _, name := range need {
		if getenv(name) != "" {
			continue
		}
		if v.source(name) == "the environment" && v.file[name] != "" {
			shadowed = append(shadowed, name)
		} else {
			missing = append(missing, name)
		}
	}
	if len(missing)+len(shadowed) > 0 {
		var why []string
		if len(missing) > 0 {
			why = append(why, "unset: "+strings.Join(missing, ", "))
		}
		if len(shadowed) > 0 {
			why = append(why, fmt.Sprintf("set but empty in the environment, which wins over %s: %s", v.path,
				strings.Join(shadowed, ", ")))
		}
		return config{}, fmt.Errorf("the livecheck needs %s; %s", strings.Join(need, " and "), strings.Join(why, "; "))
	}
	cfg := config{
		apiKey: redacted(getenv(envAPIKey)), baseURL: getenv(envBaseURL), clusterContext: getenv(envContext),
		poll: defaultPoll, model: defaultModel, providerLog: getenv(envProviderLog), fake: fake,
		keySource: "key from " + v.source(envAPIKey),
	}
	if fake {
		// A fake run sends nothing to the real API: not the key, and not to a
		// base URL from the environment. connect points both at the fake.
		cfg.apiKey, cfg.baseURL, cfg.keySource = fakeAPIKey, "", "the fake key"
	}
	if cfg.baseURL != "" {
		if u, err := url.Parse(cfg.baseURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return config{}, fmt.Errorf("%s=%q: want an http or https URL", envBaseURL, cfg.baseURL)
		}
	}
	if kc := getenv(envKubeconfig); kc != "" {
		cfg.kubeconfig = filepath.SplitList(kc)
	} else {
		cfg.kubeconfig = []string{clientcmd.RecommendedHomeFile}
	}
	if p := getenv(envPoll); p != "" {
		d, err := time.ParseDuration(p)
		if err != nil || d < time.Second || d > 5*time.Minute {
			return config{}, fmt.Errorf("%s=%q: want the provider's --poll, a duration from 1s to 5m", envPoll, p)
		}
		cfg.poll = d
	}
	if m := getenv(envModel); m != "" {
		cfg.model = m
	}
	for name := range strings.SplitSeq(getenv(envOnly), ",") {
		if name = strings.TrimSpace(name); name != "" {
			cfg.only = append(cfg.only, name)
		}
	}
	return cfg, nil
}

// selected reports whether the check, or the group it belongs to (a kind), is
// one LIVECHECK_ONLY names; every check is when it names none.
func (c config) selected(names ...string) bool {
	if len(c.only) == 0 {
		return true
	}
	for _, o := range c.only {
		for _, n := range names {
			if o == n {
				return true
			}
		}
	}
	return false
}
