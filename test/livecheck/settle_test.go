// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// scripted is an observer whose observations change, by their index, as
// change says.
func scripted(change func(i int, o *observation)) observer {
	var mu sync.Mutex
	i := 0
	return func(context.Context) (observation, error) {
		mu.Lock()
		defer mu.Unlock()
		o := observation{exists: true, ready: "True", synced: "True", externalName: "id", api: "v1", polls: -1}
		change(i, &o)
		i++
		return o, nil
	}
}

var fast = timing{poll: 20 * time.Millisecond, tick: 2 * time.Millisecond}

// settled passes a quiet resource, calls one the provider keeps writing a
// loop, and fails one that was Synced=False on the way or, with a provider
// log, polled fewer than three times.
func TestSettled(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(i int, o *observation)
		loop   bool
		want   string
	}{
		{name: "quiet", change: func(int, *observation) {}},
		{name: "quiet with three polls in the log", change: func(i int, o *observation) { o.polls = i }},
		{name: "an update", loop: true, want: "1 updates", change: func(i int, o *observation) {
			if i > 3 {
				o.updates = 1
			}
		}},
		{name: "the API object moves", loop: true, want: `went from "v1" to "v2"`, change: func(i int, o *observation) {
			if i > 3 {
				o.api = "v2"
			}
		}},
		{name: "Synced=False on the way", want: "Synced=False while settling: refused", change: func(i int, o *observation) {
			if i == 3 {
				o.synced, o.syncedMessage = "False", "refused"
			}
		}},
		{name: "too few polls in the log", want: envProviderLog, change: func(_ int, o *observation) { o.polls = 1 }},
		{name: "not ready to start", want: "before settling", change: func(_ int, o *observation) { o.ready = "False" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := settled(context.Background(), fast, scripted(tc.change))
			var le *loopError
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("settled = %v, want nil", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("settled = %v, want an error with %q", err, tc.want)
			case tc.want != "" && errors.As(err, &le) != tc.loop:
				t.Fatalf("settled = %v (%T), loop %v, want loop %v", err, err, errors.As(err, &le), tc.loop)
			}
		})
	}
}

// onePoll waits for one more poll in the log, or a poll and a half without one.
func TestOnePoll(t *testing.T) {
	if err := onePoll(context.Background(), fast, scripted(func(i int, o *observation) { o.polls = i / 3 })); err != nil {
		t.Errorf("with a log: %v", err)
	}
	start := time.Now()
	if err := onePoll(context.Background(), fast, scripted(func(int, *observation) {})); err != nil {
		t.Errorf("without a log: %v", err)
	}
	if waited := time.Since(start); waited < fast.poll {
		t.Errorf("without a log it waited %s, want at least a poll (%s)", waited, fast.poll)
	}
}

// The provider log counts the reconciles of each resource by UID, across
// reads, a line written in two parts, and a restart that truncates the file.
func TestProviderLogCountsPolls(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provider.log")
	const a, b = "aaaa-1111", "bbbb-2222"
	line := func(msg, uid string) string {
		return "2026-12-05T00:00:00Z\tDEBUG\tprovider-claude-managed-agents\t" + msg +
			"\t{\"controller\": \"managed/agent\", \"request\": {\"name\":\"x\",\"namespace\":\"y\"}, \"uid\": \"" + uid + "\"}\n"
	}
	write := func(s string, appendTo bool) {
		t.Helper()
		flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if appendTo {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		f, err := os.OpenFile(path, flags, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
	l := newProviderLog(path)
	polls := func(uid string) int {
		t.Helper()
		n, err := l.pollsOf(uid)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	write(line("Reconciling", a)+line("External resource is up to date", a)+line("Cannot observe external resource", b), false)
	if polls(a) != 1 || polls(b) != 1 {
		t.Fatalf("polls = %d, %d; want 1, 1", polls(a), polls(b))
	}
	whole := line("Successfully requested update of external resource", a)
	write(whole[:20], true)
	if polls(a) != 1 {
		t.Fatalf("a part of a line was counted")
	}
	write(whole[20:], true)
	if polls(a) != 2 {
		t.Fatalf("polls(a) = %d after the line's end, want 2", polls(a))
	}
	write(line("External resource is up to date", b), false)
	if polls(b) != 2 {
		t.Fatalf("polls(b) = %d after a restart into the file, want 2", polls(b))
	}
}

// The log's scan for secrets reads a chunk at a time and still finds a needle
// split across two reads, or across several when the chunk is shorter than
// the needle.
func TestFindIn(t *testing.T) {
	const text = "a line\nfake-token-7777-7777 in a line\nthe end"
	needles := map[string]string{"the token": "fake-token-7777-7777", "the end": "the end", "absent": "not-there", "empty": ""}
	for _, chunk := range []int{1, 3, 8, 15, len(text), 4096} {
		got, err := findIn(strings.NewReader(text), chunk, needles)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(got) != "[the end the token]" {
			t.Errorf("chunk %d: found %v, want [the end the token]", chunk, got)
		}
	}
	if got, err := findIn(strings.NewReader(text), 8, map[string]string{"empty": ""}); err != nil || got != nil {
		t.Errorf("no needles: %v, %v", got, err)
	}
}

// The run's scan finds a value in the provider's log, and names it.
func TestNoSecretLeaksScansTheLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "provider.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 3*scanChunk/2)+"fake-token-8888-8888\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &livecheck{kube: newFakeKube(t), log: newProviderLog(path), rep: newReport(io.Discard), ns: "livecheck-88888888",
		values: map[string]string{keyToken: "fake-token-8888-8888"}}
	err := l.noSecretLeaks(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the value "+keyToken+" in the provider's log") {
		t.Errorf("noSecretLeaks = %v, want it to name the token in the log", err)
	}
}

// A change the API cannot take passes only when it is refused with no write;
// an update, a write after the refusal, no refusal at all, or a loop fails.
func TestRefusedWithoutWrite(t *testing.T) {
	refuse := func(i int, o *observation) {
		if i >= 1 {
			o.synced, o.syncedMessage = "False", "Networking is required"
		}
	}
	for _, tc := range []struct {
		name   string
		change func(i int, o *observation)
		loop   bool
		want   string
	}{
		{name: "refused, no write", change: refuse},
		{name: "refused for another cause", want: `does not name "networking"`, change: func(i int, o *observation) {
			if i >= 1 {
				o.synced, o.syncedMessage = "False", "cannot connect to the provider"
			}
		}},
		{name: "refused, then written", want: "want no write", change: func(i int, o *observation) {
			refuse(i, o)
			if i >= 3 {
				o.api = "v2"
			}
		}},
		{name: "an update that settles", want: "1 update(s), the API then holding networking <held>",
			change: func(i int, o *observation) {
				if i >= 1 {
					o.updates = 1
				}
			}},
		{name: "no refusal, no update", want: "no refusal and no update", change: func(int, *observation) {}},
		{name: "a loop", loop: true, change: func(i int, o *observation) { o.updates = i }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &livecheck{rep: newReport(io.Discard), t: fast}
			obs := scripted(tc.change)
			o0, _ := obs(context.Background())
			err := l.refusedWithoutWrite(context.Background(), "what", "networking", obs, o0,
				func(context.Context) (string, error) { return "<held>", nil })
			var le *loopError
			switch {
			case tc.want == "" && !tc.loop && err != nil:
				t.Fatalf("= %v, want nil", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("= %v, want an error with %q", err, tc.want)
			case errors.As(err, &le) != tc.loop:
				t.Fatalf("= %v (%T), loop %v, want loop %v", err, err, errors.As(err, &le), tc.loop)
			}
		})
	}
}
