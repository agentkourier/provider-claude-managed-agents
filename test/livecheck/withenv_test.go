// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// with-env.sh lets .env fill only what the caller's environment leaves unset:
// a variable the caller exported wins, an empty one too, and values with
// spaces, quotes and newlines come back unchanged. It prints nothing of its
// own, and runs the command with no .env too.
func TestWithEnvCallerWins(t *testing.T) {
	script, err := filepath.Abs("with-env.sh")
	if err != nil {
		t.Fatal(err)
	}
	const show = `printf '%s|' "$LIVECHECK_CLUSTER_CONTEXT" "$ANTHROPIC_API_KEY" "$LIVECHECK_BASE_URL" "$KUBECONFIG" "$LIVECHECK_POLL"`
	caller := []string{
		"PATH=/usr/bin:/bin",
		"LIVECHECK_CLUSTER_CONTEXT=kind-caller",
		"LIVECHECK_BASE_URL=",
		"KUBECONFIG=caller's \"kube\" config $HOME `x`\nsecond line",
	}
	run := func(dir string) (string, string) {
		t.Helper()
		cmd := exec.CommandContext(testContext(t), "sh", script, "sh", "-c", show)
		cmd.Dir, cmd.Env = dir, caller
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("with-env.sh: %v; stderr: %s", err, stderr.String())
		}
		return stdout.String(), stderr.String()
	}

	dir := t.TempDir()
	env := "LIVECHECK_CLUSTER_CONTEXT=kind-from-file\n" +
		"ANTHROPIC_API_KEY=fake-key-0000-0000\n" +
		"LIVECHECK_BASE_URL=https://from-file.invalid\n" +
		"KUBECONFIG=/from/file\n" +
		"LIVECHECK_POLL='20 s'\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut := run(dir)
	want := "kind-caller|fake-key-0000-0000||caller's \"kube\" config $HOME `x`\nsecond line|20 s|"
	if out != want {
		t.Errorf("with .env, the command saw\n%q\nwant\n%q", out, want)
	}
	if errOut != "" {
		t.Errorf("with-env.sh printed %q", errOut)
	}

	out, errOut = run(t.TempDir())
	if want := "kind-caller|||caller's \"kube\" config $HOME `x`\nsecond line||"; out != want || errOut != "" {
		t.Errorf("without .env, the command saw %q (stderr %q), want %q", out, errOut, want)
	}
}
