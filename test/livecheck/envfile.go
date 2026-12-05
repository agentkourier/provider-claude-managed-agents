// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
)

// envName is what a variable's name in an env file may be.
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// readEnvFile reads the env file at path; a file that is not there holds no
// variables. Its errors name the path and a line's number, never the line.
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the path is the owner's own --env-file
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	vars, err := parseEnvFile(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return vars, nil
}

// parseEnvFile parses an env file. It runs nothing and expands nothing: each
// line (after a leading UTF-8 byte order mark) is blank, a comment (its first non-blank character is #), or
// NAME=value, optionally after "export ". A value is taken as written: either
// unquoted, with no blank in it, or wholly in matching single or double quotes,
// which are removed and may hold anything but that quote. A name set twice
// takes its last value. Any other line is refused by its number alone: the
// line may hold a secret.
func parseEnvFile(r io.Reader) (map[string]string, error) {
	vars := map[string]string{}
	s := bufio.NewScanner(r)
	n := 0
	for s.Scan() {
		n++
		text := s.Text()
		if n == 1 {
			// An editor may start the file with a UTF-8 byte order mark.
			text = strings.TrimPrefix(text, "\ufeff")
		}
		line := strings.TrimSpace(strings.TrimSuffix(text, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok || !envName.MatchString(name) {
			return nil, fmt.Errorf("line %d: want NAME=value", n)
		}
		v, ok := envValue(value)
		if !ok {
			return nil, fmt.Errorf("line %d: want a value with no blank in it, or one wholly in single or double quotes", n)
		}
		vars[name] = v
	}
	if err := s.Err(); err != nil {
		return nil, fmt.Errorf("after line %d: %w", n, err)
	}
	return vars, nil
}

// envValue unquotes an env file's value, and reports whether it is well formed.
func envValue(v string) (string, bool) {
	if v == "" {
		return "", true
	}
	if q := v[0]; q == '"' || q == '\'' {
		inner := v[1:]
		if len(inner) == 0 || inner[len(inner)-1] != q {
			return "", false
		}
		inner = inner[:len(inner)-1]
		return inner, !strings.ContainsRune(inner, rune(q))
	}
	return v, !strings.ContainsAny(v, " \t\"'")
}

// vars are the variables a run reads: its environment's, and where the
// environment does not set one, its env file's. A variable set in the
// environment wins even when empty.
type vars struct {
	lookup func(string) (string, bool)
	file   map[string]string
	// path is the env file's, as given.
	path string
}

// get returns the variable's value, or "" when neither sets it.
func (v vars) get(name string) string {
	if val, ok := v.lookup(name); ok {
		return val
	}
	return v.file[name]
}

// source names where the variable's value comes from: "the environment",
// the env file's path, or "" when neither sets it.
func (v vars) source(name string) string {
	if _, ok := v.lookup(name); ok {
		return "the environment"
	}
	if _, ok := v.file[name]; ok {
		return v.path
	}
	return ""
}
