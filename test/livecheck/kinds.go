// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"

	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
)

// The keys of the values Secret. The values are made up per run, are not
// credentials for anything, and are never printed; the scan for secrets looks
// for each.
const (
	keyToken     = "token"
	keyAgentURL  = "agent-mcp-url"
	keySeededURL = "seeded-mcp-url"
	keyAccess    = "access-token"
	keyRefresh   = "refresh-token"
	keyEndpoint  = "token-endpoint"
	keyValue     = "secret-value"
	// Each credential the run makes in its parent vault has an MCP server URL
	// of its own: the API refuses a second credential in a vault for a URL
	// one already holds (409 Conflict).
	keyKindURL    = "vaultcredential-mcp-url"
	keyBearerURL  = "static-bearer-mcp-url"
	keyOAuthURL   = "mcp-oauth-mcp-url"
	keyReplaceURL = "replace-mcp-url"

	mcpServerName = "tools"
)

const (
	promptOne = "You are the provider livecheck's agent. Reply with one word."
	promptTwo = "You are the provider livecheck's agent, changed. Reply with one word."
)

func str(s string) *string { return &s }

// selector reads key from the run's values Secret.
func selector(key string) *xpv2.LocalSecretKeySelector {
	return &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: valuesSecret}, Key: key}
}

// orphanPolicies are the management policies without Delete: deleting the
// resource leaves its object.
var orphanPolicies = xpv2.ManagementPolicies{
	xpv2.ManagementActionObserve, xpv2.ManagementActionCreate, xpv2.ManagementActionUpdate,
	xpv2.ManagementActionLateInitialize,
}

// kindCase is what the per-kind checks need to know about one kind.
type kindCase struct {
	kind kind
	// archives is true for a kind that delete archives (agents) rather than
	// deletes.
	archives bool
	// adoptWrites is how many updates adopting an object makes. A
	// credential's is one: the API never returns its token, so the provider
	// sends the Secret's once.
	adoptWrites int
	// newMR returns a managed resource named mrName whose object is named
	// apiName.
	newMR func(l *livecheck, mrName, apiName string) xpresource.Managed
	// edit changes one field of the spec; edited reports whether the API's
	// object, read before and after, shows it.
	edit   func(mg xpresource.Managed)
	edited func(before, after map[string]any) bool
}

// meta is a resource's metadata in the run's namespace.
func (l *livecheck) meta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: l.ns}
}

// spec names the run's provider config: its ClusterProviderConfig when the
// run has a base URL, else the namespaced ProviderConfig.
func (l *livecheck) spec() xpv2.ManagedResourceSpec {
	ref := &xpv2.ProviderConfigReference{Kind: v1beta1.ProviderConfigKind, Name: providerConfig}
	if usesClusterProviderConfig(l.cfg) {
		ref = &xpv2.ProviderConfigReference{Kind: v1beta1.ClusterProviderConfigKind, Name: l.prefix}
	}
	return xpv2.ManagedResourceSpec{ProviderConfigReference: ref}
}

func fieldIs(name, want string) func(_, after map[string]any) bool {
	return func(_, after map[string]any) bool { return after[name] == want }
}

func hasSuffix(name, suffix string) func(_, after map[string]any) bool {
	return func(_, after map[string]any) bool {
		s, _ := after[name].(string)
		return strings.HasSuffix(s, suffix)
	}
}

// newAgent returns an agent with the run's model and promptOne.
func (l *livecheck) newAgent(mrName, apiName string) *v1alpha1.Agent {
	return &v1alpha1.Agent{ObjectMeta: l.meta(mrName), Spec: v1alpha1.AgentSpec{ManagedResourceSpec: l.spec(),
		ForProvider: v1alpha1.AgentParameters{
			Name: str(apiName), Model: &v1alpha1.ModelParameters{ID: str(l.cfg.model)}, System: str(promptOne),
		}}}
}

// newEnvironment returns an environment with promptOne as its description.
func (l *livecheck) newEnvironment(mrName, apiName string) *v1alpha1.Environment {
	return &v1alpha1.Environment{ObjectMeta: l.meta(mrName), Spec: v1alpha1.EnvironmentSpec{ManagedResourceSpec: l.spec(),
		ForProvider: v1alpha1.EnvironmentParameters{Name: str(apiName), Description: str(promptOne)}}}
}

// newVault returns a vault.
func (l *livecheck) newVault(mrName, apiName string) *v1alpha1.Vault {
	return &v1alpha1.Vault{ObjectMeta: l.meta(mrName), Spec: v1alpha1.VaultSpec{ManagedResourceSpec: l.spec(),
		ForProvider: v1alpha1.VaultParameters{DisplayName: str(apiName)}}}
}

// newCredential returns a credential in the run's parent vault with auth.
func (l *livecheck) newCredential(mrName, apiName string, auth *v1alpha1.AuthParameters) *v1alpha1.VaultCredential {
	return &v1alpha1.VaultCredential{ObjectMeta: l.meta(mrName), Spec: v1alpha1.VaultCredentialSpec{ManagedResourceSpec: l.spec(),
		ForProvider: v1alpha1.VaultCredentialParameters{
			VaultIDRef: &xpv2.NamespacedReference{Name: l.parentVaultMR}, DisplayName: str(apiName), Auth: auth,
		}}}
}

// staticBearer is a static bearer credential's auth, with its token and its
// MCP server URL (under urlKey) from the values Secret.
func staticBearer(urlKey string) *v1alpha1.AuthParameters {
	return &v1alpha1.AuthParameters{StaticBearer: &v1alpha1.StaticBearerParameters{
		TokenWoSecretRef: selector(keyToken), TokenWoVersion: new(1.0), McpServerURLSecretRef: selector(urlKey),
	}}
}

// skillFiles is a skill's files: SKILL.md, named after its directory, and
// notes.md with notes.
func skillFiles(dir, notes string) []v1alpha1.SkillFileParameters {
	return []v1alpha1.SkillFileParameters{
		{Path: str(dir + "/SKILL.md"), Content: str("---\nname: " + dir + "\ndescription: The provider livecheck's skill.\n---\n\nFollow the notes.\n")},
		{Path: str(dir + "/notes.md"), Content: str(notes)},
	}
}

var kindCases = []kindCase{
	{
		kind: kAgent, archives: true,
		newMR:  func(l *livecheck, mrName, apiName string) xpresource.Managed { return l.newAgent(mrName, apiName) },
		edit:   func(mg xpresource.Managed) { mg.(*v1alpha1.Agent).Spec.ForProvider.System = str(promptTwo) },
		edited: fieldIs("system", promptTwo),
	},
	{
		kind: kDeployment, archives: true,
		newMR: func(l *livecheck, mrName, apiName string) xpresource.Managed {
			return &v1alpha1.Deployment{ObjectMeta: l.meta(mrName), Spec: v1alpha1.DeploymentSpec{ManagedResourceSpec: l.spec(),
				ForProvider: v1alpha1.DeploymentParameters{
					Name:             str(apiName),
					Description:      str(promptOne),
					EnvironmentIDRef: &xpv2.NamespacedReference{Name: l.parentEnvMR},
					Agent: &v1alpha1.DeploymentAgentParameters{
						Agent: &v1alpha1.AgentAgentParameters{
							IDRef: &xpv2.NamespacedReference{Name: l.parentAgentMR},
						},
					},
					InitialEvents: []v1alpha1.InitialEventsParameters{{
						UserMessage: &v1alpha1.UserMessageParameters{
							Content: []v1alpha1.UserMessageContentParameters{{
								Text: &v1alpha1.ContentTextParameters{Text: str("Reply with one word.")},
							}},
						},
					}},
				}}}
		},
		edit:   func(mg xpresource.Managed) { mg.(*v1alpha1.Deployment).Spec.ForProvider.Description = str(promptTwo) },
		edited: fieldIs("description", promptTwo),
	},
	{
		kind: kEnvironment,
		newMR: func(l *livecheck, mrName, apiName string) xpresource.Managed {
			return l.newEnvironment(mrName, apiName)
		},
		edit:   func(mg xpresource.Managed) { mg.(*v1alpha1.Environment).Spec.ForProvider.Description = str(promptTwo) },
		edited: fieldIs("description", promptTwo),
	},
	{
		kind:  kVault,
		newMR: func(l *livecheck, mrName, apiName string) xpresource.Managed { return l.newVault(mrName, apiName) },
		edit: func(mg xpresource.Managed) {
			v := mg.(*v1alpha1.Vault)
			v.Spec.ForProvider.DisplayName = str(*v.Spec.ForProvider.DisplayName + "-edited")
		},
		edited: hasSuffix("display_name", "-edited"),
	},
	{
		kind: kCredential, adoptWrites: 1,
		newMR: func(l *livecheck, mrName, apiName string) xpresource.Managed {
			return l.newCredential(mrName, apiName, staticBearer(keyKindURL))
		},
		edit: func(mg xpresource.Managed) {
			c := mg.(*v1alpha1.VaultCredential)
			c.Spec.ForProvider.DisplayName = str(*c.Spec.ForProvider.DisplayName + "-edited")
		},
		edited: hasSuffix("display_name", "-edited"),
	},
	{
		kind: kSkill,
		newMR: func(l *livecheck, mrName, apiName string) xpresource.Managed {
			return &v1alpha1.Skill{ObjectMeta: l.meta(mrName), Spec: v1alpha1.SkillSpec{ManagedResourceSpec: l.spec(),
				ForProvider: v1alpha1.SkillParameters{DisplayName: str(apiName), File: skillFiles(apiName, promptOne)}}}
		},
		edit: func(mg xpresource.Managed) {
			s := mg.(*v1alpha1.Skill)
			for i, f := range s.Spec.ForProvider.File {
				if strings.HasSuffix(*f.Path, "/notes.md") {
					s.Spec.ForProvider.File[i].Content = str(promptTwo)
				}
			}
		},
		// The API does not return a skill's files: a new latest version is
		// the edit.
		edited: func(before, after map[string]any) bool {
			return after["latest_version_id"] != nil && after["latest_version_id"] != before["latest_version_id"]
		},
	},
	{
		kind: kMemoryStore,
		newMR: func(l *livecheck, mrName, apiName string) xpresource.Managed {
			return &v1alpha1.MemoryStore{ObjectMeta: l.meta(mrName), Spec: v1alpha1.MemoryStoreSpec{ManagedResourceSpec: l.spec(),
				ForProvider: v1alpha1.MemoryStoreParameters_2{Name: str(apiName), Description: str(promptOne)}}}
		},
		edit:   func(mg xpresource.Managed) { mg.(*v1alpha1.MemoryStore).Spec.ForProvider.Description = str(promptTwo) },
		edited: fieldIs("description", promptTwo),
	},
}
