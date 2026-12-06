// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
)

// No two of the credentials the run makes in its parent vault share an MCP
// server URL, as the API refuses a second credential in a vault for a URL one
// already holds; nor do two environment_variable ones name one variable. An adoption's second resource shares its first's object, so
// it is not a credential of its own.
func TestCredentialsHaveTheirOwnMCPURLs(t *testing.T) {
	_, values, err := newRun()
	if err != nil {
		t.Fatal(err)
	}
	l := &livecheck{prefix: "livecheck-00000000", ns: "livecheck-00000000", parentVaultMR: "parent", values: values}
	var creds []*v1alpha1.VaultCredential
	for _, kc := range kindCases {
		if kc.kind == kCredential {
			creds = append(creds, kc.newMR(l, "kind", "kind").(*v1alpha1.VaultCredential))
		}
	}
	for _, c := range authTypeCases() {
		creds = append(creds, l.newCredential(c.name, c.name, c.auth))
	}
	creds = append(creds, l.replacementCredential("replace"), l.noNetworkingCredential())

	urls, envNames := map[string]string{}, map[string]string{}
	for _, c := range creds {
		if ref := c.Spec.ForProvider.VaultIDRef; ref == nil || ref.Name != l.parentVaultMR {
			t.Errorf("%s is not in the parent vault", c.Name)
			continue
		}
		var key string
		switch a := c.Spec.ForProvider.Auth; {
		case a.StaticBearer != nil:
			key = a.StaticBearer.McpServerURLSecretRef.Key
		case a.McpOauth != nil:
			key = a.McpOauth.McpServerURLSecretRef.Key
		case a.EnvironmentVariable != nil:
			name := *a.EnvironmentVariable.SecretName
			if other, ok := envNames[name]; ok {
				t.Errorf("%s and %s name the same environment variable, %s, in the parent vault", other, c.Name, name)
			}
			envNames[name] = c.Name
			continue
		default:
			continue
		}
		url := values[key]
		if url == "" {
			t.Errorf("%s reads its MCP server URL from %q, which the run's values do not hold", c.Name, key)
			continue
		}
		if other, ok := urls[url]; ok {
			t.Errorf("%s and %s share an MCP server URL in the parent vault (key %q)", other, c.Name, key)
		}
		urls[url] = c.Name
	}
	if len(urls) != 4 {
		t.Errorf("%d credentials with an MCP server URL, want 4 (the kind's, static bearer, MCP OAuth, replacement)", len(urls))
	}
	if len(envNames) != 2 {
		t.Errorf("%d environment_variable credentials, want 2 (with and without networking)", len(envNames))
	}
}
