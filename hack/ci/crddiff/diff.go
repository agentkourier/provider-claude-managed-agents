// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	sigsyaml "sigs.k8s.io/yaml"
)

// BreakingChange is a single backward-incompatible change between a base and
// head CustomResourceDefinition set.
type BreakingChange struct {
	CRD     string
	Version string
	Path    string
	Message string
}

// String formats a breaking change for human-readable output.
func (b BreakingChange) String() string {
	switch {
	case b.Version == "":
		return fmt.Sprintf("%s: %s", b.CRD, b.Message)
	case b.Path == "":
		return fmt.Sprintf("%s (%s): %s", b.CRD, b.Version, b.Message)
	default:
		return fmt.Sprintf("%s (%s) %s: %s", b.CRD, b.Version, b.Path, b.Message)
	}
}

// CompareCRDs compares head against base and returns every backward-incompatible
// change sorted deterministically.
func CompareCRDs(base, head map[string]*apiextensionsv1.CustomResourceDefinition) []BreakingChange {
	var changes []BreakingChange
	for _, name := range sortedKeys(base) {
		bCRD := base[name]
		hCRD, ok := head[name]
		if !ok {
			changes = append(changes, BreakingChange{
				CRD:     name,
				Message: "CRD was removed",
			})
			continue
		}
		if bCRD.Spec.Group != hCRD.Spec.Group {
			changes = append(changes, BreakingChange{
				CRD:     name,
				Message: fmt.Sprintf("spec.group changed from %q to %q", bCRD.Spec.Group, hCRD.Spec.Group),
			})
		}
		if bCRD.Spec.Names.Kind != hCRD.Spec.Names.Kind {
			changes = append(changes, BreakingChange{
				CRD:     name,
				Message: fmt.Sprintf("spec.names.kind changed from %q to %q", bCRD.Spec.Names.Kind, hCRD.Spec.Names.Kind),
			})
		}
		if bCRD.Spec.Scope != hCRD.Spec.Scope {
			changes = append(changes, BreakingChange{
				CRD:     name,
				Message: fmt.Sprintf("spec.scope changed from %q to %q", bCRD.Spec.Scope, hCRD.Spec.Scope),
			})
		}

		headVersions := make(map[string]apiextensionsv1.CustomResourceDefinitionVersion, len(hCRD.Spec.Versions))
		headHasStorage := false
		for _, v := range hCRD.Spec.Versions {
			headVersions[v.Name] = v
			if v.Storage {
				headHasStorage = true
			}
		}

		baseVersions := slices.Clone(bCRD.Spec.Versions)
		slices.SortFunc(baseVersions, func(a, b apiextensionsv1.CustomResourceDefinitionVersion) int {
			return cmp.Compare(a.Name, b.Name)
		})

		for _, bv := range baseVersions {
			hv, ok := headVersions[bv.Name]
			if !ok {
				changes = append(changes, BreakingChange{
					CRD:     name,
					Version: bv.Name,
					Message: removedVersionMessage(bv),
				})
				continue
			}
			if bv.Served && !hv.Served {
				changes = append(changes, BreakingChange{
					CRD:     name,
					Version: bv.Name,
					Message: "previously served version is no longer served",
				})
			}
			if bv.Storage && !hv.Storage && !headHasStorage {
				changes = append(changes, BreakingChange{
					CRD:     name,
					Version: bv.Name,
					Message: "stored version is no longer stored and no replacement storage version exists",
				})
			}

			bSchema := versionSchema(bv)
			hSchema := versionSchema(hv)
			if bSchema != nil && hSchema == nil {
				changes = append(changes, BreakingChange{
					CRD:     name,
					Version: bv.Name,
					Message: "OpenAPIV3Schema was removed",
				})
				continue
			}
			if bSchema != nil && hSchema != nil {
				diffSchema(name, bv.Name, "$", bSchema, hSchema, &changes)
			}
		}
	}

	slices.SortFunc(changes, func(a, b BreakingChange) int {
		if c := cmp.Compare(a.CRD, b.CRD); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Version, b.Version); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
	return changes
}

func removedVersionMessage(v apiextensionsv1.CustomResourceDefinitionVersion) string {
	switch {
	case v.Served && v.Storage:
		return "served and stored version was removed"
	case v.Served:
		return "served version was removed"
	case v.Storage:
		return "stored version was removed"
	default:
		return "version was removed"
	}
}

func versionSchema(v apiextensionsv1.CustomResourceDefinitionVersion) *apiextensionsv1.JSONSchemaProps {
	if v.Schema == nil {
		return nil
	}
	return v.Schema.OpenAPIV3Schema
}

func diffSchema(crd, version, path string, base, head *apiextensionsv1.JSONSchemaProps, out *[]BreakingChange) {
	add := func(p, msg string) {
		*out = append(*out, BreakingChange{CRD: crd, Version: version, Path: p, Message: msg})
	}

	if base.Type != head.Type {
		add(path, fmt.Sprintf("type changed from %q to %q", base.Type, head.Type))
		return
	}

	if head.Format != "" && base.Format != head.Format && !isFormatWidening(base.Format, head.Format) {
		if base.Format == "" {
			add(path, fmt.Sprintf("format %q was added", head.Format))
		} else {
			add(path, fmt.Sprintf("format changed from %q to %q", base.Format, head.Format))
		}
	}

	if base.Nullable && !head.Nullable {
		add(path, "nullable changed from true to false")
	}
	if base.XIntOrString && !head.XIntOrString {
		add(path, "x-kubernetes-int-or-string changed from true to false")
	}
	if boolVal(base.XPreserveUnknownFields) && !boolVal(head.XPreserveUnknownFields) {
		add(path, "x-kubernetes-preserve-unknown-fields changed from true to false")
	}

	diffEnum(path, base.Enum, head.Enum, add)

	if head.Pattern != "" {
		if base.Pattern == "" {
			add(path, fmt.Sprintf("pattern %q was added", head.Pattern))
		} else if base.Pattern != head.Pattern {
			add(path, fmt.Sprintf("pattern changed from %q to %q", base.Pattern, head.Pattern))
		}
	}

	diffBounds(path, base, head, add)
	diffValidations(path, base.XValidations, head.XValidations, add)
	diffRequired(path, base.Required, head.Required, add)

	for _, prop := range sortedKeys(base.Properties) {
		bProp := base.Properties[prop]
		hProp, ok := head.Properties[prop]
		cp := childPath(path, prop)
		if !ok {
			add(cp, "field was removed")
			continue
		}
		diffSchema(crd, version, cp, &bProp, &hProp, out)
	}

	if base.Items != nil && base.Items.Schema != nil {
		if head.Items == nil || head.Items.Schema == nil {
			add(path, "array items schema was removed")
		} else {
			diffSchema(crd, version, path+"[]", base.Items.Schema, head.Items.Schema, out)
		}
	}

	if base.AdditionalProperties != nil {
		baseAllows := base.AdditionalProperties.Allows || base.AdditionalProperties.Schema != nil
		if baseAllows && head.AdditionalProperties != nil && !head.AdditionalProperties.Allows && head.AdditionalProperties.Schema == nil {
			add(path, "additionalProperties changed to disallow extra keys")
		}
		if base.AdditionalProperties.Schema != nil {
			if head.AdditionalProperties == nil || head.AdditionalProperties.Schema == nil {
				add(path, "additionalProperties schema was removed")
			} else {
				diffSchema(crd, version, path+"[*]", base.AdditionalProperties.Schema, head.AdditionalProperties.Schema, out)
			}
		}
	}
}

func isFormatWidening(baseFormat, headFormat string) bool {
	return (baseFormat == "int32" && headFormat == "int64") ||
		(baseFormat == "float" && headFormat == "double")
}

func boolVal(p *bool) bool {
	return p != nil && *p
}

func diffEnum(path string, baseEnum, headEnum []apiextensionsv1.JSON, add func(string, string)) {
	if len(headEnum) == 0 {
		return
	}
	if len(baseEnum) == 0 {
		add(path, "enum constraint was added")
		return
	}
	headSet := make(map[string]bool, len(headEnum))
	for _, v := range headEnum {
		headSet[canonicalJSON(v.Raw)] = true
	}
	var removed []string
	for _, v := range baseEnum {
		key := canonicalJSON(v.Raw)
		if !headSet[key] {
			removed = append(removed, key)
		}
	}
	slices.Sort(removed)
	for _, v := range removed {
		add(path, fmt.Sprintf("enum value %s was removed", v))
	}
}

func canonicalJSON(raw []byte) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(bytes.TrimSpace(raw))
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(bytes.TrimSpace(raw))
	}
	return string(b)
}

func diffBounds(path string, base, head *apiextensionsv1.JSONSchemaProps, add func(string, string)) {
	if head.Minimum != nil {
		switch {
		case base.Minimum == nil:
			add(path, fmt.Sprintf("minimum %g was added", *head.Minimum))
		case *head.Minimum > *base.Minimum:
			add(path, fmt.Sprintf("minimum increased from %g to %g", *base.Minimum, *head.Minimum))
		case *head.Minimum == *base.Minimum && !base.ExclusiveMinimum && head.ExclusiveMinimum:
			add(path, "exclusiveMinimum changed from false to true")
		}
	}
	if head.Maximum != nil {
		switch {
		case base.Maximum == nil:
			add(path, fmt.Sprintf("maximum %g was added", *head.Maximum))
		case *head.Maximum < *base.Maximum:
			add(path, fmt.Sprintf("maximum decreased from %g to %g", *base.Maximum, *head.Maximum))
		case *head.Maximum == *base.Maximum && !base.ExclusiveMaximum && head.ExclusiveMaximum:
			add(path, "exclusiveMaximum changed from false to true")
		}
	}

	checkMinBound(path, "minLength", base.MinLength, head.MinLength, add)
	checkMaxBound(path, "maxLength", base.MaxLength, head.MaxLength, add)
	checkMinBound(path, "minItems", base.MinItems, head.MinItems, add)
	checkMaxBound(path, "maxItems", base.MaxItems, head.MaxItems, add)
	checkMinBound(path, "minProperties", base.MinProperties, head.MinProperties, add)
	checkMaxBound(path, "maxProperties", base.MaxProperties, head.MaxProperties, add)

	if !base.UniqueItems && head.UniqueItems {
		add(path, "uniqueItems changed from false to true")
	}
}

func checkMinBound(path, field string, base, head *int64, add func(string, string)) {
	if head == nil {
		return
	}
	if base == nil {
		add(path, fmt.Sprintf("%s %d was added", field, *head))
	} else if *head > *base {
		add(path, fmt.Sprintf("%s increased from %d to %d", field, *base, *head))
	}
}

func checkMaxBound(path, field string, base, head *int64, add func(string, string)) {
	if head == nil {
		return
	}
	if base == nil {
		add(path, fmt.Sprintf("%s %d was added", field, *head))
	} else if *head < *base {
		add(path, fmt.Sprintf("%s decreased from %d to %d", field, *base, *head))
	}
}

func diffValidations(path string, baseRules, headRules apiextensionsv1.ValidationRules, add func(string, string)) {
	if len(headRules) == 0 {
		return
	}
	seen := make(map[string]bool, len(baseRules))
	for _, r := range baseRules {
		seen[r.Rule] = true
	}
	for _, r := range headRules {
		if !seen[r.Rule] {
			add(path, fmt.Sprintf("x-kubernetes-validations rule %q was added or changed", r.Rule))
		}
	}
}

func diffRequired(path string, baseReq, headReq []string, add func(string, string)) {
	if len(headReq) == 0 {
		return
	}
	baseSet := make(map[string]bool, len(baseReq))
	for _, r := range baseReq {
		baseSet[r] = true
	}
	sortedHead := slices.Clone(headReq)
	slices.Sort(sortedHead)
	for _, r := range sortedHead {
		if !baseSet[r] {
			add(childPath(path, r), "field became required")
		}
	}
}

func childPath(parent, prop string) string {
	if parent == "$" {
		return "." + prop
	}
	return parent + "." + prop
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// loadCRDsDir parses every .yaml/.yml CustomResourceDefinition in dir.
func loadCRDsDir(dir string) (map[string]*apiextensionsv1.CustomResourceDefinition, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", dir, err)
	}
	crds := map[string]*apiextensionsv1.CustomResourceDefinition{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		p := filepath.Join(dir, e.Name())
		//nolint:gosec // G304: dir and filenames come from the operator's local CRD directory.
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		if err := parseCRDStream(p, data, crds); err != nil {
			return nil, err
		}
	}
	if len(crds) == 0 {
		return nil, fmt.Errorf("no CustomResourceDefinition files found in %s", dir)
	}
	return crds, nil
}

// parseCRDStream decodes one or more YAML documents from data and records every
// CustomResourceDefinition into dst keyed by metadata.name.
func parseCRDStream(source string, data []byte, dst map[string]*apiextensionsv1.CustomResourceDefinition) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var node yaml.Node
		err := dec.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%s: decode yaml: %w", source, err)
		}
		if node.Kind == 0 || len(node.Content) == 0 {
			continue
		}
		raw, err := yaml.Marshal(&node)
		if err != nil {
			return fmt.Errorf("%s: re-encode yaml: %w", source, err)
		}
		var meta struct {
			Kind string `json:"kind"`
		}
		if err := sigsyaml.Unmarshal(raw, &meta); err != nil {
			return fmt.Errorf("%s: parse kind: %w", source, err)
		}
		if meta.Kind != "CustomResourceDefinition" {
			continue
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := sigsyaml.Unmarshal(raw, crd); err != nil {
			return fmt.Errorf("%s: parse CustomResourceDefinition: %w", source, err)
		}
		if crd.Name == "" {
			return fmt.Errorf("%s: CustomResourceDefinition has empty metadata.name", source)
		}
		if _, dup := dst[crd.Name]; dup {
			return fmt.Errorf("%s: duplicate CustomResourceDefinition %q", source, crd.Name)
		}
		dst[crd.Name] = crd
	}
	return nil
}

// selectLatestReleaseTag picks the highest valid semver v* tag from tags.
// Stable tags (no prerelease suffix) take precedence over prereleases so a
// later v0.1.0 is chosen over v0.1.0-rc.1, and v0.2.0-rc.1 does not displace
// v0.1.0 as the stable compatibility baseline. If only prerelease tags exist,
// the highest prerelease tag is returned.
func selectLatestReleaseTag(tags []string) (string, error) {
	var stable, pre []string
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if !strings.HasPrefix(t, "v") || !semver.IsValid(t) {
			continue
		}
		if semver.Prerelease(t) == "" {
			stable = append(stable, t)
		} else {
			pre = append(pre, t)
		}
	}
	if len(stable) > 0 {
		slices.SortFunc(stable, semver.Compare)
		return stable[len(stable)-1], nil
	}
	if len(pre) > 0 {
		slices.SortFunc(pre, semver.Compare)
		return pre[len(pre)-1], nil
	}
	return "", errors.New("no semver v* git tags found (fetch tags with `git fetch --tags` or pass -base-ref)")
}

// latestReleaseTag queries repo for v* git tags and returns the latest release tag.
func latestReleaseTag(ctx context.Context, repo string) (string, error) {
	out, err := runGit(ctx, repo, "tag", "-l", "v*")
	if err != nil {
		return "", fmt.Errorf("list git tags: %w", err)
	}
	return selectLatestReleaseTag(strings.Split(string(out), "\n"))
}

// loadCRDsGit loads every .yaml/.yml CustomResourceDefinition under crdPath at git ref.
func loadCRDsGit(ctx context.Context, repo, ref, crdPath string) (map[string]*apiextensionsv1.CustomResourceDefinition, error) {
	if strings.HasPrefix(ref, "-") || strings.TrimSpace(ref) == "" {
		return nil, fmt.Errorf("invalid git ref %q", ref)
	}
	cleanPath := filepath.ToSlash(filepath.Clean(crdPath))
	if strings.HasPrefix(cleanPath, "-") || cleanPath == "." || strings.HasPrefix(cleanPath, "..") {
		return nil, fmt.Errorf("invalid crd-path %q", crdPath)
	}
	out, err := runGit(ctx, repo, "ls-tree", "-r", "--name-only", ref, "--", cleanPath)
	if err != nil {
		return nil, fmt.Errorf("list %s at %s: %w", cleanPath, ref, err)
	}
	crds := map[string]*apiextensionsv1.CustomResourceDefinition{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		ext := strings.ToLower(filepath.Ext(line))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		blob, err := runGit(ctx, repo, "show", ref+":"+line)
		if err != nil {
			return nil, fmt.Errorf("read %s:%s: %w", ref, line, err)
		}
		if err := parseCRDStream(ref+":"+line, blob, crds); err != nil {
			return nil, err
		}
	}
	if len(crds) == 0 {
		return nil, fmt.Errorf("no CustomResourceDefinition files found under %s at %s", cleanPath, ref)
	}
	return crds, nil
}

func runGit(ctx context.Context, repo string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"-C", repo}, args...)
	//nolint:gosec // G204: invokes git with validated ref/path arguments after `--` or fixed subcommands.
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}
