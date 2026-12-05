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
