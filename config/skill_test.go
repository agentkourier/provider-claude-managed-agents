// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"errors"
	"slices"
	"strings"
	"testing"

	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
)

func TestRefuseSkillFileSource(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []any
		// refused is the path the error must name; empty wants no error.
		refused string
	}{
		{name: "no files"},
		{name: "content only", files: []any{
			map[string]any{"path": "s/SKILL.md", "content": "---\nname: s\n---\n"},
			map[string]any{"path": "s/notes.md", "content": ""},
		}},
		{name: "source null", files: []any{map[string]any{"path": "s/SKILL.md", "content": "x", "source": nil}}},
		{name: "source set", refused: "s/token", files: []any{
			map[string]any{"path": "s/SKILL.md", "content": "x"},
			map[string]any{"path": "s/token", "source": "/var/run/secrets/kubernetes.io/serviceaccount/token"},
		}},
		{name: "source empty", refused: "s/empty", files: []any{map[string]any{"path": "s/empty", "source": ""}}},
		{name: "source and content", refused: "s/both", files: []any{map[string]any{"path": "s/both", "content": "x", "source": "/etc/hostname"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{"display_name": "s"}
			if tc.files != nil {
				params[skillFile] = tc.files
			}
			err := refuseSkillFileSource(map[string]any{}, params)
			if tc.refused == "" {
				if err != nil {
					t.Fatalf("refuseSkillFileSource() error = %v, want none", err)
				}
				return
			}
			if err == nil {
				t.Fatal("refuseSkillFileSource() = nil, want a refusal")
			}
			for _, want := range []string{`"` + tc.refused + `"`, "sets source"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to contain %s", err, want)
				}
			}
		})
	}
}

func TestChainInjectors(t *testing.T) {
	var ran []string
	step := func(name string, err error) ujconfig.ConfigurationInjector {
		return func(_ map[string]any, tfMap map[string]any) error {
			ran = append(ran, name)
			tfMap[name] = true
			return err
		}
	}
	stop := errors.New("stop")

	params := map[string]any{}
	if err := chainInjectors(nil, step("a", nil), nil, step("b", nil))(nil, params); err != nil {
		t.Fatalf("chain error = %v", err)
	}
	if !slices.Equal(ran, []string{"a", "b"}) || params["a"] != true || params["b"] != true {
		t.Errorf("ran %v with params %v, want a then b, both applied", ran, params)
	}

	ran = nil
	if err := chainInjectors(step("a", stop), step("b", nil))(nil, map[string]any{}); !errors.Is(err, stop) {
		t.Errorf("chain error = %v, want %v", err, stop)
	}
	if !slices.Equal(ran, []string{"a"}) {
		t.Errorf("ran %v after an error, want only a", ran)
	}
}

// TestSkillInjectorChain: the Skill's injector both refuses a file's source
// and applies the deletion_protection default, so neither concern replaced
// the other's injector.
func TestSkillInjectorChain(t *testing.T) {
	r := GetProviderNamespaced().Resources["anthropic_beta_skill"]
	inject := r.TerraformConfigurationInjector
	if inject == nil {
		t.Fatal("the Skill has no TerraformConfigurationInjector")
	}

	params := map[string]any{skillFile: []any{map[string]any{"path": "s/SKILL.md", "content": "x"}}}
	if err := inject(map[string]any{}, params); err != nil {
		t.Fatalf("injector error = %v", err)
	}
	if params[deletionProtection] != false {
		t.Errorf("deletion_protection = %v, want the default false", params[deletionProtection])
	}

	params = map[string]any{skillFile: []any{map[string]any{"path": "s/token", "source": "/etc/hostname"}}}
	if err := inject(map[string]any{}, params); err == nil || !strings.Contains(err.Error(), "sets source") {
		t.Errorf("injector error = %v, want the source refusal", err)
	}

	if _, ok := r.TerraformResource.Schema[skillSourceSHA256]; ok {
		t.Errorf("the Skill's schema still has %s", skillSourceSHA256)
	}
}
