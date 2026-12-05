// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Command generator runs Upjet's code generation for the provider's
// namespaced managed resources. pipeline.Run generates cluster-scoped kinds
// whenever it runs, so this runs the namespaced pipeline alone, with the
// directories pipeline.Run gives it. pipeline.Run also registers two
// post-generation hooks this cannot (they are unexported); both act only on
// resources with previous API versions, which this provider has none of
// (config's TestNoVersionLifecycle fails if one appears).
//
// The controllers are generated from Upjet's template with the connector
// wrapped in lateinit.Connecter (see controllerTemplate).
//
// On every Upjet bump, re-diff upjet's pkg/pipeline/run.go (pipeline.Run)
// against this file: a new step there, a new hook or a new directory, is not
// picked up here.
package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/crossplane/upjet/v2/pkg/pipeline"
	tjtypes "github.com/crossplane/upjet/v2/pkg/types"

	"github.com/agentkourier/provider-claude-managed-agents/config"
)

func main() {
	if len(os.Args) < 2 || os.Args[1] == "" {
		fmt.Fprintln(os.Stderr, "usage: generator <root directory>")
		os.Exit(2)
	}
	rootDir, err := filepath.Abs(os.Args[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot make %q absolute: %v\n", os.Args[1], err)
		os.Exit(1)
	}

	pc := config.GetProviderNamespaced()
	if pc.ControllerTemplate, err = controllerTemplate(pc.ModulePath); err != nil {
		fmt.Fprintf(os.Stderr, "cannot build the controller template: %v\n", err)
		os.Exit(1)
	}
	r := &pipeline.PipelineRunner{
		DirAPIs:        filepath.Join(rootDir, "apis", "namespaced"),
		DirControllers: filepath.Join(rootDir, "internal", "controller", "namespaced"),
		DirExamples:    filepath.Join(rootDir, "examples-generated", "namespaced"),
		DirHack:        filepath.Join(rootDir, "hack"),

		ModulePathAPIs:        filepath.Join(pc.ModulePath, "apis", "namespaced"),
		ModulePathControllers: filepath.Join(pc.ModulePath, "internal", "controller", "namespaced"),

		Scope: tjtypes.CRDScopeNamespaced,
	}
	r.Run(pc)
}
