// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package fakeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Seed stores an object made outside the provider, as the console would, and
// returns its ID. parent is the vault, for a credential. It is not counted as
// a write.
func (s *Server) Seed(k Kind, parent string, fields map[string]any) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k == Skills {
		return "", invalid("seed a skill with SeedSkill")
	}
	obj, err := s.newObject(route{kind: k, parent: parent}, deepCopy(fields))
	if err != nil {
		return "", err
	}
	return obj["id"].(string), nil
}

// SeedSkill stores a skill made outside the provider from files (path to
// content) and returns its ID.
func (s *Server) SeedSkill(files map[string]string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	obj, err := s.newSkill(toFiles(files), nil)
	if err != nil {
		return "", err
	}
	return obj["id"].(string), nil
}

func toFiles(files map[string]string) []skillFile {
	out := make([]skillFile, 0, len(files))
	for p, c := range files {
		out = append(out, skillFile{path: p, content: c})
	}
	slices.SortFunc(out, func(a, b skillFile) int { return strings.Compare(a.path, b.path) })
	return out
}

// Edit changes an object outside the provider, as an edit in the console
// would: fields are applied as an update's body. It is not counted as a
// write. For a skill use PublishSkillVersion.
func (s *Server) Edit(id string, fields map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objs[id]
	if o == nil || o.deleted {
		return ErrNotFound
	}
	if o.kind == Skills {
		return invalid("edit a skill with PublishSkillVersion")
	}
	if err := applyBody(o, deepCopy(fields), false); err != nil {
		return err
	}
	fillDefaults(o)
	s.touch(o)
	return nil
}

// PublishSkillVersion publishes files as a new version of a skill outside
// the provider. It is not counted as a write.
func (s *Server) PublishSkillVersion(id string, files map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objs[id]
	if o == nil || o.deleted || o.kind != Skills {
		return ErrNotFound
	}
	_, err := s.addVersion(o, toFiles(files))
	return err
}

// Archive archives an object outside the provider. It is not counted as a
// write.
func (s *Server) Archive(id string) error {
	s.mu.Lock()
	o := s.objs[id]
	s.mu.Unlock()
	if o == nil {
		return ErrNotFound
	}
	_, err := s.archive(route{kind: o.kind, parent: o.parent, id: id})
	return err
}

// Get returns a copy of an object as GET returns it; false once deleted or
// for an unknown ID. An archived object is still returned.
func (s *Server) Get(id string) (map[string]any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objs[id]
	if o == nil || o.deleted {
		return nil, false
	}
	return deepCopy(o.data), true
}

// Archived reports whether the object has been archived.
func (s *Server) Archived(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objs[id]
	return o != nil && o.data["archived_at"] != nil
}

// Deleted reports whether the object has been deleted.
func (s *Server) Deleted(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objs[id]
	return o != nil && o.deleted
}

// Objects returns copies of the kind's objects that are not deleted,
// archived ones included.
func (s *Server) Objects(k Kind) []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, o := range s.objs {
		if o.kind == k && !o.deleted {
			out = append(out, deepCopy(o.data))
		}
	}
	return out
}

// SkillFiles returns the files (path to content) of a skill's latest
// version.
func (s *Server) SkillFiles(id string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objs[id]
	if o == nil || o.kind != Skills {
		return nil
	}
	out := map[string]string{}
	for _, f := range o.versions[len(o.versions)-1].files {
		out[f.path] = f.content
	}
	return out
}

// SkillVersions returns how many versions a skill has.
func (s *Server) SkillVersions(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o := s.objs[id]; o != nil {
		return len(o.versions)
	}
	return 0
}

// WriteOnlyEquals reports whether the write-only field at path (for example
// "auth.token") last sent for the object equals want. The value itself never
// leaves the fake.
func (s *Server) WriteOnlyEquals(id, path, want string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.objs[id]
	if o == nil {
		return false
	}
	got, ok := o.writeOnly[path]
	return ok && got == want
}

// Writes returns how many requests other than GETs the kind has had,
// dropped creates included.
func (s *Server) Writes(k Kind) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes[k]
}

// ObjectWrites returns how many requests other than GETs named the object,
// its create included.
func (s *Server) ObjectWrites(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objWrites[id]
}

// ObjectReads returns how many GETs named the object.
func (s *Server) ObjectReads(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objReads[id]
}

// Requests returns the request log so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

// RefusalPrefix starts the message of every request Refuse refuses.
const RefusalPrefix = "fake-refusal:"

// Refuse answers every create or update whose JSON body has a name or
// display_name of name, and every update of an object named name, with a 400
// whose message is RefusalPrefix and then the whole request body, write-only
// values included, as an API that echoes what it was sent would. Nothing is
// stored. It holds until the returned undo is called.
func (s *Server) Refuse(name string) (undo func()) {
	s.mu.Lock()
	s.refused[name] = true
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.refused, name)
		s.mu.Unlock()
	}
}

// isRefused reports whether a write to rt with body in is to be refused.
func (s *Server) isRefused(rt route, in map[string]any) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var stored map[string]any
	if o := s.objs[rt.id]; o != nil {
		stored = o.data
	}
	for _, m := range []map[string]any{in, stored} {
		for _, k := range []string{"name", "display_name"} {
			if n, ok := m[k].(string); ok && s.refused[n] {
				return true
			}
		}
	}
	return false
}

// Hold holds the next create of a kind; see Server.HoldCreates.
type Hold struct {
	afterCommit bool
	arrived     chan struct{}
	arriveOnce  sync.Once
	release     chan struct{}
	releaseOnce sync.Once
}

// HoldCreates holds the next create of kind k until Release is called, so a
// test can act while the create is in flight. With afterCommit false the
// create waits before the object exists, and a client that goes away while
// it waits creates nothing. With afterCommit true the object is created
// first and only the response waits: a client that goes away has created an
// object without learning its ID.
func (s *Server) HoldCreates(k Kind, afterCommit bool) *Hold {
	h := &Hold{afterCommit: afterCommit, arrived: make(chan struct{}), release: make(chan struct{})}
	s.mu.Lock()
	s.holds[k] = h
	s.mu.Unlock()
	return h
}

// Arrived is closed when the held create arrives.
func (h *Hold) Arrived() <-chan struct{} { return h.arrived }

// Release lets the held create through. It is safe to call more than once.
func (h *Hold) Release() { h.releaseOnce.Do(func() { close(h.release) }) }

func (h *Hold) arrive() { h.arriveOnce.Do(func() { close(h.arrived) }) }

// wait blocks until Release or until ctx, the request's, ends; it reports
// whether the create was let through.
func (h *Hold) wait(ctx context.Context) bool {
	select {
	case <-h.release:
		return true
	case <-ctx.Done():
		return false
	}
}

// takeHold removes and returns the hold on kind k, if any.
func (s *Server) takeHold(k Kind) *Hold {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.holds[k]
	delete(s.holds, k)
	return h
}

// serveControl serves the controls over HTTP:
//
//	POST /_fake/archive/{id}   archive an object
//	POST /_fake/edit/{id}      apply a JSON object to it, as a console edit
//	GET  /_fake/writes         writes per kind
//	GET  /_fake/requests       the request log
func (s *Server) serveControl(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/_fake/"), "/"), "/")
	var err error
	switch {
	case r.Method == http.MethodPost && len(parts) == 2 && parts[0] == "archive":
		err = s.Archive(parts[1])
	case r.Method == http.MethodPost && len(parts) == 2 && parts[0] == "edit":
		var in map[string]any
		if err = json.NewDecoder(r.Body).Decode(&in); err == nil {
			err = s.Edit(parts[1], in)
		}
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "writes":
		out := map[Kind]int{}
		for _, k := range Kinds {
			out[k] = s.Writes(k)
		}
		writeJSON(w, http.StatusOK, out)
		return
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "requests":
		writeJSON(w, http.StatusOK, s.Requests())
		return
	default:
		s.unexpected(w, r)
		return
	}
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			err = notFound("object")
		}
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
