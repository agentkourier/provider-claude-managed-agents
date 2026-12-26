// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestAPIReferenceIsUpToDate verifies docs/api-reference.md matches the
// deterministic output of cmd/apidocs for package/crds/*.yaml so CRD changes
// cannot drift from the published reference.
func TestAPIReferenceIsUpToDate(t *testing.T) {
	crdDir := filepath.Join("..", "..", "package", "crds")
	docPath := filepath.Join("..", "..", "docs", "api-reference.md")

	want, err := RenderDir(crdDir)
	if err != nil {
		t.Fatalf("RenderDir(%s): %v", crdDir, err)
	}

	// Verify determinism across repeated runs.
	second, err := RenderDir(crdDir)
	if err != nil {
		t.Fatalf("second RenderDir(%s): %v", crdDir, err)
	}
	if !bytes.Equal(want, second) {
		t.Fatal("RenderDir output is not deterministic")
	}

	got, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("reading %s: %v (run `go run ./cmd/apidocs`)", docPath, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is out of date with package/crds/*.yaml; run `go run ./cmd/apidocs`", docPath)
	}

	// Verify all 10 CRDs are documented.
	text := string(got)
	for _, kind := range []string{
		"ClusterProviderConfig",
		"ProviderConfig",
		"ProviderConfigUsage",
		"Agent",
		"Deployment",
		"Environment",
		"MemoryStore",
		"Skill",
		"Vault",
		"VaultCredential",
	} {
		if !strings.Contains(text, "\n## "+kind+"\n") {
			t.Errorf("docs/api-reference.md is missing section for %s", kind)
		}
	}
}

func TestCleanDescription(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "deduplicates truncated Upjet first line",
			in:   "readable name for the vault. 1-255 characters.\nHuman-readable name for the vault. 1-255 characters.",
			want: "Human-readable name for the vault. 1-255 characters.",
		},
		{
			name: "deduplicates typed Upjet first line and keeps backticks",
			in:   "(Boolean) Defaults to false.\nDefaults to `false`.",
			want: "Defaults to `false`.",
		},
		{
			name: "strips type prefix and nested schema note",
			in:   "(Attributes) Network configuration policy. (see below for nested schema)",
			want: "Network configuration policy.",
		},
		{
			name: "deduplicates YAML-folded Upjet duplicate with backticks",
			in:   "Set this to any number and change it whenever token_wo changes. Set this to any number and change it whenever `token_wo` changes.",
			want: "Set this to any number and change it whenever `token_wo` changes.",
		},
		{
			name: "deduplicates YAML-folded Upjet suffix fragment",
			in:   "creates) the resource. URL of the MCP server. Cannot be updated in place: changing it replaces (destroys and re-creates) the resource.",
			want: "URL of the MCP server. Cannot be updated in place: changing it replaces (destroys and re-creates) the resource.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := cleanDescription(tc.in); got != tc.want {
				t.Errorf("cleanDescription() = %q, want %q", got, tc.want)
			}
		})
	}
}
