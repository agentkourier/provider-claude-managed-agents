// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func baseVaultCRD() *apiextensionsv1.CustomResourceDefinition {
	minLen := int64(1)
	maxLen := int64(255)
	minItems := int64(1)
	maxItems := int64(16)
	minVal := 1.0
	maxVal := 100.0
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "vaults.managedagents.anthropic.m.agentkourier.dev"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "managedagents.anthropic.m.agentkourier.dev",
			Names: apiextensionsv1.CustomResourceDefinitionNames{Kind: "Vault"},
			Scope: apiextensionsv1.NamespaceScoped,
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{
				{
					Name:    "v1alpha1",
					Served:  true,
					Storage: true,
					Schema: &apiextensionsv1.CustomResourceValidation{
						OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
							Type: "object",
							Properties: map[string]apiextensionsv1.JSONSchemaProps{
								"spec": {
									Type:     "object",
									Required: []string{"forProvider"},
									XValidations: apiextensionsv1.ValidationRules{
										{Rule: "has(self.forProvider)"},
									},
									Properties: map[string]apiextensionsv1.JSONSchemaProps{
										"forProvider": {
											Type: "object",
											Properties: map[string]apiextensionsv1.JSONSchemaProps{
												"displayName": {
													Type:      "string",
													MinLength: &minLen,
													MaxLength: &maxLen,
													Pattern:   "^[a-z0-9-]+$",
												},
												"mode": {
													Type: "string",
													Enum: []apiextensionsv1.JSON{
														{Raw: []byte(`"standard"`)},
														{Raw: []byte(`"strict"`)},
													},
												},
												"count": {
													Type:    "integer",
													Format:  "int32",
													Minimum: &minVal,
													Maximum: &maxVal,
												},
												"tags": {
													Type:     "array",
													MinItems: &minItems,
													MaxItems: &maxItems,
													Items: &apiextensionsv1.JSONSchemaPropsOrArray{
														Schema: &apiextensionsv1.JSONSchemaProps{Type: "string"},
													},
												},
												"metadata": {
													Type: "object",
													AdditionalProperties: &apiextensionsv1.JSONSchemaPropsOrBool{
														Schema: &apiextensionsv1.JSONSchemaProps{Type: "string"},
													},
												},
												"nullableField": {
													Type:     "string",
													Nullable: true,
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func TestCompareCRDsCompatibleChanges(t *testing.T) {
	base := map[string]*apiextensionsv1.CustomResourceDefinition{
		"vaults.managedagents.anthropic.m.agentkourier.dev": baseVaultCRD(),
	}
	headCRD := baseVaultCRD()
	spec := headCRD.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
	fp := spec.Properties["forProvider"]

	// Compatible: add an optional field, add an optional nested object with required subfields.
	fp.Properties["description"] = apiextensionsv1.JSONSchemaProps{Type: "string"}
	fp.Properties["nested"] = apiextensionsv1.JSONSchemaProps{
		Type:     "object",
		Required: []string{"requiredInsideNewObject"},
		Properties: map[string]apiextensionsv1.JSONSchemaProps{
			"requiredInsideNewObject": {Type: "string"},
		},
	}
	// Compatible: widen enum by adding a new value.
	mode := fp.Properties["mode"]
	mode.Enum = append(mode.Enum, apiextensionsv1.JSON{Raw: []byte(`"permissive"`)})
	fp.Properties["mode"] = mode
	// Compatible: remove pattern and relax bounds.
	dn := fp.Properties["displayName"]
	dn.Pattern = ""
	dn.MinLength = nil
	newMax := int64(512)
	dn.MaxLength = &newMax
	fp.Properties["displayName"] = dn
	// Compatible: widen int32 -> int64 and relax numeric bounds.
	cnt := fp.Properties["count"]
	cnt.Format = "int64"
	lo := 0.0
	hi := 200.0
	cnt.Minimum = &lo
	cnt.Maximum = &hi
	fp.Properties["count"] = cnt
	// Compatible: remove a CEL validation rule.
	spec.XValidations = nil
	spec.Properties["forProvider"] = fp
	headCRD.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"] = spec

	// Compatible: add a new CRD version and migrate storage while keeping v1alpha1 served.
	headCRD.Spec.Versions[0].Storage = false
	v1beta1 := *headCRD.Spec.Versions[0].DeepCopy()
	v1beta1.Name = "v1beta1"
	v1beta1.Storage = true
	headCRD.Spec.Versions = append(headCRD.Spec.Versions, v1beta1)

	// Compatible: add a brand-new CRD.
	newCRD := baseVaultCRD()
	newCRD.Name = "agents.managedagents.anthropic.m.agentkourier.dev"
	newCRD.Spec.Names.Kind = "Agent"

	head := map[string]*apiextensionsv1.CustomResourceDefinition{
		headCRD.Name: headCRD,
		newCRD.Name:  newCRD,
	}

	if got := CompareCRDs(base, head); len(got) != 0 {
		t.Fatalf("CompareCRDs() reported unexpected breaking changes: %v", got)
	}
}

func TestCompareCRDsBreakingChanges(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(head map[string]*apiextensionsv1.CustomResourceDefinition)
		wantSub string
	}{
		{
			name: "removed CRD",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				delete(head, "vaults.managedagents.anthropic.m.agentkourier.dev")
			},
			wantSub: "CRD was removed",
		},
		{
			name: "changed group",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Group = "other.group"
			},
			wantSub: "spec.group changed",
		},
		{
			name: "changed kind",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Names.Kind = "SecretVault"
			},
			wantSub: "spec.names.kind changed",
		},
		{
			name: "changed scope",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Scope = apiextensionsv1.ClusterScoped
			},
			wantSub: "spec.scope changed",
		},
		{
			name: "removed served and stored version",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions = nil
			},
			wantSub: "served and stored version was removed",
		},
		{
			name: "unserved version",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Served = false
			},
			wantSub: "previously served version is no longer served",
		},
		{
			name: "no storage version remains",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Storage = false
			},
			wantSub: "no replacement storage version exists",
		},
		{
			name: "removed schema",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema = nil
			},
			wantSub: "OpenAPIV3Schema was removed",
		},
		{
			name: "removed field",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				delete(head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"].Properties, "displayName")
			},
			wantSub: ".spec.forProvider.displayName: field was removed",
		},
		{
			name: "changed field type",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				dn := fp.Properties["displayName"]
				dn.Type = "integer"
				fp.Properties["displayName"] = dn
			},
			wantSub: `.spec.forProvider.displayName: type changed from "string" to "integer"`,
		},
		{
			name: "newly required existing field",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				spec := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
				fp := spec.Properties["forProvider"]
				fp.Required = []string{"displayName"}
				spec.Properties["forProvider"] = fp
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"] = spec
			},
			wantSub: ".spec.forProvider.displayName: field became required",
		},
		{
			name: "tightened enum removes value",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				mode := fp.Properties["mode"]
				mode.Enum = mode.Enum[:1]
				fp.Properties["mode"] = mode
			},
			wantSub: `.spec.forProvider.mode: enum value "strict" was removed`,
		},
		{
			name: "tightened enum added to unconstrained field",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				dn := fp.Properties["displayName"]
				dn.Enum = []apiextensionsv1.JSON{{Raw: []byte(`"only"`)}}
				fp.Properties["displayName"] = dn
			},
			wantSub: ".spec.forProvider.displayName: enum constraint was added",
		},
		{
			name: "changed pattern",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				dn := fp.Properties["displayName"]
				dn.Pattern = "^[a-z]+$"
				fp.Properties["displayName"] = dn
			},
			wantSub: ".spec.forProvider.displayName: pattern changed",
		},
		{
			name: "added pattern",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				mode := fp.Properties["mode"]
				mode.Pattern = "^s"
				fp.Properties["mode"] = mode
			},
			wantSub: `.spec.forProvider.mode: pattern "^s" was added`,
		},
		{
			name: "tightened minLength and maxLength",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				dn := fp.Properties["displayName"]
				hi := int64(10)
				dn.MinLength = &hi
				fp.Properties["displayName"] = dn
			},
			wantSub: ".spec.forProvider.displayName: minLength increased from 1 to 10",
		},
		{
			name: "tightened numeric minimum",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				cnt := fp.Properties["count"]
				hi := 5.0
				cnt.Minimum = &hi
				fp.Properties["count"] = cnt
			},
			wantSub: ".spec.forProvider.count: minimum increased from 1 to 5",
		},
		{
			name: "changed array item type",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				tags := fp.Properties["tags"]
				tags.Items.Schema.Type = "integer"
				fp.Properties["tags"] = tags
			},
			wantSub: `.spec.forProvider.tags[]: type changed from "string" to "integer"`,
		},
		{
			name: "changed map value type",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				md := fp.Properties["metadata"]
				md.AdditionalProperties.Schema.Type = "boolean"
				fp.Properties["metadata"] = md
			},
			wantSub: `.spec.forProvider.metadata[*]: type changed from "string" to "boolean"`,
		},
		{
			name: "nullable tightened",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				fp := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["forProvider"]
				nf := fp.Properties["nullableField"]
				nf.Nullable = false
				fp.Properties["nullableField"] = nf
			},
			wantSub: ".spec.forProvider.nullableField: nullable changed from true to false",
		},
		{
			name: "added CEL validation rule",
			mutate: func(head map[string]*apiextensionsv1.CustomResourceDefinition) {
				spec := head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"]
				spec.XValidations = append(spec.XValidations, apiextensionsv1.ValidationRule{Rule: "size(self.forProvider.displayName) > 3"})
				head["vaults.managedagents.anthropic.m.agentkourier.dev"].Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"] = spec
			},
			wantSub: "x-kubernetes-validations rule",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := map[string]*apiextensionsv1.CustomResourceDefinition{
				"vaults.managedagents.anthropic.m.agentkourier.dev": baseVaultCRD(),
			}
			head := map[string]*apiextensionsv1.CustomResourceDefinition{
				"vaults.managedagents.anthropic.m.agentkourier.dev": baseVaultCRD(),
			}
			tc.mutate(head)
			got := CompareCRDs(base, head)
			if len(got) == 0 {
				t.Fatalf("expected breaking change containing %q, got none", tc.wantSub)
			}
			found := false
			for _, c := range got {
				if strings.Contains(c.String(), tc.wantSub) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("breaking changes %v do not contain %q", got, tc.wantSub)
			}
		})
	}
}

func TestSelectLatestReleaseTag(t *testing.T) {
	cases := []struct {
		name    string
		tags    []string
		want    string
		wantErr bool
	}{
		{
			name: "stable beats prerelease",
			tags: []string{"v0.1.0-rc.1", "v0.1.0", "v0.2.0-rc.1"},
			want: "v0.1.0",
		},
		{
			name: "semver numeric ordering",
			tags: []string{"v0.2.0", "v0.10.0", "v0.9.5"},
			want: "v0.10.0",
		},
		{
			name: "falls back to prerelease when no stable exists",
			tags: []string{"v0.1.0-rc.1", "v0.1.0-rc.2"},
			want: "v0.1.0-rc.2",
		},
		{
			name: "ignores non-semver tags",
			tags: []string{"vnext", "release-1", "v0.1.0"},
			want: "v0.1.0",
		},
		{
			name:    "no valid tags",
			tags:    []string{"", "not-a-tag"},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectLatestReleaseTag(tc.tags)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("selectLatestReleaseTag(%v) = %q, want error", tc.tags, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("selectLatestReleaseTag(%v) error = %v", tc.tags, err)
			}
			if got != tc.want {
				t.Fatalf("selectLatestReleaseTag(%v) = %q, want %q", tc.tags, got, tc.want)
			}
		})
	}
}

func TestLoadCRDsAgainstCurrentRepo(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	headCRDs, err := loadCRDsDir(filepath.Join(root, "package", "crds"))
	if err != nil {
		t.Fatalf("loadCRDsDir() error = %v", err)
	}
	if len(headCRDs) != 10 {
		t.Fatalf("loaded %d CRDs, want 10", len(headCRDs))
	}
	if changes := CompareCRDs(headCRDs, headCRDs); len(changes) != 0 {
		t.Fatalf("self-comparison reported changes: %v", changes)
	}

	// Verify git-based loading against a temporary git repo.
	repo := t.TempDir()
	crdDir := filepath.Join(repo, "package", "crds")
	if err := os.MkdirAll(crdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(filepath.Join(root, "package", "crds", "managedagents.anthropic.m.agentkourier.dev_vaults.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crdDir, "vaults.yaml"), src, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for _, args := range [][]string{
		{"init"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"config", "commit.gpgsign", "false"},
		{"config", "tag.gpgsign", "false"},
		{"add", "package/crds/vaults.yaml"},
		{"commit", "-m", "init"},
		{"tag", "v0.1.0-rc.1"},
		{"tag", "v0.1.0"},
	} {
		if _, err := runGit(ctx, repo, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}

	tag, err := latestReleaseTag(ctx, repo)
	if err != nil {
		t.Fatalf("latestReleaseTag() error = %v", err)
	}
	if tag != "v0.1.0" {
		t.Fatalf("latestReleaseTag() = %q, want v0.1.0", tag)
	}
	gitCRDs, err := loadCRDsGit(ctx, repo, tag, "package/crds")
	if err != nil {
		t.Fatalf("loadCRDsGit() error = %v", err)
	}
	if len(gitCRDs) != 1 {
		t.Fatalf("loadCRDsGit() loaded %d CRDs, want 1", len(gitCRDs))
	}
	if changes := CompareCRDs(gitCRDs, gitCRDs); len(changes) != 0 {
		t.Fatalf("CompareCRDs() unexpected changes: %v", changes)
	}
}
