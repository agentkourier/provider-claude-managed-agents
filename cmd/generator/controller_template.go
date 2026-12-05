// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"

	"github.com/crossplane/upjet/v2/pkg/pipeline/templates"
)

// lateInitPackage is the package whose Connecter every generated controller
// wraps its connector in.
const lateInitPackage = "/internal/controller/lateinit"

// controllerTemplate returns Upjet's controller template with the connector
// wrapped in lateinit.Connecter, so that a reconcile that late-initializes the
// spec does not also apply the plan Upjet made before it (see package
// lateinit). modulePath is the provider's module. It fails when Upjet's
// template no longer holds, exactly once, the text an edit replaces.
func controllerTemplate(modulePath string) (string, error) {
	edits := [][2]string{
		{"\t{{ .Imports }}\n", "\t\"" + modulePath + lateInitPackage + "\"\n\t{{ .Imports }}\n"},
		{"managed.WithExternalConnecter(\n",
			"managed.WithExternalConnecter(lateinit.Connecter(o.Provider.Resources[\"{{ .ResourceType }}\"],\n"},
		{"\t\t),\n\t\tmanaged.WithLogger(", "\t\t)),\n\t\tmanaged.WithLogger("},
	}
	t := templates.ControllerTemplate
	for _, e := range edits {
		if n := strings.Count(t, e[0]); n != 1 {
			return "", fmt.Errorf("upjet's controller template holds %q %d times, want once: re-derive the edit", e[0], n)
		}
		t = strings.Replace(t, e[0], e[1], 1)
	}
	return t, nil
}
