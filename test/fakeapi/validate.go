// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package fakeapi

import (
	"fmt"
	"strings"
)

// unionPaths are the body objects the API reads as a union of variants told
// apart by their type, by path with array indexes left out. Every variant the
// upstream Terraform provider sends names its type.
var unionPaths = map[string]bool{
	"agent": true,
	"auth":  true, "auth.networking": true, "auth.refresh.token_endpoint_auth": true,
	"budget": true,
	"config": true, "config.networking": true,
	"execution_identity": true,
	"initial_events":     true, "initial_events.content": true, "initial_events.content.source": true, "initial_events.rubric": true,
	"multiagent": true, "multiagent.advisor": true, "multiagent.subagents": true, "multiagent.workflows": true,
	"multiagent.agents": true, "multiagent.subagents.predefined_agents": true, "multiagent.workflows.predefined_agents": true,
	"resources": true, "resources.checkout": true,
	"schedule": true,
	"tools":    true, "mcp_servers": true, "skills": true,
	"tools.configs.url_sources.client_tool_results": true, "tools.configs.url_sources.server_tool_results": true,
}

// immutableOnUpdate are the credential fields the API takes only on create:
// its update parameters have none of them.
var immutableOnUpdate = map[string]bool{
	"auth.mcp_server_url": true, "auth.refresh.client_id": true, "auth.refresh.token_endpoint": true,
	"auth.secret_name": true,
}

// validate refuses a create or update body the API would: a union object, or
// an element of a union array, without a type; a URL MCP server without a
// url; a null array element; and, on a credential's update, a field fixed at
// create.
func validate(k Kind, in map[string]any, create bool) *apiError {
	return walkBody(in, "", func(path string, v any, inArray bool) *apiError {
		switch {
		case v == nil && inArray:
			return invalid("%s: null is not a valid element", path)
		case k == Credentials && !create && immutableOnUpdate[unindexed(path)]:
			return invalid("%s: cannot be changed after create", path)
		case v != nil && unionPaths[unindexed(path)]:
			if _, isArray := v.([]any); isArray {
				// A union array: each element is checked on its own.
				return nil
			}
			m, ok := v.(map[string]any)
			t, _ := m["type"].(string)
			if !ok || t == "" {
				return invalid("%s.type: field required", path)
			}
			// A URL MCP server must say where it is; the API stores the
			// list a body sends whole, so an update needs it too.
			if u, _ := m["url"].(string); unindexed(path) == "mcp_servers" && t == "url" && u == "" {
				return invalid("%s.url: field required", path)
			}
		}
		return nil
	})
}

// walkBody calls fn on every value under v, depth first, with its path
// (array elements as path[i]) and whether it is an array element.
func walkBody(v any, path string, fn func(path string, v any, inArray bool) *apiError) *apiError {
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			p := join(path, k)
			if err := fn(p, val, false); err != nil {
				return err
			}
			if err := walkBody(val, p, fn); err != nil {
				return err
			}
		}
	case []any:
		for i, val := range t {
			p := fmt.Sprintf("%s[%d]", path, i)
			if err := fn(p, val, true); err != nil {
				return err
			}
			if err := walkBody(val, p, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// unindexed drops the array indexes from a path: tools[0].configs[1] is
// tools.configs.
func unindexed(path string) string {
	var b strings.Builder
	skip := false
	for _, r := range path {
		switch {
		case r == '[':
			skip = true
		case r == ']':
			skip = false
		case !skip:
			b.WriteRune(r)
		}
	}
	return b.String()
}
