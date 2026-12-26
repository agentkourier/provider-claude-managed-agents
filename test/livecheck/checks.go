// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	xpmeta "github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
)

// onceChecks are the checks of what the fake API only guessed, each on
// resources of its own; group is the kind LIVECHECK_ONLY may name to run it.
var onceChecks = []check{
	{name: "agent-mcp-url", group: string(kAgent), run: func(ctx context.Context, l *livecheck) { l.agentMCPURL(ctx) }},
	{name: "agent-mcp-undeclared", group: string(kAgent), run: func(ctx context.Context, l *livecheck) { l.agentMCPUndeclared(ctx) }},
	{name: "agent-multiagent", group: string(kAgent), run: func(ctx context.Context, l *livecheck) { l.agentMultiagent(ctx) }},
	{name: "credential-auth-types", group: string(kCredential), run: func(ctx context.Context, l *livecheck) { l.credentialAuthTypes(ctx) }},
	{name: "deletion-protection", group: string(kVault), run: func(ctx context.Context, l *livecheck) { l.deletionProtection(ctx) }},
	{name: "forced-replacement", group: string(kCredential), run: func(ctx context.Context, l *livecheck) { l.forcedReplacement(ctx) }},
}

// sensitiveKeys are the API fields whose values a fact never shows.
var sensitiveKeys = map[string]bool{
	"url": true, "mcp_server_url": true, "token_endpoint": true, "token": true, "access_token": true,
	"refresh_token": true, "secret_value": true, "client_secret": true,
}

// shape returns v as JSON with the value of every sensitive field, and every
// string that is one of the run's values, shown as <set>.
func (l *livecheck) shape(v any) string {
	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, e := range t {
				if s, ok := e.(string); ok && sensitiveKeys[k] && s != "" {
					out[k] = "<set>"
					continue
				}
				out[k] = walk(e)
			}
			return out
		case []any:
			out := make([]any, len(t))
			for i, e := range t {
				out[i] = walk(e)
			}
			return out
		case string:
			for _, s := range l.values {
				if t == s {
					return "<set>"
				}
			}
		}
		return v
	}
	b, err := json.Marshal(walk(v))
	if err != nil {
		return fmt.Sprintf("(cannot encode: %v)", err)
	}
	return string(b)
}

// newMCPAgent returns an agent with one URL MCP server, its URL from the
// values Secret's key, and the MCP toolset that uses it (upstream warns when a
// server has no toolset).
func (l *livecheck) newMCPAgent(name, key string) *v1alpha1.Agent {
	a := l.newAgent(name, name)
	a.Spec.ForProvider.McpServers = []v1alpha1.McpServersParameters{{URL: &v1alpha1.URLParameters{
		Name: str(mcpServerName), URLSecretRef: selector(key),
	}}}
	a.Spec.ForProvider.Tools = []v1alpha1.ToolsParameters{{McpToolset: &v1alpha1.McpToolsetParameters{
		McpServerName: str(mcpServerName),
	}}}
	return a
}

// mcpServer returns the agent's MCP server named mcpServerName as the API
// returns it.
func mcpServer(obj map[string]any) map[string]any {
	servers, _ := obj["mcp_servers"].([]any)
	for _, s := range servers {
		if m, _ := s.(map[string]any); m != nil && m["name"] == mcpServerName {
			return m
		}
	}
	return nil
}

// agentMCPURL: an agent whose MCP server URL comes from a Secret is created,
// settles, and keeps its server. Records whether a GET returns the URL.
func (l *livecheck) agentMCPURL(ctx context.Context) {
	name := l.prefix + "-mcp-agent"
	mg := l.newMCPAgent(name, keyAgentURL)
	var id string
	l.steps(ctx, "agent-mcp-url", []step{
		{"create-settle", func(ctx context.Context) error {
			if err := l.kube.Create(ctx, mg); err != nil {
				return fmt.Errorf("create %s: %w", name, err)
			}
			var err error
			if id, _, err = l.ready(ctx, mg, kAgent, ""); err != nil {
				return err
			}
			if err := settled(ctx, l.t, l.observer(mg, kAgent, "")); err != nil {
				return err
			}
			obj, err := l.ws.get(ctx, kAgent, "", id)
			if err != nil {
				return err
			}
			server := mcpServer(obj)
			if server == nil {
				return fmt.Errorf("the agent has no MCP server named %s: %s", mcpServerName, l.shape(obj["mcp_servers"]))
			}
			url, returned := server["url"].(string)
			switch {
			case !returned || url == "":
				l.rep.note("agent mcp_servers[].url in a GET", "not returned")
			case url == l.values[keyAgentURL]:
				l.rep.note("agent mcp_servers[].url in a GET", "returned, the Secret's")
			default:
				l.rep.note("agent mcp_servers[].url in a GET", "returned, not the Secret's")
				return errors.New("the API holds another MCP server URL than the Secret's")
			}
			l.rep.note("agent tools with an mcp_toolset, as returned", "%s", l.shape(obj["tools"]))
			return nil
		}},
		{"delete", func(ctx context.Context) error {
			if err := l.deleteAndWait(ctx, mg); err != nil {
				return err
			}
			return l.removed(ctx, kAgent, true, "", id)
		}},
	})
}

// agentMCPUndeclared: an agent made outside the provider with an MCP server,
// adopted by a resource that declares no MCP servers, is refused with
// Synced=False and left unwritten across a poll. Deleting the refused resource
// removes only the resource.
func (l *livecheck) agentMCPUndeclared(ctx context.Context) {
	name := l.prefix + "-mcp-seeded"
	var id string
	var before string
	mg := l.newAgent(name, name)
	l.steps(ctx, "agent-mcp-undeclared", []step{
		{"refused", func(ctx context.Context) error {
			var err error
			id, err = l.ws.newMCPAgent(ctx, mcpAgent{name: name, model: l.cfg.model, system: promptOne,
				server: mcpServerName, url: l.values[keySeededURL]})
			if err != nil {
				return err
			}
			if before, err = l.ws.fingerprint(ctx, kAgent, "", id); err != nil {
				return err
			}
			mg.SetAnnotations(map[string]string{xpmeta.AnnotationKeyExternalName: id})
			if err := l.kube.Create(ctx, mg); err != nil {
				return fmt.Errorf("create %s: %w", name, err)
			}
			msg, err := l.syncedFalse(ctx, mg, "mcpServers")
			l.rep.note("adoption refused for undeclared MCP servers", "%s", msg)
			if err != nil {
				return err
			}
			obs := l.observer(mg, kAgent, "")
			if err := onePoll(ctx, l.t, obs); err != nil {
				return err
			}
			o, err := obs(ctx)
			if err != nil {
				return err
			}
			if o.updates != 0 || o.api != before {
				return fmt.Errorf("%d updates; the agent went from %q to %q; want no write", o.updates, before, o.api)
			}
			if o.synced != "False" {
				return fmt.Errorf("the resource is Synced=%q after a poll, want False", o.synced)
			}
			return nil
		}},
		{"deleted", func(ctx context.Context) error {
			if err := l.deleteAndWait(ctx, mg); err != nil {
				return err
			}
			return l.kept(ctx, kAgent, "", id)
		}},
	})
}

// newMultiagentAgent returns an agent with multiagent20261001 enabled for
// subagents and workflows with inline agents disabled.
func (l *livecheck) newMultiagentAgent(name string) *v1alpha1.Agent {
	a := l.newAgent(name, name)
	a.Spec.ForProvider.Multiagent = &v1alpha1.MultiagentParameters{
		Multiagent20261001: &v1alpha1.Multiagent20261001Parameters{
			Subagents: &v1alpha1.SubagentsParameters{
				Enabled: &v1alpha1.SubagentsEnabledParameters{
					InlineAgents: str("disabled"),
				},
			},
			Workflows: &v1alpha1.WorkflowsParameters{
				Enabled: &v1alpha1.WorkflowsEnabledParameters{
					InlineAgents: str("disabled"),
				},
			},
		},
	}
	return a
}

// agentMultiagent: an agent with multiagent_20261001 (subagents and workflows
// enabled with inline agents disabled) is created, settles across three polls
// with zero updates, and is archived on delete. Records the returned
// multiagent shape.
func (l *livecheck) agentMultiagent(ctx context.Context) {
	name := l.prefix + "-multiagent"
	mg := l.newMultiagentAgent(name)
	var id string
	l.steps(ctx, "agent-multiagent", []step{
		{"create-settle", func(ctx context.Context) error {
			if err := l.kube.Create(ctx, mg); err != nil {
				return fmt.Errorf("create %s: %w", name, err)
			}
			var err error
			if id, _, err = l.ready(ctx, mg, kAgent, ""); err != nil {
				return err
			}
			obs := l.observer(mg, kAgent, "")
			if err := settled(ctx, l.t, obs); err != nil {
				return err
			}
			o, err := obs(ctx)
			if err != nil {
				return err
			}
			if o.updates != 0 {
				return fmt.Errorf("%d updates after create, want 0", o.updates)
			}
			obj, err := l.ws.get(ctx, kAgent, "", id)
			if err != nil {
				return err
			}
			ma, ok := obj["multiagent"].(map[string]any)
			if !ok || ma == nil {
				return errors.New("the API returned no multiagent block")
			}
			for _, sw := range []string{"subagents", "workflows"} {
				m, _ := ma[sw].(map[string]any)
				if m == nil || m["inline_agents"] != "disabled" {
					return fmt.Errorf("multiagent.%s = %s, want inline_agents=disabled", sw, l.shape(ma[sw]))
				}
			}
			l.rep.note("agent multiagent_20261001, as returned", "%s", l.shape(ma))
			return nil
		}},
		{"delete", func(ctx context.Context) error {
			if err := l.deleteAndWait(ctx, mg); err != nil {
				return err
			}
			return l.removed(ctx, kAgent, true, "", id)
		}},
	})
}

// authCase is one auth type's credential for credentialAuthTypes.
type authCase struct {
	name string
	auth *v1alpha1.AuthParameters
}

// authTypeCases are the credentials of each auth type that
// credentialAuthTypes makes, each with an MCP server URL of its own where its
// type has one.
func authTypeCases() []authCase {
	return []authCase{
		{"static-bearer", staticBearer(keyBearerURL)},
		{"mcp-oauth", &v1alpha1.AuthParameters{McpOauth: &v1alpha1.McpOauthParameters{
			AccessTokenWoSecretRef: selector(keyAccess), AccessTokenWoVersion: new(1.0), McpServerURLSecretRef: selector(keyOAuthURL),
			Refresh: &v1alpha1.RefreshParameters{
				ClientID: str("livecheck-client"), RefreshTokenWoSecretRef: *selector(keyRefresh), RefreshTokenWoVersion: new(1.0),
				TokenEndpointSecretRef: *selector(keyEndpoint),
				TokenEndpointAuth:      &v1alpha1.TokenEndpointAuthParameters{None: &v1alpha1.TokenEndpointAuthNoneParameters{}},
			},
		}}},
		{"environment-variable", envVarAuth("LIVECHECK_VALUE_LIMITED", &v1alpha1.EnvironmentVariableNetworkingParameters{
			Limited: &v1alpha1.NetworkingLimitedParameters{AllowedHosts: []*string{str("api.example.com")}},
		})},
	}
}

// envVarAuth is an environment_variable credential's auth for the variable
// secretName, its value from the values Secret, with networking (nil for
// none). Each credential in a vault names a variable of its own.
func envVarAuth(secretName string, networking *v1alpha1.EnvironmentVariableNetworkingParameters) *v1alpha1.AuthParameters {
	return &v1alpha1.AuthParameters{EnvironmentVariable: &v1alpha1.EnvironmentVariableParameters{
		SecretName: str(secretName), SecretValueWoSecretRef: selector(keyValue), SecretValueWoVersion: new(1.0),
		Networking: networking,
	}}
}

// credentialAuthTypes: a credential of each auth type is created and settles;
// what the API returns for each is recorded. For environment_variable it also
// records injection_location as returned when the spec leaves it out, what a
// create without networking does, and what dropping networking from a spec does.
func (l *livecheck) credentialAuthTypes(ctx context.Context) {
	group := "credential-auth-types"
	cases := authTypeCases()
	var wg sync.WaitGroup
	for _, c := range cases {
		wg.Go(func() { l.guard(group+"/"+c.name, func() { l.credentialAuthType(ctx, group, c.name, c.auth) }) })
	}
	wg.Go(func() {
		l.guard(group+"/environment-variable-without-networking", func() {
			mg := l.noNetworkingCredential()
			start := time.Now()
			l.rep.record(group+"/environment-variable-without-networking", start, l.withoutNetworking(ctx, mg))
		})
	})
	wg.Wait()
}

// credentialAuthType runs the steps of one auth type's credential: create and
// settle, drop networking (environment_variable alone), delete.
func (l *livecheck) credentialAuthType(ctx context.Context, group, authName string, auth *v1alpha1.AuthParameters) {
	name := l.prefix + "-" + authName
	mg := l.newCredential(name, name, auth)
	var id string
	l.steps(ctx, group+"/"+authName, []step{
		{"create-settle", func(ctx context.Context) error {
			var err error
			if id, err = l.createSettle(ctx, mg); err != nil {
				return err
			}
			obj, err := l.ws.get(ctx, kCredential, l.parentVaultID, id)
			if err != nil {
				return err
			}
			l.rep.note("credential "+authName+" auth, as returned", "%s", l.shape(obj["auth"]))
			return nil
		}},
		{"networking-dropped", func(ctx context.Context) error {
			if authName != "environment-variable" {
				return nil
			}
			return l.networkingDropped(ctx, mg, id)
		}},
		{"delete", func(ctx context.Context) error {
			if err := l.deleteAndWait(ctx, mg); err != nil {
				return err
			}
			return l.removed(ctx, kCredential, false, l.parentVaultID, id)
		}},
	})
}

// createSettle creates a credential in the parent vault, waits for it to be
// Ready and settled, and returns its ID.
func (l *livecheck) createSettle(ctx context.Context, mg *v1alpha1.VaultCredential) (string, error) {
	if err := l.kube.Create(ctx, mg); err != nil {
		return "", fmt.Errorf("create %s: %w", mg.Name, err)
	}
	id, _, err := l.ready(ctx, mg, kCredential, l.parentVaultID)
	if err != nil {
		return "", err
	}
	return id, settled(ctx, l.t, l.observer(mg, kCredential, l.parentVaultID))
}

// networkingDropped drops networking from an environment_variable
// credential's spec. The API refuses such a credential without networking, so
// the provider must refuse the change: Synced=False, with no write.
func (l *livecheck) networkingDropped(ctx context.Context, mg *v1alpha1.VaultCredential, id string) error {
	obs := l.observer(mg, kCredential, l.parentVaultID)
	o0, err := obs(ctx)
	if err != nil {
		return err
	}
	if err := change(ctx, l.kube, mg, func() { mg.Spec.ForProvider.Auth.EnvironmentVariable.Networking = nil }); err != nil {
		return err
	}
	return l.refusedWithoutWrite(ctx, "networking dropped from an environment_variable spec", "networking", obs, o0,
		func(ctx context.Context) (string, error) {
			obj, err := l.ws.get(ctx, kCredential, l.parentVaultID, id)
			if err != nil {
				return "", err
			}
			auth, _ := obj["auth"].(map[string]any)
			return l.shape(auth["networking"]), nil
		})
}

// refusedWithoutWrite passes when a change the API cannot take (the API
// refuses an environment_variable credential without networking) is refused:
// Synced=False with a message that names want (in any case), and across a
// poll no update and the object unchanged. Anything
// else fails, and is recorded under what: an update that settles (with the
// networking the API then holds, from held), no update and no refusal, or a
// loop when the provider keeps writing.
func (l *livecheck) refusedWithoutWrite(ctx context.Context, what, want string, obs observer, o0 observation,
	held func(context.Context) (string, error)) error {
	var last observation
	quiet := time.Now().Add(3 * l.t.poll)
	err := waitFor(ctx, l.t, 3*l.t.poll+time.Minute, "a refusal, an update or three quiet polls",
		func(ctx context.Context) (bool, string, error) {
			var err error
			if last, err = obs(ctx); err != nil {
				return false, "", err
			}
			return last.updates > o0.updates || last.synced == "False" || time.Now().After(quiet), "", nil
		})
	if err != nil {
		return err
	}
	if last.synced == "False" && last.updates == o0.updates {
		l.rep.note(what, "refused: %s", last.syncedMessage)
		if !strings.Contains(strings.ToLower(last.syncedMessage), strings.ToLower(want)) {
			return fmt.Errorf("the resource was Synced=False, but its message does not name %q: %s", want, last.syncedMessage)
		}
		if err := onePoll(ctx, l.t, obs); err != nil {
			return err
		}
		o1, err := obs(ctx)
		if err != nil {
			return err
		}
		if o1.updates != o0.updates || o1.api != o0.api {
			return fmt.Errorf("refused, but %d update(s) and the object went from %q to %q; want no write",
				o1.updates-o0.updates, o0.api, o1.api)
		}
		return nil
	}
	if err := settled(ctx, l.t, obs); err != nil {
		return err
	}
	if last.updates == o0.updates {
		l.rep.note(what, "no refusal and no update")
		return errors.New("no refusal and no update; want Synced=False with no write")
	}
	networking, err := held(ctx)
	if err != nil {
		return err
	}
	l.rep.note(what, "%d update(s); the API then holds networking %s", last.updates-o0.updates, networking)
	return fmt.Errorf("%d update(s), the API then holding networking %s; want Synced=False with no write",
		last.updates-o0.updates, networking)
}

// withoutNetworking creates an environment_variable credential whose spec
// has no networking, and records what follows: a refusal, or the networking
// the API gave it. It fails only if the resource does not settle.
func (l *livecheck) withoutNetworking(ctx context.Context, mg *v1alpha1.VaultCredential) error {
	if err := l.kube.Create(ctx, mg); err != nil {
		return fmt.Errorf("create %s: %w", mg.Name, err)
	}
	obs := l.observer(mg, kCredential, l.parentVaultID)
	var last observation
	err := waitFor(ctx, l.t, 3*time.Minute, "Ready or a refusal", func(ctx context.Context) (bool, string, error) {
		var err error
		if last, err = obs(ctx); err != nil {
			return false, "", err
		}
		return (last.ready == "True" && last.synced == "True") || last.synced == "False", last.syncedMessage, nil
	})
	if err != nil {
		return err
	}
	if last.synced == "False" {
		l.rep.note("environment_variable created without networking", "refused: %s", last.syncedMessage)
	} else {
		if err := settled(ctx, l.t, obs); err != nil {
			return err
		}
		obj, err := l.ws.get(ctx, kCredential, l.parentVaultID, last.externalName)
		if err != nil {
			return err
		}
		auth, _ := obj["auth"].(map[string]any)
		l.rep.note("environment_variable created without networking", "created; the API gave it networking %s",
			l.shape(auth["networking"]))
	}
	return l.deleteAndWait(ctx, mg)
}

// deletionProtection: a vault whose spec sets deletionProtection true is
// refused on delete, with Synced=False, keeps its finalizer and its object
// across a poll; dropping Delete from its management policies then lets the
// resource go and keeps the object.
func (l *livecheck) deletionProtection(ctx context.Context) {
	name := l.prefix + "-protected"
	mg := l.newVault(name, name)
	mg.Spec.ForProvider.DeletionProtection = new(true)
	var id string
	l.steps(ctx, "deletion-protection", []step{
		{"refused", func(ctx context.Context) error {
			if err := l.kube.Create(ctx, mg); err != nil {
				return fmt.Errorf("create %s: %w", name, err)
			}
			var err error
			if id, _, err = l.ready(ctx, mg, kVault, ""); err != nil {
				return err
			}
			if err := l.kube.Delete(ctx, mg); err != nil {
				return fmt.Errorf("delete %s: %w", name, err)
			}
			msg, err := l.syncedFalse(ctx, mg, "protect")
			l.rep.note("delete refused by deletion protection", "%s", msg)
			if err != nil {
				return err
			}
			if err := onePoll(ctx, l.t, l.observer(mg, kVault, "")); err != nil {
				return err
			}
			if len(mg.GetFinalizers()) == 0 {
				return errors.New("the finalizer was removed")
			}
			return l.kept(ctx, kVault, "", id)
		}},
		{"orphaned", func(ctx context.Context) error {
			if err := change(ctx, l.kube, mg, func() { mg.SetManagementPolicies(orphanPolicies) }); err != nil {
				return err
			}
			if err := l.deleteAndWait(ctx, mg); err != nil {
				return err
			}
			return l.kept(ctx, kVault, "", id)
		}},
	})
}

// noNetworkingCredential is the environment_variable credential, without
// networking, that credentialAuthTypes makes in the parent vault.
func (l *livecheck) noNetworkingCredential() *v1alpha1.VaultCredential {
	name := l.prefix + "-no-networking"
	return l.newCredential(name, name, envVarAuth("LIVECHECK_VALUE_NO_NETWORKING", nil))
}

// replacementCredential is the credential forcedReplacement makes in the
// parent vault and then tries to move.
func (l *livecheck) replacementCredential(name string) *v1alpha1.VaultCredential {
	return l.newCredential(name, name, staticBearer(keyReplaceURL))
}

// forcedReplacement: moving a credential to another vault, which upstream can
// only do by replacing it, is refused with Synced=False; across a poll the
// credential is not written, stays in its vault, and no second one is made in
// the other vault.
func (l *livecheck) forcedReplacement(ctx context.Context) {
	name := l.prefix + "-replace"
	target := l.newVault(name+"-target", name+"-target")
	mg := l.replacementCredential(name)
	var id, targetID string
	l.steps(ctx, "forced-replacement", []step{
		{"refused", func(ctx context.Context) error {
			if err := l.kube.Create(ctx, target); err != nil {
				return fmt.Errorf("create %s: %w", target.Name, err)
			}
			var err error
			if targetID, _, err = l.ready(ctx, target, kVault, ""); err != nil {
				return err
			}
			if err := l.kube.Create(ctx, mg); err != nil {
				return fmt.Errorf("create %s: %w", name, err)
			}
			if id, _, err = l.ready(ctx, mg, kCredential, l.parentVaultID); err != nil {
				return err
			}
			obs := l.observer(mg, kCredential, l.parentVaultID)
			o0, err := obs(ctx)
			if err != nil {
				return err
			}
			err = change(ctx, l.kube, mg, func() {
				mg.Spec.ForProvider.VaultID = nil
				mg.Spec.ForProvider.VaultIDRef = &xpv2.NamespacedReference{Name: target.Name}
			})
			if err != nil {
				return err
			}
			msg, err := l.syncedFalse(ctx, mg, "replace")
			l.rep.note("forced replacement refused", "%s", msg)
			if err != nil {
				return err
			}
			if err := onePoll(ctx, l.t, obs); err != nil {
				return err
			}
			o1, err := obs(ctx)
			if err != nil {
				return err
			}
			// The observer reads the credential in its old vault.
			if o1.updates != o0.updates || o1.api != o0.api {
				return fmt.Errorf("%d updates; the credential went from %q to %q; want no write", o1.updates-o0.updates,
					o0.api, o1.api)
			}
			moved, err := l.ws.credentialsNamed(ctx, targetID, name)
			if err != nil {
				return err
			}
			if len(moved) > 0 {
				return fmt.Errorf("credentials named %s in the other vault: %v, want none", name, moved)
			}
			return l.kept(ctx, kCredential, l.parentVaultID, id)
		}},
		{"delete", func(ctx context.Context) error {
			err := l.deleteAndWait(ctx, mg)
			if _, gerr := l.ws.get(ctx, kCredential, l.parentVaultID, id); gerr == nil {
				l.rep.note("refused replacement, then delete", "the credential is kept in its vault")
			} else if errors.Is(gerr, errGone) {
				l.rep.note("refused replacement, then delete", "the credential is deleted")
			}
			return errors.Join(err, l.deleteAndWait(ctx, target))
		}},
	})
}
