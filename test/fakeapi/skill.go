// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package fakeapi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"strconv"
	"strings"
)

// skillFile is one file of a skill upload.
type skillFile struct {
	path    string
	content string
}

// skillVersion is one published version of a skill.
type skillVersion struct {
	id          string
	name        string
	description string
	files       []skillFile
}

// readSkillUpload reads a skill create or version upload: multipart parts,
// each file named by its path in the part's filename, and an optional
// display_name field.
func readSkillUpload(contentType string, body []byte) ([]skillFile, *string, error) {
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil || mt != "multipart/form-data" {
		return nil, nil, errors.New("a skill upload must be multipart/form-data")
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var files []skillFile
	var displayName *string
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("cannot read the upload: %w", err)
		}
		b, err := io.ReadAll(p)
		if err != nil {
			return nil, nil, fmt.Errorf("cannot read the upload: %w", err)
		}
		// Part.FileName drops the directories; the path is the whole
		// filename parameter.
		_, cd, _ := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
		switch {
		case cd["filename"] != "":
			files = append(files, skillFile{path: cd["filename"], content: string(b)})
		case p.FormName() == "display_name":
			s := string(b)
			displayName = &s
		}
	}
	return files, displayName, nil
}

func filePaths(files []skillFile) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.path
	}
	return out
}

// skillManifest checks an upload's layout (one top-level directory holding
// SKILL.md) and returns the name and description in SKILL.md's frontmatter.
func skillManifest(files []skillFile) (name, description string, err error) {
	if len(files) == 0 {
		return "", "", errors.New("files: at least one file is required")
	}
	dir := ""
	var manifest *skillFile
	for i, f := range files {
		top, _, ok := strings.Cut(f.path, "/")
		if !ok {
			return "", "", fmt.Errorf("file %q is not inside a directory", f.path)
		}
		if dir != "" && top != dir {
			return "", "", errors.New("files must share one top-level directory")
		}
		dir = top
		if f.path == dir+"/SKILL.md" {
			manifest = &files[i]
		}
	}
	if manifest == nil {
		return "", "", fmt.Errorf("no SKILL.md in %s/", dir)
	}
	front, ok := frontmatter(manifest.content)
	if !ok || front["name"] == "" {
		return "", "", errors.New("SKILL.md has no frontmatter name")
	}
	return front["name"], front["description"], nil
}

// frontmatter reads the key: value lines between SKILL.md's --- fences.
func frontmatter(text string) (map[string]string, bool) {
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return nil, false
	}
	block, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return nil, false
	}
	out := map[string]string{}
	for line := range strings.SplitSeq(block, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out, true
}

// newVersion makes a version from an upload. Callers hold s.mu.
func (s *Server) newVersion(files []skillFile) (skillVersion, error) {
	name, desc, err := skillManifest(files)
	if err != nil {
		return skillVersion{}, invalid("%v", err)
	}
	s.seq++
	return skillVersion{id: strconv.Itoa(1764800000000000 + s.seq), name: name, description: desc, files: files}, nil
}

// newSkill stores a new skill from its first upload. Callers hold s.mu.
func (s *Server) newSkill(files []skillFile, displayName *string) (map[string]any, error) {
	v, err := s.newVersion(files)
	if err != nil {
		return nil, err
	}
	id := s.newID(Skills)
	now := s.timestamp()
	dn := v.name
	if displayName != nil {
		dn = *displayName
	}
	o := &object{kind: Skills, writeOnly: map[string]string{}, versions: []skillVersion{v}, data: map[string]any{
		"id": id, "type": "skill", "display_name": dn, "latest_version_id": v.id,
		"source": map[string]any{"type": "custom"}, "created_at": now, "updated_at": now,
	}}
	s.objs[id] = o
	return deepCopy(o.data), nil
}

// publish adds a version to a skill and returns it.
func (s *Server) publish(id string, files []skillFile) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, apiErr := s.lookup(route{kind: Skills, id: id})
	if apiErr != nil {
		return nil, apiErr
	}
	return s.addVersion(o, files)
}

// addVersion publishes files as o's next version. Callers hold s.mu.
func (s *Server) addVersion(o *object, files []skillFile) (map[string]any, error) {
	v, err := s.newVersion(files)
	if err != nil {
		return nil, err
	}
	if first := o.versions[0].name; v.name != first {
		return nil, invalid("SKILL.md name %q differs from the skill's name %q", v.name, first)
	}
	o.versions = append(o.versions, v)
	now := s.timestamp()
	o.data["latest_version_id"], o.data["updated_at"] = v.id, now
	return map[string]any{
		"id": v.id, "type": "skill_version", "skill_id": o.data["id"], "name": v.name, "description": v.description,
		"version": v.id, "created_at": now,
	}, nil
}
