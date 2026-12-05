// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package fakeapi

import (
	"fmt"
	"slices"
	"strings"
)

// Set and Unset are the only values the request log records for a sensitive
// body field.
const (
	Set   = "<set>"
	Unset = "<unset>"
)

// Request is one request's log record. It holds no header and no body value:
// a sensitive body field shows only whether it carried a value.
type Request struct {
	Method string
	Path   string
	Kind   Kind
	// ID is the object the request named, or the one a create made.
	ID string
	// Name is the body's name or display_name, if it has one.
	Name string
	// Unexpected is true for a request no route serves.
	Unexpected bool
	// Status is the response's status code; 0 for a create the client
	// abandoned while it was held (Dropped).
	Status int
	// Dropped is true for a held create whose client went away before it
	// was let through: nothing was created.
	Dropped bool
	// Fields maps each write-only or sensitive body field sent, by path
	// (for example "auth.token"), to Set or Unset.
	Fields map[string]string
	// Files lists a skill upload's file paths.
	Files []string
}

// String formats the record for a log line.
func (r Request) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s -> %d", r.Method, r.Path, r.Status)
	if r.Dropped {
		b.WriteString(" (dropped)")
	}
	if r.Unexpected {
		b.WriteString(" (unexpected)")
	}
	if r.ID != "" {
		fmt.Fprintf(&b, " id=%s", r.ID)
	}
	if r.Name != "" {
		fmt.Fprintf(&b, " name=%q", r.Name)
	}
	keys := make([]string, 0, len(r.Fields))
	for k := range r.Fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, " %s=%s", k, r.Fields[k])
	}
	if len(r.Files) > 0 {
		fmt.Fprintf(&b, " files=%s", strings.Join(r.Files, ","))
	}
	return b.String()
}

// sensitiveFields walks a request body and reports each write-only or
// sensitive field it holds as Set or Unset.
func sensitiveFields(in map[string]any) map[string]string {
	out := map[string]string{}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch t := v.(type) {
		case map[string]any:
			for k, val := range t {
				p := join(path, k)
				if writeOnlyKeys[k] || sensitiveKeys[k] {
					out[p] = Unset
					if s, ok := val.(string); ok && s != "" {
						out[p] = Set
					}
					continue
				}
				walk(val, p)
			}
		case []any:
			for i, val := range t {
				walk(val, fmt.Sprintf("%s[%d]", path, i))
			}
		}
	}
	walk(in, "")
	if len(out) == 0 {
		return nil
	}
	return out
}
