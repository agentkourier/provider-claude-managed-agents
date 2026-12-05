// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

// status is a check's result.
type status string

// The results a check can have.
const (
	// statusPass: the check held.
	statusPass status = "pass"
	// statusFail: the check did not hold, or could not run to its end.
	statusFail status = "fail"
	// statusLoop: the resource did not settle: the provider kept writing.
	statusLoop status = "loop"
	// statusSkip: an earlier step of the same kind failed, so this one did not run.
	statusSkip status = "skip"
)

// loopError is a check's error when the provider kept writing an object it
// should have left alone.
type loopError struct{ msg string }

func (e *loopError) Error() string { return e.msg }

// result is one check's outcome.
type result struct {
	name   string
	status status
	took   time.Duration
	detail string
}

// fact is something the run observed about the real API: a shape the fake
// API only guessed, a refusal's message, the key's scope.
type fact struct{ name, value string }

// report collects the results and facts of the checks that run at once, and
// prints each result as it comes.
type report struct {
	mu      sync.Mutex
	out     io.Writer
	results []result
	facts   []fact
}

func newReport(out io.Writer) *report { return &report{out: out} }

// logf prints a line of what a check is doing, under its name.
func (r *report) logf(check, format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, _ = fmt.Fprintf(r.out, "     %-36s "+format+"\n", append([]any{check}, args...)...)
}

// record adds the check's result: pass for a nil error, loop for a loopError,
// fail for any other.
func (r *report) record(check string, start time.Time, err error) {
	res := result{name: check, status: statusPass, took: time.Since(start)}
	var le *loopError
	switch {
	case errors.As(err, &le):
		res.status, res.detail = statusLoop, err.Error()
	case err != nil:
		res.status, res.detail = statusFail, err.Error()
	}
	r.add(res)
}

// skipped records a check that did not run, and why.
func (r *report) skipped(check, why string) {
	r.add(result{name: check, status: statusSkip, detail: why})
}

func (r *report) add(res result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.results = append(r.results, res)
	line := fmt.Sprintf("%-4s %-36s %6.1fs", res.status, res.name, res.took.Seconds())
	if res.detail != "" {
		line += "  " + res.detail
	}
	_, _ = fmt.Fprintln(r.out, line)
}

// note records a fact.
func (r *report) note(name, format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.facts = append(r.facts, fact{name, fmt.Sprintf(format, args...)})
}

// failed reports whether any check failed or looped.
func (r *report) failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, res := range r.results {
		if res.status == statusFail || res.status == statusLoop {
			return true
		}
	}
	return false
}

// summary prints every result by name, a count of each status, and the facts.
func (r *report) summary() {
	r.mu.Lock()
	defer r.mu.Unlock()
	results := append([]result(nil), r.results...)
	sort.SliceStable(results, func(i, j int) bool { return results[i].name < results[j].name })
	counts := map[status]int{}
	var b strings.Builder
	b.WriteString("\nSummary\n")
	for _, res := range results {
		counts[res.status]++
		fmt.Fprintf(&b, "  %-4s %s", res.status, res.name)
		if res.detail != "" && res.status != statusPass {
			fmt.Fprintf(&b, ": %s", res.detail)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "  %d pass, %d fail, %d loop, %d skip\n", counts[statusPass], counts[statusFail], counts[statusLoop],
		counts[statusSkip])
	if len(r.facts) > 0 {
		facts := append([]fact(nil), r.facts...)
		sort.SliceStable(facts, func(i, j int) bool { return facts[i].name < facts[j].name })
		b.WriteString("\nObserved\n")
		for _, f := range facts {
			fmt.Fprintf(&b, "  %s: %s\n", f.name, f.value)
		}
	}
	_, _ = io.WriteString(r.out, b.String())
}
