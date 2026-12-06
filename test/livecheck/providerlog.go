// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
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

// scanChunk is how much of the log the scan for secrets reads at a time.
const scanChunk = 1 << 20

// find returns the names of the needles the whole log holds, sorted, reading
// it a chunk at a time rather than whole: a provider's --debug log can be
// large.
func (l *providerLog) find(needles map[string]string) ([]string, error) {
	f, err := os.Open(l.path)
	if err != nil {
		return nil, fmt.Errorf("read the provider's log: %w", err)
	}
	defer func() { _ = f.Close() }()
	found, err := findIn(f, scanChunk, needles)
	if err != nil {
		return nil, fmt.Errorf("read the provider's log: %w", err)
	}
	return found, nil
}

// findIn returns the names of the needles r holds, sorted. It reads chunk
// bytes at a time and carries the last bytes of each read, one fewer than the
// longest needle, into the next, so that a needle split across two reads is
// found too.
func findIn(r io.Reader, chunk int, needles map[string]string) ([]string, error) {
	longest := 0
	for _, v := range needles {
		longest = max(longest, len(v))
	}
	if longest == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	window := make([]byte, 0, chunk+longest)
	read := make([]byte, chunk)
	for {
		n, err := r.Read(read)
		window = append(window, read[:n]...)
		for name, v := range needles {
			if v != "" && !seen[name] && bytes.Contains(window, []byte(v)) {
				seen[name] = true
			}
		}
		if keep := longest - 1; len(window) > keep {
			window = append(window[:0], window[len(window)-keep:]...)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}
