// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// reconcileEnds are the debug lines with which Crossplane's managed reconciler
// ends one look at a resource. Each one is a poll, whatever it found.
var reconcileEnds = []string{
	"External resource is up to date",
	"Successfully requested update of external resource",
	"Cannot observe external resource",
	"Cannot update external resource",
	"Cannot delete external resource",
	"Cannot connect to provider",
}

// uidField finds the resource's UID in a reconciler line, which carries it as
// "uid": "<uid>" in the JSON fields that zap's console encoder writes.
var uidField = regexp.MustCompile(`"uid": ?"([^"]+)"`)

// providerLog counts the provider's polls of each resource from its --debug
// log, which the provider appends to (a provider run on the host with its
// output in a file, or `kubectl logs -f` of one in the cluster). It reads only
// what was added since its last read.
type providerLog struct {
	path string

	mu     sync.Mutex
	offset int64
	// partial is a line read without its newline yet.
	partial []byte
	polls   map[string]int // by UID
}

func newProviderLog(path string) *providerLog {
	return &providerLog{path: path, polls: map[string]int{}}
}

// pollsOf returns how many polls of the resource with that UID the log holds.
func (l *providerLog) pollsOf(uid string) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.read(); err != nil {
		return 0, err
	}
	return l.polls[uid], nil
}

// read adds the lines written since the last read. A file shorter than what
// was read is read again from its start: the provider was restarted into it.
func (l *providerLog) read() error {
	f, err := os.Open(l.path)
	if err != nil {
		return fmt.Errorf("open the provider's log: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat the provider's log: %w", err)
	}
	if info.Size() < l.offset {
		l.offset, l.partial = 0, nil
	}
	if _, err := f.Seek(l.offset, io.SeekStart); err != nil {
		return fmt.Errorf("seek the provider's log: %w", err)
	}
	added, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("read the provider's log: %w", err)
	}
	l.offset += int64(len(added))
	data := slices.Concat(l.partial, added)
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		l.partial = data
		return nil
	}
	l.partial = append([]byte(nil), data[end+1:]...)
	for line := range strings.SplitSeq(string(data[:end]), "\n") {
		l.count(line)
	}
	return nil
}

// count adds a line that ends a reconcile to its resource's polls.
func (l *providerLog) count(line string) {
	for _, end := range reconcileEnds {
		if !strings.Contains(line, end) {
			continue
		}
		if m := uidField.FindStringSubmatch(line); m != nil {
			l.polls[m[1]]++
		}
		return
	}
}

// all returns the whole log, for the scan for secrets.
func (l *providerLog) all() (string, error) {
	b, err := os.ReadFile(l.path)
	if err != nil {
		return "", fmt.Errorf("read the provider's log: %w", err)
	}
	return string(b), nil
}
