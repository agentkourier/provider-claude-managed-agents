// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"regexp"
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
		m := wrapped.FindStringSubmatch(string(b))
		if m == nil {
			t.Errorf("%s does not wrap its Terraform connector in lateinit.Connecter", f)
			continue
		}
		if m[1] != m[2] {
			t.Errorf("%s passes lateinit.Connecter the config of %s and wraps the connector of %s", f, m[1], m[2])
		}
	}
}

// wrapped matches the wrapped connector, capturing the resource whose config
// lateinit.Connecter gets and the one the wrapped connector serves.
var wrapped = regexp.MustCompile(`managed\.WithExternalConnecter\(lateinit\.Connecter\(o\.Provider\.Resources\["([^"]+)"\],\s*` +
	`tjcontroller\.NewTerraformPluginFrameworkConnector\(mgr\.GetClient\(\), o\.SetupFn, o\.Provider\.Resources\["([^"]+)"\]`)
