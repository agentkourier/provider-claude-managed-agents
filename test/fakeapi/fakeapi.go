// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Package fakeapi is a stateful stand-in for the Claude Managed Agents
// endpoints the provider calls: agents, environments, vaults, vault
// credentials, skills, memory stores and memories, and the lists of them the
// livecheck's cleanup reads (test/livecheck). It keeps every object in memory,
// answers with the fields the API computes, never returns a write-only value,
// and counts and logs every request. The request log records each sensitive
// body field as <set> or <unset>, never its value.
//
// Tests drive it through its Go API (Seed, Edit, Archive, HoldCreates, ...);
// the same controls are served over HTTP under /_fake/ for a fake run on its
// own (see cmd/fakeapi).
package fakeapi

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Kind is a kind of Managed Agents object, named as its collection is in the
// API's paths.
type Kind string

// The kinds the fake serves.
const (
	Agents       Kind = "agents"
	Environments Kind = "environments"
	Vaults       Kind = "vaults"
	Credentials  Kind = "credentials"
	Skills       Kind = "skills"
	MemoryStores Kind = "memory_stores"
	Memories     Kind = "memories"
)

// Kinds lists every kind the fake serves.
var Kinds = []Kind{Agents, Environments, Vaults, Credentials, Skills, MemoryStores, Memories}

// idPrefix is each kind's ID prefix.
var idPrefix = map[Kind]string{
	Agents: "agent", Environments: "env", Vaults: "vlt", Credentials: "vcrd", Skills: "skill", MemoryStores: "memstore",
	Memories: "mem",
}

// typeName is each kind's `type` field.
//
//nolint:gosec // G101 reads "credential" in a type name as a hard-coded credential
var typeName = map[Kind]string{
	Agents: "agent", Environments: "environment", Vaults: "vault", Credentials: "vault_credential", Skills: "skill",
	MemoryStores: "memory_store", Memories: "memory",
}

// ErrNotFound is returned by the controls for an ID the fake does not hold.
var ErrNotFound = errors.New("fakeapi: no such object")

// object is one stored object.
type object struct {
	kind   Kind
	parent string         // the vault, for a credential
	data   map[string]any // what GET returns
	// writeOnly holds the write-only values last sent, by field path (for
	// example "auth.token"). They are never returned or logged.
	writeOnly map[string]string
	// versions holds a skill's published file sets, oldest first.
	versions []skillVersion
	deleted  bool
}

// Server is the fake API. Its zero value is not usable; call New.
type Server struct {
	mu        sync.Mutex
	seq       int
	objs      map[string]*object
	writes    map[Kind]int
	objWrites map[string]int
	objReads  map[string]int
	log       []Request
	holds     map[Kind]*Hold
	refused   map[string]bool

	onRequest    func(Request)
	onUnexpected func(method, path string)
	// pageSize is how many objects a list's page holds when its request sets
	// no limit; 0 for all.
	pageSize int
}

// Option configures a Server.
type Option func(*Server)

// WithRequestHook calls fn with each request's log record, after it is
// served. fn must not call the Server.
func WithRequestHook(fn func(Request)) Option { return func(s *Server) { s.onRequest = fn } }

// WithUnexpectedHook calls fn for a request no route serves (answered 404).
// Tests use it to fail on a call they did not expect.
func WithUnexpectedHook(fn func(method, path string)) Option {
	return func(s *Server) { s.onUnexpected = fn }
}

// WithPageSize makes a list without a limit answer n objects a page, so a
// client has to follow next_page. The default is one page with every object.
func WithPageSize(n int) Option { return func(s *Server) { s.pageSize = n } }

// New returns an empty fake API.
func New(opts ...Option) *Server {
	s := &Server{
		objs:      map[string]*object{},
		writes:    map[Kind]int{},
		objWrites: map[string]int{},
		objReads:  map[string]int{},
		holds:     map[Kind]*Hold{},
		refused:   map[string]bool{},
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

func (s *Server) timestamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func (s *Server) newID(k Kind) string {
	s.seq++
	return fmt.Sprintf("%s_fake%d", idPrefix[k], s.seq)
}

func (s *Server) newMemoryVersionID() string {
	s.seq++
	return fmt.Sprintf("memver_fake%d", s.seq)
}

// apiError is a response in the API's error shape.
type apiError struct {
	code int
	typ  string
	msg  string
}

func (e *apiError) Error() string { return e.msg }

func notFound(what string) *apiError {
	return &apiError{http.StatusNotFound, "not_found_error", what + " not found"}
}

func invalid(format string, a ...any) *apiError {
	return &apiError{http.StatusBadRequest, "invalid_request_error", fmt.Sprintf(format, a...)}
}

// route is a parsed API path.
type route struct {
	kind   Kind
	parent string // vault ID, for credentials
	id     string // empty for the collection
	sub    string // "archive" or "versions", if any
}

// parse splits an API path into a route; ok is false for a path no kind has.
func parse(path string) (route, bool) {
	p := strings.Split(strings.Trim(path, "/"), "/")
	if len(p) < 2 || p[0] != "v1" {
		return route{}, false
	}
	p = p[1:]
	var r route
	switch {
	case p[0] == "vaults" && len(p) >= 3 && p[2] == "credentials":
		r.kind, r.parent, p = Credentials, p[1], p[2:]
	case p[0] == "memory_stores" && len(p) >= 3 && p[2] == "memories":
		r.kind, r.parent, p = Memories, p[1], p[2:]
	default:
		r.kind = Kind(p[0])
	}
	if _, ok := idPrefix[r.kind]; !ok {
		return route{}, false
	}
	switch len(p) {
	case 1:
	case 2:
		r.id = p[1]
	case 3:
		r.id, r.sub = p[1], p[2]
	default:
		return route{}, false
	}
	return r, true
}

// ServeHTTP serves the API and, under /_fake/, the controls.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/_fake/") {
		s.serveControl(w, r)
		return
	}
	rt, ok := parse(r.URL.Path)
	if !ok {
		s.unexpected(w, r)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, invalid("cannot read the body"))
		return
	}
	rec := Request{Method: r.Method, Path: r.URL.Path, Kind: rt.kind, ID: rt.id}

	var in map[string]any
	var files []skillFile
	var displayName *string
	if rt.kind == Skills && r.Method == http.MethodPost {
		files, displayName, err = readSkillUpload(r.Header.Get("Content-Type"), body)
		if err != nil {
			s.finish(w, &rec, nil, invalid("%v", err))
			return
		}
		rec.Files = filePaths(files)
	} else if len(body) > 0 {
		if err := json.Unmarshal(body, &in); err != nil {
			s.finish(w, &rec, nil, invalid("body is not a JSON object"))
			return
		}
		rec.Fields = sensitiveFields(in)
	}
	rec.Name = bodyName(in, displayName)

	if r.Method == http.MethodPost && rt.sub == "" && s.isRefused(rt, in) {
		s.finish(w, &rec, nil, invalid("%s the request was %s", RefusalPrefix, body))
		return
	}
	if r.Method == http.MethodPost && rt.sub == "" && rt.kind != Skills {
		if err := validate(rt.kind, in, rt.id == ""); err != nil {
			s.finish(w, &rec, nil, err)
			return
		}
	}
	if r.Method == http.MethodPost && rt.id == "" {
		s.create(w, r, &rec, rt, in, files, displayName)
		return
	}
	var resp map[string]any
	switch {
	case rt.id == "" && r.Method == http.MethodGet && rt.sub == "":
		resp, err = s.list(rt, r.URL.Query())
	case rt.id == "":
		s.unexpected(w, r)
		return
	case r.Method == http.MethodGet && rt.sub == "":
		resp, err = s.read(rt)
	case r.Method == http.MethodPost && rt.sub == "" && rt.kind != Skills:
		resp, err = s.update(rt, in)
	case r.Method == http.MethodPost && rt.sub == "archive":
		resp, err = s.archive(rt)
	case r.Method == http.MethodPost && rt.sub == "versions" && rt.kind == Skills:
		resp, err = s.publish(rt.id, files)
	case r.Method == http.MethodDelete && rt.sub == "":
		resp, err = s.remove(rt)
	default:
		s.unexpected(w, r)
		return
	}
	s.finish(w, &rec, resp, err)
}

// unexpected answers a request no route serves with a 404, after logging it
// as any other request is logged and calling the unexpected hook.
func (s *Server) unexpected(w http.ResponseWriter, r *http.Request) {
	if s.onUnexpected != nil {
		s.onUnexpected(r.Method, r.URL.Path)
	}
	rec := Request{Method: r.Method, Path: r.URL.Path, Unexpected: true}
	s.finish(w, &rec, nil, &apiError{http.StatusNotFound, "not_found_error", "no route for " + r.Method + " " + r.URL.Path})
}

// bodyName is a create or update body's name or display_name, for the log.
func bodyName(in map[string]any, displayName *string) string {
	for _, k := range []string{"name", "display_name"} {
		if n, ok := in[k].(string); ok {
			return n
		}
	}
	if displayName != nil {
		return *displayName
	}
	return ""
}

// finish records rec, counts a write, and writes the response: resp, or the
// error err.
func (s *Server) finish(w http.ResponseWriter, rec *Request, resp map[string]any, err error) {
	if apiErr := (*apiError)(nil); errors.As(err, &apiErr) {
		rec.Status = apiErr.code
	} else if err != nil {
		rec.Status = http.StatusInternalServerError
	} else {
		rec.Status = http.StatusOK
	}
	s.mu.Lock()
	if rec.ID != "" {
		if rec.Method == http.MethodGet {
			s.objReads[rec.ID]++
		} else {
			s.objWrites[rec.ID]++
		}
	}
	if rec.Method != http.MethodGet {
		s.writes[rec.Kind]++
	}
	s.log = append(s.log, *rec)
	s.mu.Unlock()
	if s.onRequest != nil {
		s.onRequest(*rec)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("request-id", "req_fake")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	apiErr := &apiError{}
	if !errors.As(err, &apiErr) {
		apiErr = &apiError{http.StatusInternalServerError, "api_error", err.Error()}
	}
	writeJSON(w, apiErr.code, map[string]any{
		"type":       "error",
		"error":      map[string]any{"type": apiErr.typ, "message": apiErr.msg},
		"request_id": "req_fake",
	})
}

// lookup returns the live object rt names, checking its kind and vault.
// Callers hold s.mu.
func (s *Server) lookup(rt route) (*object, *apiError) {
	o := s.objs[rt.id]
	if o == nil || o.deleted || o.kind != rt.kind || o.parent != rt.parent {
		return nil, notFound(typeName[rt.kind])
	}
	return o, nil
}

// create stores a new object from the request body, after any hold on the
// kind lets it through.
func (s *Server) create(w http.ResponseWriter, r *http.Request, rec *Request, rt route, in map[string]any,
	files []skillFile, displayName *string) {
	h := s.takeHold(rt.kind)
	if h != nil && !h.afterCommit {
		// Held before the object exists: a client that goes away while it
		// waits leaves nothing behind, as a request the API never finished
		// reading would.
		h.arrive()
		if !h.wait(r.Context()) {
			rec.Status = 0
			rec.Dropped = true
			s.mu.Lock()
			s.writes[rt.kind]++
			s.log = append(s.log, *rec)
			s.mu.Unlock()
			return
		}
	}
	s.mu.Lock()
	var obj map[string]any
	var err error
	if rt.kind == Skills {
		obj, err = s.newSkill(files, displayName)
	} else {
		obj, err = s.newObject(rt, in)
	}
	s.mu.Unlock()
	if err == nil {
		rec.ID, _ = obj["id"].(string)
	}
	if h != nil && h.afterCommit {
		// Held after the object exists: the client that goes away has
		// created it without learning its ID.
		h.arrive()
		h.wait(r.Context())
	}
	s.finish(w, rec, obj, err)
}

// newObject stores a new non-skill object. Callers hold s.mu.
func (s *Server) newObject(rt route, in map[string]any) (map[string]any, error) {
	switch rt.kind {
	case Credentials:
		if v := s.objs[rt.parent]; v == nil || v.deleted || v.kind != Vaults {
			return nil, notFound("vault")
		}
		if err := s.mcpServerURLTaken(rt.parent, in); err != nil {
			return nil, err
		}
	case Memories:
		if ms := s.objs[rt.parent]; ms == nil || ms.deleted || ms.kind != MemoryStores {
			return nil, notFound("memory_store")
		}
	}
	id := s.newID(rt.kind)
	o := &object{kind: rt.kind, parent: rt.parent, data: map[string]any{}, writeOnly: map[string]string{}}
	now := s.timestamp()
	o.data = map[string]any{
		"id": id, "type": typeName[rt.kind], "created_at": now, "updated_at": now, "archived_at": nil,
		"metadata": map[string]any{},
	}
	if err := applyBody(o, in, true); err != nil {
		return nil, err
	}
	switch rt.kind {
	case Agents:
		o.data["version"] = int64(1)
	case Credentials:
		o.data["vault_id"] = rt.parent
	case Memories:
		o.data["memory_store_id"] = rt.parent
		o.data["memory_version_id"] = s.newMemoryVersionID()
	}
	fillDefaults(o)
	s.objs[id] = o
	return deepCopy(o.data), nil
}

// mcpServerURLTaken refuses a credential whose MCP server URL another live
// credential of the vault has, on create: 409, "A credential already exists
// for this MCP server URL." A run against the real API established only that
// status and message, for a second credential with the same URL in a vault.
// An update cannot change a credential's URL (immutableOnUpdate), so only a
// create is checked.
//
// Assumed, not established by that run: the error type (conflict_error); that
// the rule holds across auth types (a static bearer and an OAuth credential);
// that URLs are compared exactly as sent; that a deleted credential frees its
// URL; and that an archived one still holds it (the fake frees the URL only on
// a delete; the provider deletes credentials and never archives them).
// Callers hold s.mu.
func (s *Server) mcpServerURLTaken(vault string, in map[string]any) *apiError {
	auth, _ := in["auth"].(map[string]any)
	url, _ := auth["mcp_server_url"].(string)
	if url == "" {
		return nil
	}
	for _, o := range s.objs {
		// Assumed: a deleted credential frees its URL and an archived one
		// keeps it. Whether archiving frees the URL on the real API is
		// unknown.
		if o.kind != Credentials || o.parent != vault || o.deleted {
			continue
		}
		if held, _ := o.data["auth"].(map[string]any); held["mcp_server_url"] == url {
			// The status and message are the real API's; the type
			// conflict_error is a guess, as the live run did not record it.
			return &apiError{http.StatusConflict, "conflict_error", "A credential already exists for this MCP server URL."}
		}
	}
	return nil
}

func (s *Server) read(rt route) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.lookup(rt)
	if err != nil {
		return nil, err
	}
	return deepCopy(o.data), nil
}

// list answers a collection GET: the kind's live objects (in the vault, for
// credentials), oldest first. Archived objects are left out unless
// include_archived is true, as the API does. A page holds limit objects, or
// the WithPageSize size, or all of them; next_page is the cursor that page
// takes for the next one, or null after the last.
func (s *Server) list(rt route, q url.Values) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch rt.kind {
	case Credentials:
		if v := s.objs[rt.parent]; v == nil || v.deleted || v.kind != Vaults {
			return nil, notFound("vault")
		}
	case Memories:
		if ms := s.objs[rt.parent]; ms == nil || ms.deleted || ms.kind != MemoryStores {
			return nil, notFound("memory_store")
		}
	}
	size := s.pageSize
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 {
			return nil, invalid("limit: %q is not a positive integer", l)
		}
		size = n
	}
	var objs []*object
	for _, o := range s.objs {
		if o.deleted || o.kind != rt.kind || o.parent != rt.parent {
			continue
		}
		if o.data["archived_at"] != nil && q.Get("include_archived") != "true" {
			continue
		}
		objs = append(objs, o)
	}
	field := func(o *object, k string) string { v, _ := o.data[k].(string); return v }
	slices.SortFunc(objs, func(a, b *object) int {
		return cmp.Or(cmp.Compare(field(a, "created_at"), field(b, "created_at")), cmp.Compare(field(a, "id"), field(b, "id")))
	})
	if after := q.Get("page"); after != "" {
		i := slices.IndexFunc(objs, func(o *object) bool { return field(o, "id") == after })
		if i < 0 {
			return nil, invalid("page: no such cursor %q", after)
		}
		objs = objs[i+1:]
	}
	var next any
	if size > 0 && len(objs) > size {
		objs = objs[:size]
		next = field(objs[size-1], "id")
	}
	data := make([]any, 0, len(objs))
	for _, o := range objs {
		data = append(data, deepCopy(o.data))
	}
	return map[string]any{"data": data, "next_page": next}, nil
}

func (s *Server) update(rt route, in map[string]any) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, apiErr := s.lookup(rt)
	if apiErr != nil {
		return nil, apiErr
	}
	if o.data["archived_at"] != nil {
		return nil, invalid("%s %s is archived and cannot be updated", typeName[o.kind], rt.id)
	}
	if o.kind == Agents {
		// The update's version, when sent, must be the agent's current one
		// (optimistic concurrency, as the API documents it).
		if v, ok := in["version"]; ok && v != nil {
			got, ok := asInt(v)
			if !ok || got != o.data["version"].(int64) {
				return nil, &apiError{http.StatusConflict, "conflict_error",
					fmt.Sprintf("agent %s is at version %d, not %v", rt.id, o.data["version"], v)}
			}
		}
		delete(in, "version")
	}
	if o.kind == Memories {
		if pre, ok := in["precondition"].(map[string]any); ok {
			if want, ok := pre["content_sha256"].(string); ok && want != "" {
				if got, _ := o.data["content_sha256"].(string); got != want {
					return nil, &apiError{http.StatusConflict, "memory_precondition_failed_error",
						fmt.Sprintf("memory %s content_sha256 is %s, not %s", rt.id, got, want)}
				}
			}
		}
		delete(in, "precondition")
	}
	if err := applyBody(o, in, false); err != nil {
		return nil, err
	}
	fillDefaults(o)
	s.touch(o)
	return deepCopy(o.data), nil
}

// touch marks o changed: a new updated_at, an agent's next version, or a
// memory's next version ID. Callers hold s.mu.
func (s *Server) touch(o *object) {
	o.data["updated_at"] = s.timestamp()
	switch o.kind {
	case Agents:
		o.data["version"] = o.data["version"].(int64) + 1
	case Memories:
		o.data["memory_version_id"] = s.newMemoryVersionID()
	}
}

func (s *Server) archive(rt route) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.lookup(rt)
	if err != nil {
		return nil, err
	}
	if o.data["archived_at"] == nil {
		now := s.timestamp()
		o.data["archived_at"], o.data["updated_at"] = now, now
	}
	return deepCopy(o.data), nil
}

func (s *Server) remove(rt route) (map[string]any, error) {
	if rt.kind == Agents {
		return nil, &apiError{http.StatusMethodNotAllowed, "invalid_request_error", "agents are archived, not deleted"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	o, err := s.lookup(rt)
	if err != nil {
		return nil, err
	}
	o.deleted = true
	return map[string]any{"id": rt.id, "type": typeName[o.kind] + "_deleted"}, nil
}

// asInt reads a JSON number as an int64. JSON numbers decode as float64.
func asInt(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), float64(int64(n)) == n
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		i, err := strconv.ParseInt(string(n), 10, 64)
		return i, err == nil
	}
	return 0, false
}

func deepCopy(m map[string]any) map[string]any {
	b, err := json.Marshal(m)
	if err != nil {
		panic(fmt.Sprintf("fakeapi: stored object does not marshal: %v", err))
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}
