// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestControllerTemplateWrapsTheConnector(t *testing.T) {
	tmpl, err := controllerTemplate("example.com/provider")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"\"example.com/provider/internal/controller/lateinit\"\n",
		"managed.WithExternalConnecter(lateinit.Connecter(o.Provider.Resources[\"{{ .ResourceType }}\"],\n",
		"\t\t)),\n\t\tmanaged.WithLogger(",
	} {
		if strings.Count(tmpl, want) != 1 {
			t.Errorf("the template does not hold %q once", want)
		}
	}
}

// TestGeneratedControllersWrapTheConnector fails when the committed
// controllers were generated without the template above.
func TestGeneratedControllersWrapTheConnector(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "internal", "controller", "namespaced", "*", "*", "zz_controller.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("found no generated controllers")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "managed.WithExternalConnecter(lateinit.Connecter(o.Provider.Resources[") {
			t.Errorf("%s does not wrap its connector in lateinit.Connecter", f)
		}
	}
}
