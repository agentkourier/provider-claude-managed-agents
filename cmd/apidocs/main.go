// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Command apidocs generates a deterministic Markdown API reference from the
// provider's CRDs under package/crds/.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	crdDir := flag.String("crds", "package/crds", "Directory containing CRD YAML files")
	outPath := flag.String("out", "docs/api-reference.md", "Output Markdown file path")
	check := flag.Bool("check", false, "Exit non-zero if the output file differs from generated output")
	flag.Parse()

	rendered, err := RenderDir(*crdDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "apidocs: %v\n", err)
		os.Exit(1)
	}

	if *check {
		existing, err := os.ReadFile(*outPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "apidocs: reading %s: %v\n", *outPath, err)
			os.Exit(1)
		}
		if !bytes.Equal(existing, rendered) {
			fmt.Fprintf(os.Stderr, "apidocs: %s is out of date; run `go run ./cmd/apidocs`\n", *outPath)
			os.Exit(1)
		}
		return
	}

	if err := os.MkdirAll(filepath.Dir(*outPath), 0o750); err != nil {
		fmt.Fprintf(os.Stderr, "apidocs: creating directory for %s: %v\n", *outPath, err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, rendered, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "apidocs: writing %s: %v\n", *outPath, err)
		os.Exit(1)
	}
}
