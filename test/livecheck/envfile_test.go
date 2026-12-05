// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

func TestParseEnvFile(t *testing.T) {
	const good = "# a comment\n" +
		"\n" +
		"   # an indented comment\n" +
		"PLAIN=fake-0000\n" +
		"export EXPORTED=fake-1111\n" +
		"DOUBLE=\"two words # not a comment\"\n" +
		"SINGLE='$HOME `x` \"q\"'\n" +
		"EMPTY=\n" +
		"EMPTY_QUOTED=\"\"\n" +
		"  INDENTED=v \r\n" +
		"TWICE=first\n" +
		"TWICE=second\n"
	got, err := parseEnvFile(strings.NewReader(good))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PLAIN": "fake-0000", "EXPORTED": "fake-1111", "DOUBLE": "two words # not a comment",
		"SINGLE": "$HOME `x` \"q\"", "EMPTY": "", "EMPTY_QUOTED": "", "INDENTED": "v", "TWICE": "second",
	}
	if !maps.Equal(got, want) {
		t.Errorf("parsed\n%q\nwant\n%q", got, want)
	}

	for _, bad := range []string{
		"fake-secret-0000",          // a bare value
		"LONELY",                    // no =
		"1NAME=v",                   // not a name
		"A-B=v",                     // not a name
		"NAME =v",                   // a blank before =
		"NAME=two words",            // an unquoted blank
		"NAME=\"open",               // an unclosed quote
		"NAME='mixed\"",             // unmatched quotes
		"NAME=\"in\"side\"",         // the quote inside
		"NAME=\"quoted\" # trailer", // text after the quotes
		"NAME=it's",                 // a stray quote
	} {
		_, err := parseEnvFile(strings.NewReader("OK=v\n\n" + bad + "\n"))
		if err == nil {
			t.Errorf("%q: parsed, want a refusal", bad)
			continue
		}
		if !strings.HasPrefix(err.Error(), "line 3:") {
			t.Errorf("%q: %v, want it to name line 3", bad, err)
		}
		if strings.Contains(err.Error(), bad) {
			t.Errorf("%q: the error %q shows the line", bad, err)
		}
	}
}

// A variable the environment sets wins over the env file's, even when empty;
// the env file fills only what the environment leaves unset; and each says
// where its value came from.
func TestVarsPrecedence(t *testing.T) {
	v := vars{
		lookup: lookup(map[string]string{"BOTH": "from-env", "EMPTY": ""}),
		file:   map[string]string{"BOTH": "from-file", "EMPTY": "from-file", "FILE": "from-file"},
		path:   ".env",
	}
	for _, tc := range []struct{ name, value, source string }{
		{"BOTH", "from-env", "the environment"},
		{"EMPTY", "", "the environment"},
		{"FILE", "from-file", ".env"},
		{"NEITHER", "", ""},
	} {
		if got, src := v.get(tc.name), v.source(tc.name); got != tc.value || src != tc.source {
			t.Errorf("%s = %q from %q, want %q from %q", tc.name, got, src, tc.value, tc.source)
		}
	}
	if _, err := readEnvFile(filepath.Join(t.TempDir(), "absent")); err != nil {
		t.Errorf("an absent env file: %v, want no variables", err)
	}
}

// The run reads the env file before anything else: a malformed one is refused
// by its line's number, with no client made and nothing of the line shown; a
// good one fills the key, and the banner says where the key came from, never
// any part of it.
func TestRunReadsTheEnvFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	noConnect := func(n *int) func(context.Context, *config) (*session, error) {
		return func(context.Context, *config) (*session, error) {
			*n++
			return nil, errors.New("connect must not be called")
		}
	}

	bad := write("bad.env", "ANTHROPIC_API_KEY="+testAPIKey+"\n"+testAPIKey+"\n")
	var out bytes.Buffer
	connects := 0
	code := run(context.Background(), env{lookup: lookup(map[string]string{envContext: "kind-livecheck-test"}),
		envFile: bad, out: &out, connect: noConnect(&connects)}, false)
	if code != 2 || connects != 0 || !strings.Contains(out.String(), "line 2: want NAME=value") ||
		strings.Contains(out.String(), testAPIKey) {
		t.Errorf("a malformed env file: run = %d, %d connects, output %q; want 2, none, line 2 and no key", code, connects,
			out.String())
	}

	good := write("good.env", "ANTHROPIC_API_KEY="+testAPIKey+"\nLIVECHECK_CLUSTER_CONTEXT=kind-from-file\n")
	for _, tc := range []struct {
		env    map[string]string
		source string
	}{
		{map[string]string{envContext: "kind-livecheck-test"}, "key from " + good},
		{map[string]string{envContext: "kind-livecheck-test", envAPIKey: "sk-ant-api03-fake-2222-2222-2222-2222-2222"},
			"key from the environment"},
	} {
		var out bytes.Buffer
		kube := newFakeKube(t)
		_, ws := newFakeWorkspace(t)
		tc.env[envOnly] = "nothing"
		code := run(testContext(t), env{lookup: lookup(tc.env), envFile: good, out: &out,
			connect: func(_ context.Context, cfg *config) (*session, error) {
				if cfg.clusterContext != "kind-livecheck-test" {
					return nil, fmt.Errorf("context %q, want the environment's", cfg.clusterContext)
				}
				return &session{kube: kube, ws: ws, close: func() {}}, nil
			}}, false)
		if code != 0 {
			t.Fatalf("run = %d; output:\n%s", code, out.String())
		}
		if want := "cluster context kind-livecheck-test, " + tc.source + "\n"; !strings.Contains(out.String(), want) {
			t.Errorf("the banner does not say %q:\n%s", want, out.String())
		}
		if strings.Contains(out.String(), testAPIKey) || strings.Contains(out.String(), "fake-2222") {
			t.Errorf("the output shows a key:\n%s", out.String())
		}
	}
}

// A leading UTF-8 byte order mark, as some editors write, is not part of the
// first name.
func TestParseEnvFileBOM(t *testing.T) {
	got, err := parseEnvFile(strings.NewReader("\uFEFFFIRST=fake-0000\nSECOND=\uFEFFkept\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got["FIRST"] != "fake-0000" || got["SECOND"] != "\uFEFFkept" {
		t.Errorf("parsed %q, want FIRST without the mark, and a mark elsewhere kept", got)
	}
}

// A required variable the environment sets empty, while the env file has it,
// is refused as set but empty in the environment, not as unset.
func TestRefusalNamesAnEmptyEnvironmentKey(t *testing.T) {
	v := vars{lookup: lookup(map[string]string{envAPIKey: "", envContext: "kind-livecheck-test"}),
		file: map[string]string{envAPIKey: testAPIKey}, path: ".env"}
	_, err := loadConfig(v, false)
	want := "set but empty in the environment, which wins over .env: " + envAPIKey
	if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "unset:") {
		t.Errorf("loadConfig = %v, want it to say %q and not unset", err, want)
	}
	delete(v.file, envAPIKey)
	if _, err := loadConfig(v, false); err == nil || !strings.Contains(err.Error(), "unset: "+envAPIKey) {
		t.Errorf("with no key in .env: %v, want unset", err)
	}
}

// The key is scrubbed before any variable is checked: an error that quotes a
// value pasted in the wrong place does not show the key.
func TestRunScrubsTheKeyBeforeTheChecks(t *testing.T) {
	vars := map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test", envBaseURL: testAPIKey}
	var out bytes.Buffer
	connects := 0
	code := run(context.Background(), env{lookup: lookup(vars), out: &out,
		connect: func(context.Context, *config) (*session, error) {
			connects++
			return nil, errors.New("connect must not be called")
		}}, false)
	if code != 2 || connects != 0 || !strings.Contains(out.String(), envBaseURL) || strings.Contains(out.String(), testAPIKey) {
		t.Errorf("run = %d, %d connects, output %q; want 2, none, and the refusal without the key", code, connects, out.String())
	}
}

// A key from the environment gets a pause after the banner, before the run
// makes anything; Ctrl-C in it stops the run with nothing made.
func TestRunPausesForAnEnvironmentKey(t *testing.T) {
	kube := newFakeKube(t)
	_, ws := newFakeWorkspace(t)
	vars := map[string]string{envAPIKey: testAPIKey, envContext: "kind-livecheck-test", envOnly: "nothing"}
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	code := run(ctx, env{lookup: lookup(vars), envFile: ".env", out: &out, pause: time.Hour,
		connect: func(context.Context, *config) (*session, error) {
			cancel() // Ctrl-C while the run waits
			return &session{kube: kube, ws: ws, close: func() {}}, nil
		}}, false)
	if code != 1 || !strings.Contains(out.String(), "key from the environment\nThe key is the environment's, which wins over "+
		".env: starting in 1h0m0s") || !strings.Contains(out.String(), "stopped before it made anything") {
		t.Errorf("run = %d; output:\n%s", code, out.String())
	}
	var nss corev1.NamespaceList
	if err := kube.List(context.Background(), &nss); err != nil || len(nss.Items) != 0 {
		t.Errorf("the run made namespaces: %v %v", nss.Items, err)
	}
}
