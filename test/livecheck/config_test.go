// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"
)

// testAPIKey stands in for a real key in the tests: an obviously fake, low
// entropy value.
const testAPIKey = "sk-ant-api03-fake-1111-1111-1111-1111-1111"

// testVars are the variables a real run needs, with fake values.
var testVars = map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test"}

// lookup looks the variables up in m, as os.LookupEnv does in the environment.
func lookup(m map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := m[name]; return v, ok }
}

// getenv returns vars of m alone, with no env file.
func getenv(m map[string]string) vars {
	return vars{lookup: lookup(m), file: map[string]string{}}
}

// The livecheck refuses to start, before any call, unless each of its
// variables is set: it names those unset, never shows the key, and makes no
// client of the cluster or the API.
func TestRunNeedsItsVariables(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fake  bool
		unset []string
	}{
		{"no key", false, []string{envAPIKey}},
		{"no context", false, []string{envContext}},
		{"neither", false, []string{envAPIKey, envContext}},
		{"fake run, no context", true, []string{envContext}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vars := maps.Clone(testVars)
			for _, name := range tc.unset {
				delete(vars, name)
			}
			var out bytes.Buffer
			connects := 0
			code := run(context.Background(), env{lookup: lookup(vars), out: &out,
				connect: func(context.Context, *config) (*session, error) {
					connects++
					return nil, errors.New("connect must not be called")
				}}, tc.fake)
			if code == 0 {
				t.Fatalf("run = 0, want a refusal; output: %s", out.String())
			}
			if want := "unset: " + strings.Join(tc.unset, ", "); !strings.Contains(out.String(), want) {
				t.Errorf("output %q does not name the unset variables (%q)", out.String(), want)
			}
			if strings.Contains(out.String(), testAPIKey) {
				t.Error("the refusal shows the API key")
			}
			if connects != 0 {
				t.Errorf("connect was called %d times, want none", connects)
			}
		})
	}
}

// A fake run needs no key, and never sends one from the environment, nor to a
// base URL from the environment.
func TestFakeRunIgnoresTheRealKey(t *testing.T) {
	vars := maps.Clone(testVars)
	vars[envBaseURL] = "https://proxy.invalid"
	cfg, err := loadConfig(getenv(vars), true)
	if err != nil {
		t.Fatal(err)
	}
	if string(cfg.apiKey) != fakeAPIKey || cfg.baseURL != "" {
		t.Errorf("fake run's key and base URL = %q, %q; want the fake key and none", string(cfg.apiKey), cfg.baseURL)
	}
	delete(vars, envAPIKey)
	if _, err := loadConfig(getenv(vars), true); err != nil {
		t.Errorf("a fake run without %s: %v, want it to start", envAPIKey, err)
	}
}

// The SDK's ANTHROPIC_BASE_URL is never read: only LIVECHECK_BASE_URL moves a
// run off the production API, and the banner then names its host.
func TestBaseURL(t *testing.T) {
	vars := maps.Clone(testVars)
	vars["ANTHROPIC_BASE_URL"] = "https://stray.invalid"
	cfg, err := loadConfig(getenv(vars), false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.baseURL != "" || cfg.target() != "the real API" {
		t.Errorf("with ANTHROPIC_BASE_URL set: base URL %q, target %q; want none and the real API", cfg.baseURL, cfg.target())
	}
	vars[envBaseURL] = "https://gateway.invalid/v1?team=x"
	if cfg, err = loadConfig(getenv(vars), false); err != nil {
		t.Fatal(err)
	}
	if cfg.baseURL != vars[envBaseURL] || cfg.target() != "the API at gateway.invalid" {
		t.Errorf("with %s set: base URL %q, target %q", envBaseURL, cfg.baseURL, cfg.target())
	}
	vars[envBaseURL] = "gateway.invalid"
	if _, err := loadConfig(getenv(vars), false); err == nil || !strings.Contains(err.Error(), envBaseURL) {
		t.Errorf("a base URL with no scheme: %v, want a refusal naming %s", err, envBaseURL)
	}
	if got := (config{fake: true, baseURL: "http://127.0.0.1:4000"}).target(); got != "the fake API at 127.0.0.1:4000" {
		t.Errorf("fake target = %q", got)
	}
}

func TestLoadConfig(t *testing.T) {
	vars := maps.Clone(testVars)
	vars[envPoll] = "20s"
	vars[envOnly] = "agent, vault-protection ,"
	vars[envKubeconfig] = "/a/kubeconfig:/b/kubeconfig"
	cfg, err := loadConfig(getenv(vars), false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.poll != 20*time.Second || fmt.Sprint(cfg.only) != "[agent vault-protection]" ||
		fmt.Sprint(cfg.kubeconfig) != "[/a/kubeconfig /b/kubeconfig]" || cfg.model != defaultModel {
		t.Errorf("config = poll %s, only %v, kubeconfig %v, model %s", cfg.poll, cfg.only, cfg.kubeconfig, cfg.model)
	}
	if !cfg.selected("x", "agent") || cfg.selected("vault") {
		t.Error("selected does not follow LIVECHECK_ONLY")
	}
	for _, bad := range []string{"soon", "0s", "10m"} {
		vars[envPoll] = bad
		if _, err := loadConfig(getenv(vars), false); err == nil {
			t.Errorf("%s=%s: no error", envPoll, bad)
		}
	}
}

// The key never prints, however a config is formatted.
func TestKeyIsRedacted(t *testing.T) {
	cfg, err := loadConfig(getenv(testVars), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(format, cfg); strings.Contains(got, testAPIKey) {
			t.Errorf("%s of the config shows the key", format)
		}
	}
}
