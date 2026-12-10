// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Command crddiff checks Kubernetes CustomResourceDefinitions in the working
// tree for backward-incompatible schema and metadata changes relative to a
// baseline (by default the repository's latest stable semver v* git tag).
//
//	crddiff [-base-ref REF | -base-dir DIR] [-head-dir DIR] [-crd-path PATH] [-repo DIR]
//
// Exit codes:
//   - 0: no backward-incompatible CRD changes detected.
//   - 1: one or more backward-incompatible changes detected (printed to stderr).
//   - 2: invalid arguments or unable to load base/head CRDs.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

func main() {
	baseRef := flag.String("base-ref", "", "git ref to compare against (default: latest stable v* release tag)")
	baseDir := flag.String("base-dir", "", "directory of baseline CRD YAML files (overrides -base-ref)")
	headDir := flag.String("head-dir", "package/crds", "directory of current CRD YAML files")
	crdPath := flag.String("crd-path", "package/crds", "path to CRD YAML files inside the git ref")
	repo := flag.String("repo", ".", "path to git repository")
	flag.Usage = func() {
		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "usage: %s [-base-ref REF | -base-dir DIR] [-head-dir DIR] [-crd-path PATH] [-repo DIR]\n", filepath.Base(os.Args[0]))
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if *baseRef != "" && *baseDir != "" {
		fmt.Fprintln(os.Stderr, "error: -base-ref and -base-dir are mutually exclusive")
		os.Exit(2)
	}

	ctx := context.Background()
	var (
		baseCRDs  map[string]*apiextensionsv1.CustomResourceDefinition
		baseLabel string
		err       error
	)
	if *baseDir != "" {
		baseLabel = *baseDir
		baseCRDs, err = loadCRDsDir(*baseDir)
	} else {
		ref := *baseRef
		if ref == "" {
			ref, err = latestReleaseTag(ctx, *repo)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				os.Exit(2)
			}
		}
		baseLabel = ref
		baseCRDs, err = loadCRDsGit(ctx, *repo, ref, *crdPath)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: load base CRDs (%s): %v\n", baseLabel, err)
		os.Exit(2)
	}

	headCRDs, err := loadCRDsDir(*headDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: load head CRDs (%s): %v\n", *headDir, err)
		os.Exit(2)
	}

	changes := CompareCRDs(baseCRDs, headCRDs)
	if len(changes) > 0 {
		for _, c := range changes {
			fmt.Fprintln(os.Stderr, c.String())
		}
		fmt.Fprintf(os.Stderr, "error: %d backward-incompatible CRD change(s) against %s\n", len(changes), baseLabel)
		os.Exit(1)
	}

	fmt.Printf("ok: %d CRDs in %s are backward-compatible with %s\n", len(headCRDs), *headDir, baseLabel)
}
