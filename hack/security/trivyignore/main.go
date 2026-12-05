// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Command trivyignore checks the repository's Trivy ignore file (.trivyignore.yaml) against the release
// vulnerability policy in SECURITY.md before Trivy reads it.
//
//	trivyignore [-today YYYY-MM-DD] FILE
//
// FILE's name must end in .yaml or .yml, the only files Trivy reads as YAML. A missing FILE passes: nothing is
// ignored. Otherwise FILE must be one YAML document (or none) holding only a `vulnerabilities` list, and every entry
// must have an id, a statement (the reason), govulncheck evidence (the Go vulnerability ID, which a GO- id must equal,
// the result `not called` or `not imported`, and the date it was checked, not after today), an expired_at date that
// is after today and at most 90 days after the check, and a purls list of Go packages (pkg:golang/...) that narrows
// it to them. paths, if given, must be globs Trivy accepts. Unknown keys fail too: Trivy ignores a key it does not
// know, so a misspelt expired_at would never expire.
//
// The file is decoded with gopkg.in/yaml.v3, the decoder Trivy's own parser uses, so the dates checked here are the
// dates Trivy reads. -today sets the date the rules are checked against (UTC; for tests).
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// maxDays is how long an entry may live after the govulncheck check that justifies it.
const maxDays = 90

var (
	// Trivy reports a Go module's vulnerability under its CVE, GHSA or Go vulnerability ID.
	findingID = regexp.MustCompile(`^(CVE-[0-9]{4}-[0-9]{4,}|GHSA(-[0-9a-z]{4}){3}|GO-[0-9]{4}-[0-9]{4,})$`)
	goVulnID  = regexp.MustCompile(`^GO-[0-9]{4}-[0-9]{4,}$`)
	// govulncheck's verdicts for a vulnerability the code does not reach: its package is imported but no
	// vulnerable symbol is called, or the module is required but the package is not imported.
	results = map[string]bool{"not called": true, "not imported": true}
	// A Go package's purl as Trivy matches it: pkg:golang/, the module path, an optional version. Qualifiers,
	// subpaths and percent-escapes are refused, so every purl this accepts is one Trivy's parser (packageurl-go)
	// accepts.
	goPURL = regexp.MustCompile(`^pkg:golang/([A-Za-z0-9._~+-]+/)*[A-Za-z0-9._~+-]+(@[A-Za-z0-9._~+-]+)?$`)
)

// ignoreFile is the part of Trivy's .trivyignore.yaml the policy allows.
type ignoreFile struct {
	Vulnerabilities []entry `yaml:"vulnerabilities"`
}

// entry is one ignored vulnerability: Trivy's fields, and the govulncheck evidence Trivy does not read.
type entry struct {
	ID          string    `yaml:"id"`
	Statement   string    `yaml:"statement"`
	Govulncheck *evidence `yaml:"govulncheck"`
	ExpiredAt   time.Time `yaml:"expired_at"`
	Paths       []string  `yaml:"paths"`
	PURLs       []string  `yaml:"purls"`
}

// evidence is the govulncheck result showing the code does not reach the vulnerable symbol.
type evidence struct {
	ID      string    `yaml:"id"`
	Result  string    `yaml:"result"`
	Checked time.Time `yaml:"checked"`
}

func main() {
	today := flag.String("today", "", "check against this date (YYYY-MM-DD, UTC) instead of the current one")
	flag.Usage = func() {
		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "usage: %s [-today YYYY-MM-DD] FILE\n", filepath.Base(os.Args[0]))
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	if *today != "" {
		d, err := time.Parse(time.DateOnly, *today)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: -today: %v\n", err)
			os.Exit(2)
		}
		day = d
	}
	path := flag.Arg(0)
	n, problems, err := check(path, day)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		fmt.Printf("ok: %s does not exist; Trivy ignores no finding\n", path)
	case err != nil:
		fmt.Fprintf(os.Stderr, "error: %s: %v\n", path, err)
		os.Exit(1)
	case len(problems) > 0:
		for _, p := range problems {
			fmt.Fprintf(os.Stderr, "error: %s: %s\n", path, p)
		}
		os.Exit(1)
	default:
		fmt.Printf("ok: %s: %d ignored finding(s), each with a reason, govulncheck evidence and an expiry\n", path, n)
	}
}

// check reads the ignore file at path and returns its number of entries and every policy violation in it, checked on
// day (midnight UTC). The error is fs.ErrNotExist for a missing file, or says why the file cannot be read as the
// policy's YAML; a missing file whose name does not end in .yaml or .yml fails too.
func check(path string, day time.Time) (int, []string, error) {
	// Trivy reads any other file as the plain .trivyignore format, which has none of the fields checked here.
	if ext := filepath.Ext(path); ext != ".yaml" && ext != ".yml" {
		return 0, nil, errors.New("not a .yaml or .yml file, which is the only kind Trivy reads as YAML")
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = f.Close() }()

	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	var doc ignoreFile
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return 0, nil, fmt.Errorf("malformed: %w", err)
	}
	// Trivy reads only the first document; a second one would hold entries nobody checks.
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return 0, nil, errors.New("malformed: more than one YAML document")
	}

	var problems []string
	for i, e := range doc.Vulnerabilities {
		name := fmt.Sprintf("vulnerabilities[%d]", i)
		if e.ID != "" {
			name += " (" + e.ID + ")"
		}
		for _, p := range e.problems(day) {
			problems = append(problems, name+": "+p)
		}
	}
	return len(doc.Vulnerabilities), problems, nil
}

// problems returns every way e breaks the policy on day.
func (e entry) problems(day time.Time) []string {
	var p []string
	switch {
	case e.ID == "":
		p = append(p, "id is missing")
	case !findingID.MatchString(e.ID):
		p = append(p, fmt.Sprintf("id %q is not a CVE, GHSA or GO vulnerability ID", e.ID))
	case strings.HasPrefix(e.ID, "GO-") && e.Govulncheck != nil && e.ID != e.Govulncheck.ID:
		p = append(p, fmt.Sprintf("id %q is a Go vulnerability ID other than govulncheck.id %q", e.ID, e.Govulncheck.ID))
	}
	if strings.TrimSpace(e.Statement) == "" {
		p = append(p, "statement (the reason) is missing")
	}
	p = append(p, e.Govulncheck.problems(day)...)
	switch {
	case e.ExpiredAt.IsZero():
		p = append(p, "expired_at is missing")
	case !isDate(e.ExpiredAt):
		p = append(p, "expired_at must be a date (YYYY-MM-DD)")
	case !e.ExpiredAt.After(day):
		p = append(p, fmt.Sprintf("expired on %s", e.ExpiredAt.Format(time.DateOnly)))
	case e.Govulncheck != nil && isDate(e.Govulncheck.Checked) &&
		e.ExpiredAt.After(e.Govulncheck.Checked.AddDate(0, 0, maxDays)):
		p = append(p, fmt.Sprintf("expired_at %s is more than %d days after the govulncheck check on %s",
			e.ExpiredAt.Format(time.DateOnly), maxDays, e.Govulncheck.Checked.Format(time.DateOnly)))
	}
	// Trivy applies an entry without purls to every package, and refuses to start on a path it cannot match with.
	if len(e.PURLs) == 0 {
		p = append(p, "purls is missing: list the Go packages (pkg:golang/...) the entry applies to")
	}
	for _, s := range e.PURLs {
		if !goPURL.MatchString(s) {
			p = append(p, fmt.Sprintf("purl %q is not a Go package's: pkg:golang/<module path>[@<version>]", s))
		}
	}
	for _, s := range e.Paths {
		if !validGlob(s) {
			p = append(p, fmt.Sprintf("path %q is not a glob Trivy accepts", s))
		}
	}
	return p
}

// validGlob reports whether pattern is a non-empty glob that Trivy v0.75.0 accepts in paths: it validates each with
// doublestar v4's ValidatePattern, whose rules this follows. A backslash escapes the next byte; a character class
// ([...] or [^...] or [!...]) must be non-empty and closed; braces must balance.
func validGlob(pattern string) bool {
	if pattern == "" {
		return false
	}
	braces := 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
			if i >= len(pattern) {
				return false
			}
		case '[':
			i++
			if i < len(pattern) && (pattern[i] == '^' || pattern[i] == '!') {
				i++
			}
			if i >= len(pattern) || pattern[i] == ']' {
				return false
			}
			for ; i < len(pattern) && pattern[i] != ']'; i++ {
				if pattern[i] == '\\' {
					i++
				}
			}
			if i >= len(pattern) {
				return false
			}
		case '{':
			braces++
		case '}':
			if braces == 0 {
				return false
			}
			braces--
		}
	}
	return braces == 0
}

// problems returns every way ev fails to show, on day, that the code does not reach the vulnerability.
func (ev *evidence) problems(day time.Time) []string {
	if ev == nil {
		return []string{"govulncheck evidence is missing"}
	}
	var p []string
	if !goVulnID.MatchString(ev.ID) {
		p = append(p, fmt.Sprintf("govulncheck.id %q is not a Go vulnerability ID (GO-YYYY-NNNN)", ev.ID))
	}
	if !results[ev.Result] {
		p = append(p, fmt.Sprintf("govulncheck.result %q is not \"not called\" or \"not imported\"", ev.Result))
	}
	switch {
	case ev.Checked.IsZero():
		p = append(p, "govulncheck.checked (the date govulncheck ran) is missing")
	case !isDate(ev.Checked):
		p = append(p, "govulncheck.checked must be a date (YYYY-MM-DD)")
	case ev.Checked.After(day):
		p = append(p, fmt.Sprintf("govulncheck.checked %s is in the future", ev.Checked.Format(time.DateOnly)))
	}
	return p
}

// isDate reports whether t is a bare date as YAML decodes YYYY-MM-DD: midnight UTC.
func isDate(t time.Time) bool {
	return t.Location() == time.UTC && t.Equal(t.Truncate(24*time.Hour))
}
