// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
)

const skillMD = "---\nname: house-style\ndescription: Write SQL the house way.\n---\n\nLowercase keywords.\n"

// fakeSkills is a stand-in for the API's skill endpoints: create (a
// multipart upload of the files) and get. It keeps each skill's files.
type fakeSkills struct {
	t *testing.T

	mu     sync.Mutex
	seq    int
	skills map[string]map[string]any
	files  map[string]map[string]string
	writes int
}

func newFakeSkills(t *testing.T) *fakeSkills {
	return &fakeSkills{t: t, skills: map[string]map[string]any{}, files: map[string]map[string]string{}}
}

func (f *fakeSkills) writeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes
}

func (f *fakeSkills) uploaded(id string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.files[id])
}

func (f *fakeSkills) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reply := func(obj any) { _ = json.NewEncoder(w).Encode(obj) }
	if r.Method != http.MethodGet {
		f.writes++
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/skills":
		files, err := readUpload(r)
		if err != nil {
			f.t.Errorf("fake API: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.seq++
		id := fmt.Sprintf("skill_fake%d", f.seq)
		f.files[id] = files
		f.skills[id] = map[string]any{
			"id": id, "type": "skill", "display_name": "house-style", "latest_version_id": "1764800000000001",
			"source": map[string]any{"type": "custom"}, "created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z",
		}
		reply(f.skills[id])
		return
	case r.Method == http.MethodGet && f.skills[strings.TrimPrefix(r.URL.Path, "/v1/skills/")] != nil:
		reply(f.skills[strings.TrimPrefix(r.URL.Path, "/v1/skills/")])
		return
	}
	f.t.Errorf("fake API: unexpected request %s %s", r.Method, r.URL.Path)
	w.WriteHeader(http.StatusNotFound)
	reply(map[string]any{"type": "error", "error": map[string]any{"type": "not_found_error", "message": "not found"}})
}

// readUpload reads a skill upload's files, keyed by path (each part's
// filename).
func readUpload(r *http.Request) (map[string]string, error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, fmt.Errorf("upload content type: %w", err)
	}
	files := map[string]string{}
	mr := multipart.NewReader(r.Body, params["boundary"])
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, fmt.Errorf("upload: %w", err)
		}
		b, err := io.ReadAll(p)
		if err != nil {
			return nil, fmt.Errorf("upload: %w", err)
		}
		// Part.FileName drops the directories; the path is the whole
		// filename parameter.
		if _, cd, _ := mime.ParseMediaType(p.Header.Get("Content-Disposition")); cd["filename"] != "" {
			files[cd["filename"]] = string(b)
		}
	}
}

// skillFromManifest decodes a Skill the way the provider receives one: into
// the generated type, which drops any field it does not have.
func skillFromManifest(t *testing.T, forProvider string) *v1alpha1.Skill {
	t.Helper()
	manifest := `{"apiVersion": "managedagents.anthropic.m.agentkourier.dev/v1alpha1", "kind": "Skill",
		"metadata": {"name": "house-style", "namespace": "default", "uid": "uid-house-style"},
		"spec": {"managementPolicies": ["*"], "forProvider": ` + forProvider + `}}`
	s := &v1alpha1.Skill{}
	if err := json.Unmarshal([]byte(manifest), s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestSkillFileSourceNeverRead gives a Skill a file whose source names a real
// file, as a token on the provider's disk would be. The generated type has no
// source, so the path never reaches the Terraform provider: the file is not
// read, the create is refused before any request, and the error says why.
func TestSkillFileSourceNeverRead(t *testing.T) {
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("fake-service-account-token-0000"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := json.Marshal([]map[string]string{
		{"path": "house-style/SKILL.md", "content": skillMD},
		{"path": "house-style/token", "source": token},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := skillFromManifest(t, `{"file": `+string(files)+`}`)

	// The path is nowhere in what the provider holds.
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), token) {
		t.Fatalf("the decoded Skill still carries the source path: %s", b)
	}

	h := newHarness(t, s, config.GetProviderNamespaced().Resources["anthropic_beta_skill"], noRequests(t))
	ctx := context.Background()
	ec := h.connect()
	obs, err := ec.Observe(ctx, s)
	if err != nil {
		t.Fatalf("Observe() error = %v", err)
	}
	if obs.ResourceExists {
		t.Fatal("Observe() found a skill that was never created")
	}
	_, err = ec.Create(ctx, s)
	if err == nil {
		t.Fatal("Create() of a file with no content succeeded, want a refusal")
	}
	// Upstream refuses the file that has neither content nor source before
	// it uploads anything.
	for _, want := range []string{"house-style/token", "content", "source"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Create() error = %q, want it to name %s", err, want)
		}
	}
	if strings.Contains(err.Error(), "fake-service-account-token") {
		t.Errorf("Create() error quotes the file: %q", err)
	}
}

// TestSkillWithContent: a Skill whose files are given as content is created
// with those files and then settles.
func TestSkillWithContent(t *testing.T) {
	files, err := json.Marshal([]map[string]string{
		{"path": "house-style/SKILL.md", "content": skillMD},
		{"path": "house-style/conventions.md", "content": "- one clause per line\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := skillFromManifest(t, `{"file": `+string(files)+`}`)
	api := newFakeSkills(t)
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	h := newHarness(t, s, config.GetProviderNamespaced().Resources["anthropic_beta_skill"], srv.URL)

	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	id := meta.GetExternalName(s)
	want := map[string]string{"house-style/SKILL.md": skillMD, "house-style/conventions.md": "- one clause per line\n"}
	if got := api.uploaded(id); !maps.Equal(got, want) {
		t.Errorf("uploaded %v, want %v", got, want)
	}
	h.settle(api)
}
