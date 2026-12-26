// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// kind is a kind of Managed Agents object, named as the provider's managed
// resource is, in lower case.
type kind string

// The kinds the provider serves.
const (
	kAgent       kind = "agent"
	kEnvironment kind = "environment"
	kVault       kind = "vault"
	kCredential  kind = "vaultcredential"
	kSkill       kind = "skill"
	kMemoryStore kind = "memorystore"
	kMemory      kind = "memory"
)

// errGone is what get returns for an object the API answers 404 for.
var errGone = errors.New("the API has no such object (404)")

// workspace reads and removes Managed Agents objects directly, through the
// official SDK, beside the provider: to see what the provider did, to make the
// one object a check needs made outside the provider, and to remove, by run
// prefix, everything a run made.
type workspace struct {
	client anthropic.Client

	mu sync.Mutex
	// denied counts the API's 401 and 403 answers.
	denied int
	// headers records whether any answer carried each header in scopeHeaders.
	headers map[string]bool
}

// scopeHeaders are the answer headers that say which organization and
// workspace a key acts in. The livecheck records whether they are present,
// never their values.
var scopeHeaders = []string{"anthropic-organization-id", "anthropic-workspace-id"}

// newWorkspace returns a workspace that calls baseURL (the production API when
// empty) with apiKey. It reads nothing from the environment: not
// ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN or ANTHROPIC_BASE_URL.
func newWorkspace(apiKey redacted, baseURL string) *workspace {
	w := &workspace{headers: map[string]bool{}}
	opts := []option.RequestOption{
		option.WithoutEnvironmentDefaults(), option.WithAPIKey(string(apiKey)), option.WithMiddleware(w.observe),
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	w.client = anthropic.NewClient(opts...)
	return w
}

// observe counts refusals of the key and notes the scope headers of each answer.
func (w *workspace) observe(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	resp, err := next(req)
	if resp != nil {
		w.mu.Lock()
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			w.denied++
		}
		for _, h := range scopeHeaders {
			if resp.Header.Get(h) != "" {
				w.headers[h] = true
			}
		}
		w.mu.Unlock()
	}
	return resp, err
}

// scope describes the key's credential scope as far as the run can tell: its
// kind from its prefix, the scope headers the API's answers carried, and how
// many calls the API refused as unauthorized or forbidden.
func (w *workspace) scope(apiKey redacted) string {
	key := string(apiKey)
	var kindOf string
	switch {
	case strings.HasPrefix(key, "sk-ant-admin"):
		kindOf = "an Admin API key (sk-ant-admin...)"
	case strings.HasPrefix(key, "sk-ant-api"):
		kindOf = "a workspace API key (sk-ant-api...)"
	case strings.HasPrefix(key, "sk-ant-oat"):
		kindOf = "an OAuth access token (sk-ant-oat...)"
	case strings.HasPrefix(key, "sk-ant-"):
		// Only the family is shown: what follows may be the secret itself.
		kindOf = "an sk-ant- key of a kind not recognised (workspace or admin key not determined)"
	default:
		kindOf = "key prefix not recognised (workspace or admin key not determined)"
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var present []string
	for _, h := range scopeHeaders {
		if w.headers[h] {
			present = append(present, h)
		}
	}
	headers := "none of " + strings.Join(scopeHeaders, ", ")
	if len(present) > 0 {
		headers = strings.Join(present, ", ") + " (values not shown)"
	}
	return fmt.Sprintf("%s; answers carried %s; 401/403 answers to the livecheck's own calls: %d", kindOf, headers, w.denied)
}

// isStatus reports whether err is the API's answer with that status.
func isStatus(err error, status int) bool {
	var apiErr *anthropic.Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == status
}

// rawJSON returns the JSON the API answered with.
func rawJSON(r interface{ RawJSON() string }, err error) (string, error) {
	if err != nil {
		return "", err
	}
	return r.RawJSON(), nil
}

// get returns the object as the API returns it, decoded from its JSON;
// errGone when the API answers 404. parent is a credential's vault.
func (w *workspace) get(ctx context.Context, k kind, parent, id string) (map[string]any, error) {
	var raw string
	var err error
	switch k {
	case kAgent:
		raw, err = rawJSON(w.client.Beta.Agents.Get(ctx, id, anthropic.BetaAgentGetParams{}))
	case kEnvironment:
		raw, err = rawJSON(w.client.Beta.Environments.Get(ctx, id, anthropic.BetaEnvironmentGetParams{}))
	case kVault:
		raw, err = rawJSON(w.client.Beta.Vaults.Get(ctx, id, anthropic.BetaVaultGetParams{}))
	case kCredential:
		raw, err = rawJSON(w.client.Beta.Vaults.Credentials.Get(ctx, id, anthropic.BetaVaultCredentialGetParams{VaultID: parent}))
	case kSkill:
		raw, err = rawJSON(w.client.Beta.Skills.Get(ctx, id, anthropic.BetaSkillGetParams{}))
	case kMemoryStore:
		raw, err = rawJSON(w.client.Beta.MemoryStores.Get(ctx, id, anthropic.BetaMemoryStoreGetParams{}))
	case kMemory:
		raw, err = rawJSON(w.client.Beta.MemoryStores.Memories.Get(ctx, id, anthropic.BetaMemoryStoreMemoryGetParams{MemoryStoreID: parent}))
	default:
		return nil, fmt.Errorf("no such kind %q", k)
	}
	if isStatus(err, http.StatusNotFound) {
		return nil, errGone
	}
	if err != nil {
		return nil, fmt.Errorf("get %s %s: %w", k, id, err)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil, fmt.Errorf("decode %s %s: %w", k, id, err)
	}
	return obj, nil
}

// fingerprint is what changes when the API writes the object: its
// updated_at, an agent's version, a skill's latest version, a memory's
// version ID, and whether it is archived or gone. Two reads with the same
// fingerprint saw no write between them.
func (w *workspace) fingerprint(ctx context.Context, k kind, parent, id string) (string, error) {
	obj, err := w.get(ctx, k, parent, id)
	if errors.Is(err, errGone) {
		return "gone", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("updated_at=%v version=%v latest_version_id=%v memory_version_id=%v archived_at=%v",
		obj["updated_at"], obj["version"], obj["latest_version_id"], obj["memory_version_id"], obj["archived_at"]), nil
}

// mcpAgent is an agent made outside the provider with one URL MCP server, and
// the MCP toolset that uses it.
type mcpAgent struct {
	name, model, system, server, url string
}

// newMCPAgent makes a, as the console would, and returns its ID.
func (w *workspace) newMCPAgent(ctx context.Context, a mcpAgent) (string, error) {
	made, err := w.client.Beta.Agents.New(ctx, anthropic.BetaAgentNewParams{
		Name:       a.name,
		Model:      anthropic.BetaManagedAgentsModelConfigParams{ID: a.model},
		System:     anthropic.String(a.system),
		MCPServers: []anthropic.BetaManagedAgentsURLMCPServerParams{{Name: a.server, URL: a.url}},
		Tools: []anthropic.BetaAgentNewParamsToolUnion{
			{OfMCPToolset: &anthropic.BetaManagedAgentsMCPToolsetParams{MCPServerName: a.server}},
		},
	})
	if err != nil {
		return "", fmt.Errorf("create agent %s: %w", a.name, err)
	}
	return made.ID, nil
}

// credentialsNamed returns the IDs of the credentials in the vault whose
// display name is name.
func (w *workspace) credentialsNamed(ctx context.Context, vault, name string) ([]string, error) {
	var out []string
	pager := w.client.Beta.Vaults.Credentials.ListAutoPaging(ctx, vault, anthropic.BetaVaultCredentialListParams{IncludeArchived: anthropic.Bool(true)})
	for pager.Next() {
		if c := pager.Current(); c.DisplayName == name {
			out = append(out, c.ID)
		}
	}
	if err := pager.Err(); err != nil {
		return nil, fmt.Errorf("list the credentials of vault %s: %w", vault, err)
	}
	return out, nil
}

// swept is one object sweep removed.
type swept struct {
	kind kind
	id   string
	name string
}

// sweep archives every live agent, and deletes every environment, vault (and
// each credential in it), skill and memory store (and each memory in it),
// whose name or display name starts with prefix and a hyphen, archived ones
// included where the API lists them only on request. It lists first and
// removes after, kind by kind, so a page is never read while it changes; it
// goes on past a failure and returns every error joined. It catches what the
// provider made and never recorded as well as what a check left.
func (w *workspace) sweep(ctx context.Context, prefix string) ([]swept, error) {
	// The run's names are prefix-<what>: the hyphen keeps livecheck-1234abcd
	// from matching another run's livecheck-1234abcd0.
	prefix += "-"
	var done []swept
	var errs []error
	remove := func(k kind, id, name string, call func() error) {
		if err := call(); err != nil && !isStatus(err, http.StatusNotFound) {
			errs = append(errs, fmt.Errorf("remove %s %s (%s): %w", k, id, name, err))
			return
		}
		done = append(done, swept{k, id, name})
	}

	agents := w.client.Beta.Agents.ListAutoPaging(ctx, anthropic.BetaAgentListParams{})
	for _, a := range collect(agents.Next, agents.Current, agents.Err, &errs, "agents") {
		if strings.HasPrefix(a.Name, prefix) && a.ArchivedAt.IsZero() {
			remove(kAgent, a.ID, a.Name, func() error {
				_, err := w.client.Beta.Agents.Archive(ctx, a.ID, anthropic.BetaAgentArchiveParams{})
				return err
			})
		}
	}
	envs := w.client.Beta.Environments.ListAutoPaging(ctx, anthropic.BetaEnvironmentListParams{IncludeArchived: anthropic.Bool(true)})
	for _, e := range collect(envs.Next, envs.Current, envs.Err, &errs, "environments") {
		if strings.HasPrefix(e.Name, prefix) {
			remove(kEnvironment, e.ID, e.Name, func() error {
				_, err := w.client.Beta.Environments.Delete(ctx, e.ID, anthropic.BetaEnvironmentDeleteParams{})
				return err
			})
		}
	}
	vaults := w.client.Beta.Vaults.ListAutoPaging(ctx, anthropic.BetaVaultListParams{IncludeArchived: anthropic.Bool(true)})
	for _, v := range collect(vaults.Next, vaults.Current, vaults.Err, &errs, "vaults") {
		if !strings.HasPrefix(v.DisplayName, prefix) {
			continue
		}
		creds := w.client.Beta.Vaults.Credentials.ListAutoPaging(ctx, v.ID, anthropic.BetaVaultCredentialListParams{IncludeArchived: anthropic.Bool(true)})
		for _, c := range collect(creds.Next, creds.Current, creds.Err, &errs, "credentials of vault "+v.ID) {
			remove(kCredential, c.ID, c.DisplayName, func() error {
				_, err := w.client.Beta.Vaults.Credentials.Delete(ctx, c.ID, anthropic.BetaVaultCredentialDeleteParams{VaultID: v.ID})
				return err
			})
		}
		remove(kVault, v.ID, v.DisplayName, func() error {
			_, err := w.client.Beta.Vaults.Delete(ctx, v.ID, anthropic.BetaVaultDeleteParams{})
			return err
		})
	}
	skills := w.client.Beta.Skills.ListAutoPaging(ctx, anthropic.BetaSkillListParams{Source: anthropic.String("custom")})
	for _, s := range collect(skills.Next, skills.Current, skills.Err, &errs, "skills") {
		if strings.HasPrefix(s.DisplayName, prefix) {
			remove(kSkill, s.ID, s.DisplayName, func() error {
				_, err := w.client.Beta.Skills.Delete(ctx, s.ID, anthropic.BetaSkillDeleteParams{})
				return err
			})
		}
	}
	stores := w.client.Beta.MemoryStores.ListAutoPaging(ctx, anthropic.BetaMemoryStoreListParams{IncludeArchived: anthropic.Bool(true)})
	for _, m := range collect(stores.Next, stores.Current, stores.Err, &errs, "memory stores") {
		if !strings.HasPrefix(m.Name, prefix) {
			continue
		}
		memories := w.client.Beta.MemoryStores.Memories.ListAutoPaging(ctx, m.ID, anthropic.BetaMemoryStoreMemoryListParams{})
		for _, item := range collect(memories.Next, memories.Current, memories.Err, &errs, "memories of memory store "+m.ID) {
			if item.Type == "memory" {
				mem := item.AsMemory()
				remove(kMemory, mem.ID, mem.Path, func() error {
					_, err := w.client.Beta.MemoryStores.Memories.Delete(ctx, mem.ID, anthropic.BetaMemoryStoreMemoryDeleteParams{MemoryStoreID: m.ID})
					return err
				})
			}
		}
		remove(kMemoryStore, m.ID, m.Name, func() error {
			_, err := w.client.Beta.MemoryStores.Delete(ctx, m.ID, anthropic.BetaMemoryStoreDeleteParams{})
			return err
		})
	}
	return done, errors.Join(errs...)
}

// collect reads every item of a pager, adding its error to errs.
func collect[T any](next func() bool, current func() T, failed func() error, errs *[]error, what string) []T {
	var out []T
	for next() {
		out = append(out, current())
	}
	if err := failed(); err != nil {
		*errs = append(*errs, fmt.Errorf("list %s: %w", what, err))
	}
	return out
}
