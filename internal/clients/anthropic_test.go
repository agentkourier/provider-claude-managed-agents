// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"maps"
	"strings"
	"testing"

	"github.com/crossplane/upjet/v2/pkg/terraform"
)

// fakeKey is not a key; it only has a key's shape.
const fakeKey = "sk-ant-api03-fake-test-key-0000"

func TestTerraformConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want terraform.ProviderConfiguration
	}{
		{
			name: "no organization_id sends unchecked",
			data: `{"api_key": "` + fakeKey + `"}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked"},
		},
		{
			name: "an empty organization_id sends unchecked",
			data: `{"api_key": "` + fakeKey + `", "organization_id": ""}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked"},
		},
		{
			name: "a given organization_id passes through",
			data: `{"api_key": "` + fakeKey + `", "organization_id": "00000000-0000-4000-8000-000000000000"}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "00000000-0000-4000-8000-000000000000"},
		},
		{
			name: "base_url passes through",
			data: `{"api_key": "` + fakeKey + `", "base_url": "http://fakeapi.test:8080"}`,
			want: terraform.ProviderConfiguration{"api_key": fakeKey, "organization_id": "unchecked", "base_url": "http://fakeapi.test:8080"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := terraformConfiguration([]byte(tc.data))
			if err != nil {
				t.Fatalf("terraformConfiguration() error = %v", err)
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("terraformConfiguration() = %v, want %v", redacted(got), redacted(tc.want))
			}
		})
	}
}

func TestTerraformConfigurationRefuses(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want string
	}{
		{name: "no api_key", data: `{"organization_id": "unchecked"}`, want: "no api_key"},
		{name: "empty api_key", data: `{"api_key": ""}`, want: "no api_key"},
		{name: "empty input", data: ``, want: "empty"},
		{name: "unknown key", data: `{"api_key": "` + fakeKey + `", "workspace_id": "wrkspc_1"}`, want: `unknown field "workspace_id"`},
		{name: "not JSON", data: fakeKey, want: "not valid JSON"},
		{name: "broken after the key", data: `{"api_key": "` + fakeKey + `" x}`, want: "not valid JSON"},
		{name: "truncated", data: `{"api_key": "` + fakeKey, want: "cannot parse credentials"},
		{name: "not an object", data: `"` + fakeKey + `"`, want: "not a JSON object"},
		{name: "api_key not a string", data: `{"api_key": 12345}`, want: "api_key must be a string"},
		{name: "two values", data: `{"api_key": "` + fakeKey + `"} {}`, want: "more than one JSON value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := terraformConfiguration([]byte(tc.data))
			if err == nil {
				t.Fatal("terraformConfiguration() error = nil, want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
			// No part of the key, not even the character a syntax error
			// stops at, may reach the error.
			for _, part := range []string{fakeKey, "sk-ant", "'s'", "'x'", "12345"} {
				if strings.Contains(err.Error(), part) {
					t.Errorf("error %q quotes the input (%q)", err, part)
				}
			}
		})
	}
}

func redacted(c terraform.ProviderConfiguration) terraform.ProviderConfiguration {
	out := maps.Clone(c)
	if _, ok := out["api_key"]; ok {
		out["api_key"] = "<redacted>"
	}
	return out
}
