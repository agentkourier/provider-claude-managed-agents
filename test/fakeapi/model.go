// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package fakeapi

import (
	"fmt"
	"maps"
	"strings"
)

// writeOnlyKeys are the body fields the API takes and never returns: a
// credential's secrets and a deployment GitHub repository's authorization token.
var writeOnlyKeys = map[string]bool{
	"token": true, "access_token": true, "refresh_token": true, "client_secret": true, "secret_value": true,
	"authorization_token": true,
}

// sensitiveKeys are the body fields that are returned but must never be
// logged: MCP server URLs and OAuth token endpoints.
var sensitiveKeys = map[string]bool{"mcp_server_url": true, "token_endpoint": true, "url": true}

// stripWriteOnly removes every write-only field from v, in place, and returns
// their string values by path (for example "auth.token"). A null value is
// dropped and changes nothing.
func stripWriteOnly(v any, path string, out map[string]string) {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			p := join(path, k)
			if writeOnlyKeys[k] {
				if s, ok := val.(string); ok {
					out[p] = s
				}
				delete(t, k)
				continue
			}
			stripWriteOnly(val, p, out)
		}
	case []any:
		for i, val := range t {
			stripWriteOnly(val, fmt.Sprintf("%s[%d]", path, i), out)
		}
	}
}

func join(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// applyBody applies a create or update body to o. An update replaces each
// top-level field it sends, except auth and config, which it merges into the
// stored ones, as the API keeps what an update leaves out: config one level
// deep, auth at every level (see mergeVariant).
func applyBody(o *object, in map[string]any, create bool) error {
	// Deployments replace the resources list whole on update: clear any
	// stored write-only resource tokens whenever a body sets resources so an
	// update that omits a token clears it instead of silently preserving it.
	if o.kind == Deployments {
		if _, hasResources := in["resources"]; hasResources {
			for k := range o.writeOnly {
				if strings.HasPrefix(k, "resources[") {
					delete(o.writeOnly, k)
				}
			}
		}
	}
	wo := map[string]string{}
	stripWriteOnly(in, "", wo)
	for k, v := range wo {
		o.writeOnly[k] = v
	}
	if create {
		switch o.kind {
		case Agents, Environments, MemoryStores:
			if s, _ := in["name"].(string); s == "" {
				return invalid("name: field required")
			}
		case Deployments:
			if s, _ := in["name"].(string); s == "" {
				return invalid("name: field required")
			}
			if s, _ := in["environment_id"].(string); s == "" {
				return invalid("environment_id: field required")
			}
			if in["agent"] == nil {
				return invalid("agent: field required")
			}
			if evs, ok := in["initial_events"].([]any); !ok || len(evs) == 0 {
				return invalid("initial_events: field required")
			}
		case Vaults:
			if s, _ := in["display_name"].(string); s == "" {
				return invalid("display_name: field required")
			}
		case Credentials:
			auth, ok := in["auth"].(map[string]any)
			if !ok {
				return invalid("auth: field required")
			}
			// The real API's answer, status, type and message, to an
			// environment variable credential created without networking.
			if auth["type"] == "environment_variable" && auth["networking"] == nil {
				return invalid("auth.networking: Field required")
			}
		}
	}
	for k, v := range in {
		switch k {
		case "id", "type", "created_at", "updated_at", "archived_at", "vault_id":
			continue
		case "auth", "config":
			nv, ok := v.(map[string]any)
			old, _ := o.data[k].(map[string]any)
			if !create && ok && old != nil && sameVariant(old, nv) {
				if k == "auth" {
					mergeVariant(old, nv)
				} else {
					maps.Copy(old, nv)
				}
				continue
			}
		}
		o.data[k] = v
	}
	return nil
}

// sameVariant reports whether an update's object nv is the variant old is: it
// names no type, or old's.
func sameVariant(old, nv map[string]any) bool { return nv["type"] == nil || nv["type"] == old["type"] }

// mergeVariant merges src into dst at every level: an object src sends is
// merged into dst's object of the same variant, and anything else replaces
// what dst holds. An update that sends auth.refresh.refresh_token alone keeps
// refresh's client_id and token_endpoint. networking is the exception: the API
// replaces it whole, and keeps it when an update sends null for it, as a run
// against the real API showed (a credential whose spec had no networking was
// updated on every poll and kept its networking).
func mergeVariant(dst, src map[string]any) {
	for k, v := range src {
		if k == "networking" && v == nil {
			continue
		}
		nv, ok := v.(map[string]any)
		old, _ := dst[k].(map[string]any)
		if ok && old != nil && k != "networking" && sameVariant(old, nv) {
			mergeVariant(old, nv)
			continue
		}
		dst[k] = v
	}
}

// setDefault sets m[k] to v when m has no k.
func setDefault(m map[string]any, k string, v any) {
	if _, ok := m[k]; !ok {
		m[k] = v
	}
}

// fillDefaults adds the fields the API computes when a body leaves them out.
func fillDefaults(o *object) {
	d := o.data
	switch o.kind {
	case Agents:
		for _, k := range []string{"description", "system", "multiagent"} {
			setDefault(d, k, nil)
		}
		for _, k := range []string{"tools", "skills", "mcp_servers"} {
			if d[k] == nil {
				d[k] = []any{}
			}
		}
		if d["metadata"] == nil {
			d["metadata"] = map[string]any{}
		}
		d["model"] = normalizeModel(d["model"])
		if d["execution_identity"] == nil {
			d["execution_identity"] = map[string]any{"type": "service_account"}
		}
		// A multiagent_20261001 configuration gets each of its switches
		// the body leaves out as disabled, an object with no fields.
		if m, ok := d["multiagent"].(map[string]any); ok && m["type"] == "multiagent_20261001" {
			for _, k := range []string{"advisor", "subagents", "workflows"} {
				if m[k] == nil {
					m[k] = map[string]any{"type": "disabled"}
				}
			}
		}
	case Environments:
		// The API returns an environment's description as a string, empty
		// when none was set.
		if d["description"] == nil {
			d["description"] = ""
		}
		if d["scope"] == nil {
			d["scope"] = "organization"
		}
		d["config"] = environmentConfig(d["config"])
	case Credentials:
		setDefault(d, "display_name", nil)
		credentialDefaults(d["auth"])
	case MemoryStores:
		setDefault(d, "description", nil)
	case Deployments:
		setDefault(d, "status", "active")
		setDefault(d, "paused_reason", nil)
		if d["description"] == nil {
			d["description"] = ""
		}
		for _, k := range []string{"vault_ids", "resources"} {
			if d[k] == nil {
				d[k] = []any{}
			}
		}
		for _, k := range []string{"schedule", "budget"} {
			setDefault(d, k, nil)
		}
		if ag, ok := d["agent"].(map[string]any); ok {
			if ag["version"] == nil {
				ag["version"] = int64(1)
			}
		}
		if sched, ok := d["schedule"].(map[string]any); ok && sched["type"] == "cron" {
			setDefault(sched, "last_run_at", nil)
			if d["archived_at"] != nil {
				sched["upcoming_runs_at"] = []any{}
			} else if sched["upcoming_runs_at"] == nil {
				sched["upcoming_runs_at"] = []any{
					"2027-01-01T09:00:00Z",
					"2027-01-02T09:00:00Z",
				}
			}
		}
	}
	if d["metadata"] == nil {
		d["metadata"] = map[string]any{}
	}
}

// credentialDefaults adds the auth fields the API computes: an OAuth
// credential's expiry and refresh scope, returned as null, and where an
// environment variable's value may be substituted, always an object with body
// and header (the SDK's response type requires both). Either one left out is
// the other's opposite, as the upstream schema's description says. Both left
// out, the fake substitutes in both: unverified, a guess, as nothing in the
// SDK or upstream says what the API does then.
func credentialDefaults(a any) {
	auth, _ := a.(map[string]any)
	switch auth["type"] {
	case "mcp_oauth":
		setDefault(auth, "expires_at", nil)
		if refresh, ok := auth["refresh"].(map[string]any); ok {
			setDefault(refresh, "scope", nil)
		}
	case "environment_variable":
		loc, _ := auth["injection_location"].(map[string]any)
		if loc == nil {
			loc = map[string]any{}
		}
		body, hasBody := loc["body"].(bool)
		header, hasHeader := loc["header"].(bool)
		switch {
		case !hasBody && !hasHeader:
			body, header = true, true
		case !hasBody:
			body = !header
		case !hasHeader:
			header = !body
		}
		auth["injection_location"] = map[string]any{"body": body, "header": header}
	}
}

// normalizeModel returns the model as the API does: an object with a speed.
func normalizeModel(m any) any {
	switch v := m.(type) {
	case string:
		return map[string]any{"id": v, "speed": "standard"}
	case map[string]any:
		setDefault(v, "speed", "standard")
		return v
	}
	return m
}

// environmentConfig fills an environment's config as the API returns it: a
// cloud config, unrestricted networking, and every package list.
func environmentConfig(c any) map[string]any {
	cfg, _ := c.(map[string]any)
	if cfg == nil {
		cfg = map[string]any{}
	}
	setDefault(cfg, "type", "cloud")
	if cfg["type"] != "cloud" {
		return cfg
	}
	net, _ := cfg["networking"].(map[string]any)
	if net == nil {
		net = map[string]any{"type": "unrestricted"}
	}
	if net["type"] == "limited" {
		setDefault(net, "allow_mcp_servers", false)
		setDefault(net, "allow_package_managers", false)
		if net["allowed_hosts"] == nil {
			net["allowed_hosts"] = []any{}
		}
	}
	cfg["networking"] = net
	pkgs, _ := cfg["packages"].(map[string]any)
	if pkgs == nil {
		pkgs = map[string]any{}
	}
	setDefault(pkgs, "type", "packages")
	for _, k := range []string{"apt", "cargo", "gem", "go", "npm", "pip"} {
		if pkgs[k] == nil {
			pkgs[k] = []any{}
		}
	}
	cfg["packages"] = pkgs
	return cfg
}
