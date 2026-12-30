// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"strings"
	"testing"

	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

// kindCase is what the scenarios need to know about one kind.
type kindCase struct {
	name string
	kind fakeapi.Kind
	// newMR returns a managed resource named name whose object the provider
	// creates.
	newMR func(name string) xpresource.Managed
	// secrets makes the Secrets newMR(name) reads; nil for a kind that reads
	// none. Use mr, which calls it.
	secrets func(t *testing.T, name string)
	// seed makes, outside the provider, an object that matches newMR(name)'s
	// spec, and returns its ID.
	seed func(name string) (string, error)
	// edit changes the spec; edited reports whether the object shows it.
	edit   func(mg xpresource.Managed)
	edited func(id string) bool
	// drift changes the object outside the provider; driftUndone reports
	// whether the spec of the resource named name has been put back.
	drift       func(id string) error
	driftUndone func(id, name string) bool
	// protect sets spec.forProvider.deletionProtection; nil for a kind
	// without it.
	protect func(mg xpresource.Managed, v *bool)
	// archives is true for a kind that delete archives (agents) rather than
	// deletes.
	archives bool
	// adoptWrites is the number of updates an adoption makes. A credential's
	// is one: the provider cannot know the adopted credential's write-only
	// token, so it sends the Secret's once.
	adoptWrites int
}

// mr makes the Secrets newMR(name) reads and returns newMR(name).
func (kc kindCase) mr(t *testing.T, name string) xpresource.Managed {
	t.Helper()
	if kc.secrets != nil {
		kc.secrets(t, name)
	}
	return kc.newMR(name)
}

func meta(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: e2e.ns} }

// spec names the run's ClusterProviderConfig, which setupNamespace makes.
func spec() xpv2.ManagedResourceSpec {
	return xpv2.ManagedResourceSpec{ProviderConfigReference: &xpv2.ProviderConfigReference{
		Kind: v1beta1.ClusterProviderConfigKind, Name: e2e.ns,
	}}
}

// field returns a top-level field of an object in the fake.
func field(id, name string) any {
	obj, _ := e2e.api.Get(id)
	return obj[name]
}

func str(s string) *string { return &s }

const (
	promptOne = "You are prompt one."
	promptTwo = "You are prompt two."
	console   = "edited in the console"
)

var agentCase = kindCase{
	name: "agent", kind: fakeapi.Agents, archives: true,
	newMR: func(name string) xpresource.Managed {
		return &v1alpha1.Agent{ObjectMeta: meta(name), Spec: v1alpha1.AgentSpec{ManagedResourceSpec: spec(),
			ForProvider: v1alpha1.AgentParameters{
				Name: str(name), Model: &v1alpha1.ModelParameters{ID: str("claude-fake-model")}, System: str(promptOne),
			}}}
	},
	seed: func(name string) (string, error) {
		return e2e.api.Seed(fakeapi.Agents, "", map[string]any{"name": name, "model": "claude-fake-model", "system": promptOne})
	},
	edit:        func(mg xpresource.Managed) { mg.(*v1alpha1.Agent).Spec.ForProvider.System = str(promptTwo) },
	edited:      func(id string) bool { return field(id, "system") == promptTwo },
	drift:       func(id string) error { return e2e.api.Edit(id, map[string]any{"system": console}) },
	driftUndone: func(id, _ string) bool { return field(id, "system") == promptOne },
	protect:     func(mg xpresource.Managed, v *bool) { mg.(*v1alpha1.Agent).Spec.ForProvider.DeletionProtection = v },
}

var vaultCase = kindCase{
	name: "vault", kind: fakeapi.Vaults,
	newMR: func(name string) xpresource.Managed {
		return &v1alpha1.Vault{ObjectMeta: meta(name), Spec: v1alpha1.VaultSpec{ManagedResourceSpec: spec(),
			ForProvider: v1alpha1.VaultParameters{DisplayName: str(name)}}}
	},
	seed: func(name string) (string, error) {
		return e2e.api.Seed(fakeapi.Vaults, "", map[string]any{"display_name": name})
	},
	edit: func(mg xpresource.Managed) {
		v := mg.(*v1alpha1.Vault)
		v.Spec.ForProvider.DisplayName = str(v.Name + " edited")
	},
	edited: func(id string) bool {
		s, _ := field(id, "display_name").(string)
		return strings.HasSuffix(s, " edited")
	},
	drift:       func(id string) error { return e2e.api.Edit(id, map[string]any{"display_name": console}) },
	driftUndone: func(id, name string) bool { return field(id, "display_name") == name },
	protect:     func(mg xpresource.Managed, v *bool) { mg.(*v1alpha1.Vault).Spec.ForProvider.DeletionProtection = v },
}

// credentialParent is the Vault every credential case's credential is in.
const credentialParent = "credential-parent"

// parentVaultID is credentialParent's ID, set before the scenarios run.
var parentVaultID string

// newCredential returns a static bearer credential in credentialParent that
// reads its token and MCP URL from secret. The API holds one credential per
// MCP server URL in a vault, so each credential's Secret holds a URL of its
// own (tokenSecretObject).
func newCredential(name, secret string) *v1alpha1.VaultCredential {
	return &v1alpha1.VaultCredential{ObjectMeta: meta(name), Spec: v1alpha1.VaultCredentialSpec{ManagedResourceSpec: spec(),
		ForProvider: v1alpha1.VaultCredentialParameters{
			VaultIDRef:  &xpv2.NamespacedReference{Name: credentialParent},
			DisplayName: str(name),
			Auth: &v1alpha1.AuthParameters{StaticBearer: &v1alpha1.StaticBearerParameters{
				TokenWoSecretRef:      &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: secret}, Key: "token"},
				TokenWoVersion:        new(1.0),
				McpServerURLSecretRef: &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: secret}, Key: "url"},
			}},
		}}}
}

var credentialCase = kindCase{
	name: "vaultcredential", kind: fakeapi.Credentials, adoptWrites: 1,
	newMR: func(name string) xpresource.Managed { return newCredential(name, name) },
	secrets: func(t *testing.T, name string) {
		t.Helper()
		create(t, tokenSecretObject(e2e.ns, name, fakeTokenV1))
	},
	seed: func(name string) (string, error) {
		return e2e.api.Seed(fakeapi.Credentials, parentVaultID, map[string]any{"display_name": name, "auth": map[string]any{
			"type": "static_bearer", "token": fakeTokenV1, "mcp_server_url": credentialMCPURL(name),
		}})
	},
	edit: func(mg xpresource.Managed) {
		c := mg.(*v1alpha1.VaultCredential)
		c.Spec.ForProvider.DisplayName = str(c.Name + " edited")
	},
	edited: func(id string) bool {
		s, _ := field(id, "display_name").(string)
		return strings.HasSuffix(s, " edited")
	},
	drift:       func(id string) error { return e2e.api.Edit(id, map[string]any{"display_name": console}) },
	driftUndone: func(id, name string) bool { return field(id, "display_name") == name },
}

var environmentCase = kindCase{
	name: "environment", kind: fakeapi.Environments,
	newMR: func(name string) xpresource.Managed {
		return &v1alpha1.Environment{ObjectMeta: meta(name), Spec: v1alpha1.EnvironmentSpec{ManagedResourceSpec: spec(),
			ForProvider: v1alpha1.EnvironmentParameters{Name: str(name), Description: str(promptOne)}}}
	},
	seed: func(name string) (string, error) {
		return e2e.api.Seed(fakeapi.Environments, "", map[string]any{"name": name, "description": promptOne})
	},
	edit:        func(mg xpresource.Managed) { mg.(*v1alpha1.Environment).Spec.ForProvider.Description = str(promptTwo) },
	edited:      func(id string) bool { return field(id, "description") == promptTwo },
	drift:       func(id string) error { return e2e.api.Edit(id, map[string]any{"description": console}) },
	driftUndone: func(id, _ string) bool { return field(id, "description") == promptOne },
	protect: func(mg xpresource.Managed, v *bool) {
		mg.(*v1alpha1.Environment).Spec.ForProvider.DeletionProtection = v
	},
}

var memoryStoreCase = kindCase{
	name: "memorystore", kind: fakeapi.MemoryStores,
	newMR: func(name string) xpresource.Managed {
		return &v1alpha1.MemoryStore{ObjectMeta: meta(name), Spec: v1alpha1.MemoryStoreSpec{ManagedResourceSpec: spec(),
			ForProvider: v1alpha1.MemoryStoreParameters_2{Name: str(name), Description: str(promptOne)}}}
	},
	seed: func(name string) (string, error) {
		return e2e.api.Seed(fakeapi.MemoryStores, "", map[string]any{"name": name, "description": promptOne})
	},
	edit:        func(mg xpresource.Managed) { mg.(*v1alpha1.MemoryStore).Spec.ForProvider.Description = str(promptTwo) },
	edited:      func(id string) bool { return field(id, "description") == promptTwo },
	drift:       func(id string) error { return e2e.api.Edit(id, map[string]any{"description": console}) },
	driftUndone: func(id, _ string) bool { return field(id, "description") == promptOne },
	protect: func(mg xpresource.Managed, v *bool) {
		mg.(*v1alpha1.MemoryStore).Spec.ForProvider.DeletionProtection = v
	},
}

// skillFiles is a skill's files: SKILL.md, named after its directory, and
// notes.md.
func skillFiles(dir, notes string) map[string]string {
	return map[string]string{
		dir + "/SKILL.md": "---\nname: " + dir + "\ndescription: An e2e skill.\n---\n\nFollow the notes.\n",
		dir + "/notes.md": notes,
	}
}

var skillCase = kindCase{
	name: "skill", kind: fakeapi.Skills,
	newMR: func(name string) xpresource.Managed {
		var files []v1alpha1.SkillFileParameters
		for p, c := range skillFiles(name, promptOne) {
			files = append(files, v1alpha1.SkillFileParameters{Path: str(p), Content: str(c)})
		}
		return &v1alpha1.Skill{ObjectMeta: meta(name), Spec: v1alpha1.SkillSpec{ManagedResourceSpec: spec(),
			ForProvider: v1alpha1.SkillParameters{DisplayName: str(name), File: files}}}
	},
	seed: func(name string) (string, error) { return e2e.api.SeedSkill(skillFiles(name, promptOne)) },
	edit: func(mg xpresource.Managed) {
		s := mg.(*v1alpha1.Skill)
		for i, f := range s.Spec.ForProvider.File {
			if *f.Path == s.Name+"/notes.md" {
				s.Spec.ForProvider.File[i].Content = str(promptTwo)
			}
		}
	},
	edited: func(id string) bool {
		for p, c := range e2e.api.SkillFiles(id) {
			if strings.HasSuffix(p, "/notes.md") {
				return c == promptTwo
			}
		}
		return false
	},
	drift: func(id string) error {
		name, _ := field(id, "display_name").(string)
		return e2e.api.PublishSkillVersion(id, skillFiles(name, console))
	},
	driftUndone: func(id, _ string) bool {
		for p, c := range e2e.api.SkillFiles(id) {
			if strings.HasSuffix(p, "/notes.md") {
				return c == promptOne
			}
		}
		return false
	},
	protect: func(mg xpresource.Managed, v *bool) { mg.(*v1alpha1.Skill).Spec.ForProvider.DeletionProtection = v },
}

const (
	deploymentParentAgent = "deployment-parent-agent"
	deploymentParentEnv   = "deployment-parent-env"
)

var (
	parentAgentID string
	parentEnvID   string
)

var deploymentCase = kindCase{
	name: "deployment", kind: fakeapi.Deployments, archives: true,
	newMR: func(name string) xpresource.Managed {
		return &v1alpha1.Deployment{ObjectMeta: meta(name), Spec: v1alpha1.DeploymentSpec{ManagedResourceSpec: spec(),
			ForProvider: v1alpha1.DeploymentParameters{
				Name:             str(name),
				Description:      str(promptOne),
				EnvironmentIDRef: &xpv2.NamespacedReference{Name: deploymentParentEnv},
				Agent: &v1alpha1.DeploymentAgentParameters{
					Agent: &v1alpha1.AgentAgentParameters{
						IDRef: &xpv2.NamespacedReference{Name: deploymentParentAgent},
					},
				},
				InitialEvents: []v1alpha1.InitialEventsParameters{{
					UserMessage: &v1alpha1.UserMessageParameters{
						Content: []v1alpha1.UserMessageContentParameters{{
							Text: &v1alpha1.ContentTextParameters{Text: str("Run e2e check.")},
						}},
					},
				}},
			}}}
	},
	seed: func(name string) (string, error) {
		return e2e.api.Seed(fakeapi.Deployments, "", map[string]any{
			"name":           name,
			"description":    promptOne,
			"environment_id": parentEnvID,
			"agent":          map[string]any{"type": "agent", "id": parentAgentID},
			"initial_events": []any{
				map[string]any{
					"type":    "user.message",
					"content": []any{map[string]any{"type": "text", "text": "Run e2e check."}},
				},
			},
		})
	},
	edit:        func(mg xpresource.Managed) { mg.(*v1alpha1.Deployment).Spec.ForProvider.Description = str(promptTwo) },
	edited:      func(id string) bool { return field(id, "description") == promptTwo },
	drift:       func(id string) error { return e2e.api.Edit(id, map[string]any{"description": console}) },
	driftUndone: func(id, _ string) bool { return field(id, "description") == promptOne },
}

// kindCases lists every kind the provider serves.
var kindCases = []kindCase{agentCase, deploymentCase, vaultCase, credentialCase, environmentCase, skillCase, memoryStoreCase}
