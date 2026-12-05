// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config_test

import (
	"os"
	"path/filepath"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

// TestProviderConfigExamplesHaveRequiredFields checks that the ProviderConfig
// and ClusterProviderConfig examples set every field their CRDs require, which
// the API server would otherwise refuse when they are applied.
func TestProviderConfigExamplesHaveRequiredFields(t *testing.T) {
	crds := map[string]*apiextensionsv1.CustomResourceDefinition{}
	for _, name := range []string{"providerconfigs", "clusterproviderconfigs"} {
		b, err := os.ReadFile(filepath.Join("..", "package", "crds", "anthropic.m.agentkourier.dev_"+name+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.Unmarshal(b, crd); err != nil {
			t.Fatal(err)
		}
		crds[crd.Spec.Names.Kind] = crd
	}

	examples, err := filepath.Glob(filepath.Join("..", "examples", "namespaced", "providerconfig", "*.yaml"))
	if err != nil || len(examples) == 0 {
		t.Fatalf("no ProviderConfig examples (err %v)", err)
	}
	for _, f := range examples {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			var obj map[string]any
			if err := yaml.Unmarshal(b, &obj); err != nil {
				t.Fatal(err)
			}
			kind, _ := obj["kind"].(string)
			crd, ok := crds[kind]
			if !ok {
				t.Fatalf("no CRD for kind %q", kind)
			}
			for _, missing := range missingRequired(*crd.Spec.Versions[0].Schema.OpenAPIV3Schema, obj, kind) {
				t.Errorf("%s does not set %s, which the CRD requires", f, missing)
			}
		})
	}
}

// missingRequired lists the fields s requires that v, and each object in v
// that s describes, leaves out.
func missingRequired(s apiextensionsv1.JSONSchemaProps, v any, at string) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	var out []string
	for _, r := range s.Required {
		if _, ok := m[r]; !ok {
			out = append(out, at+"."+r)
		}
	}
	for k, child := range m {
		if p, ok := s.Properties[k]; ok {
			out = append(out, missingRequired(p, child, at+"."+k)...)
		}
	}
	return out
}
