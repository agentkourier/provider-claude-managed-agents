// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config_test

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	xpapiextv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xppkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	xppkgv1beta1 "github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kjson "k8s.io/apimachinery/pkg/runtime/serializer/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/kube-openapi/pkg/validation/strfmt"
	"k8s.io/kube-openapi/pkg/validation/validate"
	"sigs.k8s.io/yaml"
)

type readmeSnippet struct {
	source string
	line   int
	body   string
}

var heredocStart = regexp.MustCompile(`<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?\s*$`)

// extractREADMEYAML collects fenced yaml code blocks and kubectl YAML heredocs
// inside fenced sh blocks from markdown text.
func extractREADMEYAML(markdown string) []readmeSnippet {
	lines := strings.Split(markdown, "\n")
	var out []readmeSnippet

	inFence := false
	fenceLang := ""
	fenceIndent := ""
	fenceStart := 0
	var fenceLines []string

	for i, line := range lines {
		lineNum := i + 1
		trimmed := strings.TrimLeft(line, " \t")
		if !inFence {
			if strings.HasPrefix(trimmed, "```") {
				inFence = true
				fenceLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				fenceIndent = line[:len(line)-len(trimmed)]
				fenceStart = lineNum + 1
				fenceLines = nil
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			switch fenceLang {
			case "yaml":
				out = append(out, readmeSnippet{
					source: "yaml",
					line:   fenceStart,
					body:   strings.Join(fenceLines, "\n"),
				})
			case "sh", "bash":
				out = append(out, extractShellHeredocs(fenceLines, fenceStart)...)
			}
			inFence = false
			fenceLang = ""
			fenceIndent = ""
			fenceLines = nil
			continue
		}
		fenceLines = append(fenceLines, strings.TrimPrefix(line, fenceIndent))
	}
	return out
}

func extractShellHeredocs(lines []string, startLine int) []readmeSnippet {
	var out []readmeSnippet
	for i := 0; i < len(lines); i++ {
		if !strings.Contains(lines[i], "kubectl") {
			continue
		}
		m := heredocStart.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		delim := m[1]
		docStart := startLine + i + 1
		var docLines []string
		for i++; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == delim {
				out = append(out, readmeSnippet{
					source: "sh-heredoc",
					line:   docStart,
					body:   strings.Join(docLines, "\n"),
				})
				break
			}
			docLines = append(docLines, lines[i])
		}
	}
	return out
}

// TestREADMEYAMLSnippetsValid validates YAML manifests embedded in README.md:
// Crossplane pkg/apiextensions objects strictly against Crossplane v2 Go types,
// built-in Kubernetes objects strictly against client-go's scheme, and provider
// resources against the generated CRDs in package/crds.
func TestREADMEYAMLSnippetsValid(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}

	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		clientgoscheme.AddToScheme,
		xppkgv1.AddToScheme,
		xppkgv1beta1.AddToScheme,
		xpapiextv1alpha1.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	strict := kjson.NewSerializerWithOptions(kjson.DefaultMetaFactory, scheme, scheme,
		kjson.SerializerOptions{Yaml: true, Strict: true})
	crds := readCRDs(t)

	snippets := extractREADMEYAML(string(b))
	if len(snippets) == 0 {
		t.Fatal("no YAML snippets found in README.md")
	}

	seen := map[schema.GroupVersionKind]int{}
	for _, s := range snippets {
		r := utilyaml.NewYAMLReader(bufio.NewReader(strings.NewReader(s.body)))
		docIdx := 0
		for {
			doc, err := r.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("README.md:%d (%s): reading YAML document %d: %v", s.line, s.source, docIdx, err)
			}
			docIdx++

			var obj map[string]any
			if err := yaml.Unmarshal(doc, &obj); err != nil {
				t.Errorf("README.md:%d (%s doc %d): invalid YAML: %v", s.line, s.source, docIdx, err)
				continue
			}
			if obj == nil {
				continue
			}

			apiVersion, hasAPIVersion := obj["apiVersion"].(string)
			kind, hasKind := obj["kind"].(string)
			if !hasAPIVersion && !hasKind {
				// Partial YAML snippet (for example, a spec fragment); syntax was checked above.
				continue
			}
			if !hasAPIVersion || !hasKind || apiVersion == "" || kind == "" {
				t.Errorf("README.md:%d (%s doc %d): manifest has apiVersion=%q kind=%q; both must be non-empty",
					s.line, s.source, docIdx, apiVersion, kind)
				continue
			}

			gvk := schema.FromAPIVersionAndKind(apiVersion, kind)
			seen[gvk]++

			name := fmt.Sprintf("L%d_%s_%d_%s", s.line, s.source, docIdx, kind)
			t.Run(name, func(t *testing.T) {
				if crd, ok := crds[gvk]; ok {
					if res := validate.NewSchemaValidator(crd.openAPI, nil, "", strfmt.Default).Validate(obj); !res.IsValid() {
						for _, err := range res.Errors {
							t.Errorf("schema: %v", err)
						}
					}
					copied := deepCopyJSON(t, obj)
					if unknown := pruning.PruneWithOptions(copied, crd.structural, true,
						structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true}); len(unknown) > 0 {
						t.Errorf("fields the CRD does not have: %v", unknown)
					}
					for _, missing := range missingRequired(*crd.v1, obj, kind) {
						t.Errorf("missing required field %s", missing)
					}
					for _, err := range ruleErrors(crd.v1, obj) {
						t.Error(err)
					}
					return
				}

				if _, _, err := strict.Decode(doc, nil, nil); err != nil {
					t.Errorf("strict decode failed for %s: %v", gvk, err)
				}
			})
		}
	}

	wantGVKs := []schema.GroupVersionKind{
		{Group: "pkg.crossplane.io", Version: "v1", Kind: "Provider"},
		{Group: "pkg.crossplane.io", Version: "v1beta1", Kind: "DeploymentRuntimeConfig"},
		{Group: "pkg.crossplane.io", Version: "v1beta1", Kind: "ImageConfig"},
		{Group: "apiextensions.crossplane.io", Version: "v1alpha1", Kind: "ManagedResourceActivationPolicy"},
		{Group: "anthropic.m.agentkourier.dev", Version: "v1beta1", Kind: "ProviderConfig"},
		{Group: "anthropic.m.agentkourier.dev", Version: "v1beta1", Kind: "ClusterProviderConfig"},
		{Group: managedGroup, Version: "v1alpha1", Kind: "Vault"},
		{Group: "", Version: "v1", Kind: "Namespace"},
	}
	for _, gvk := range wantGVKs {
		if seen[gvk] == 0 {
			t.Errorf("expected README.md to contain at least one %s manifest, found 0", gvk)
		}
	}
}
