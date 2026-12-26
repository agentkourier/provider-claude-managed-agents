// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package connectortest

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"k8s.io/apimachinery/pkg/types"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

func newMemory(name, storeID, path, content string) *v1alpha1.Memory {
	m := &v1alpha1.Memory{}
	m.Name, m.Namespace, m.UID = name, "default", types.UID("uid-"+name)
	m.Spec.ForProvider.MemoryStoreID = new(storeID)
	m.Spec.ForProvider.Path = new(path)
	m.Spec.ForProvider.Content = new(content)
	m.SetManagementPolicies(xpv2.ManagementPolicies{xpv2.ManagementActionAll})
	return m
}

func newMemoryHarness(t *testing.T, m *v1alpha1.Memory, url string) *harness {
	t.Helper()
	r := config.GetProviderNamespaced().Resources["anthropic_beta_memory"]
	return newHarness(t, m, r, url)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestMemoryCreateEditSettle creates a Memory in a MemoryStore, verifies its
// computed status fields settle with no writes across three polls, edits
// content, and verifies sha256, size and version update in a single write and
// settle again.
func TestMemoryCreateEditSettle(t *testing.T) {
	api, url := newFakeAPI(t)
	storeID, err := api.Seed(fakeapi.MemoryStores, "", map[string]any{"name": "runbooks"})
	if err != nil {
		t.Fatal(err)
	}
	const contentV1 = "initial runbook notes"
	const contentV2 = "updated runbook notes with more detail"
	m := newMemory("triage", storeID, "/runbooks/triage.md", contentV1)
	h := newMemoryHarness(t, m, url)

	if got := h.poll(); got != "create" {
		t.Fatalf("first poll: %s, want create", got)
	}
	id := meta.GetExternalName(m)
	if !strings.HasPrefix(id, "mem_fake") {
		t.Fatalf("external name after create = %q, want mem_fake...", id)
	}
	if got := api.Writes(fakeapi.Memories); got != 1 {
		t.Fatalf("%d API writes for the create, want 1", got)
	}
	h.settle(apiWrites{api})

	if m.Status.AtProvider.ContentSha256 == nil || *m.Status.AtProvider.ContentSha256 != sha256Hex(contentV1) {
		t.Errorf("atProvider.contentSha256 = %v, want %s", m.Status.AtProvider.ContentSha256, sha256Hex(contentV1))
	}
	if m.Status.AtProvider.ContentSizeBytes == nil || *m.Status.AtProvider.ContentSizeBytes != float64(len(contentV1)) {
		t.Errorf("atProvider.contentSizeBytes = %v, want %d", m.Status.AtProvider.ContentSizeBytes, len(contentV1))
	}
	if m.Status.AtProvider.MemoryVersionID == nil || !strings.HasPrefix(*m.Status.AtProvider.MemoryVersionID, "memver_fake") {
		t.Fatalf("atProvider.memoryVersionId = %v, want memver_fake...", m.Status.AtProvider.MemoryVersionID)
	}
	versionV1 := *m.Status.AtProvider.MemoryVersionID

	m.Spec.ForProvider.Content = new(contentV2)
	writes := api.Writes(fakeapi.Memories)
	if got := h.poll(); got != "update" {
		t.Fatalf("poll after the edit: %s, want update", got)
	}
	if got := api.Writes(fakeapi.Memories) - writes; got != 1 {
		t.Errorf("%d API writes for the edit, want 1", got)
	}
	h.settle(apiWrites{api})

	if m.Status.AtProvider.ContentSha256 == nil || *m.Status.AtProvider.ContentSha256 != sha256Hex(contentV2) {
		t.Errorf("atProvider.contentSha256 after edit = %v, want %s", m.Status.AtProvider.ContentSha256, sha256Hex(contentV2))
	}
	if m.Status.AtProvider.ContentSizeBytes == nil || *m.Status.AtProvider.ContentSizeBytes != float64(len(contentV2)) {
		t.Errorf("atProvider.contentSizeBytes after edit = %v, want %d", m.Status.AtProvider.ContentSizeBytes, len(contentV2))
	}
	if m.Status.AtProvider.MemoryVersionID == nil || *m.Status.AtProvider.MemoryVersionID == versionV1 {
		t.Errorf("atProvider.memoryVersionId after edit = %v, want a new version distinct from %s", m.Status.AtProvider.MemoryVersionID, versionV1)
	}
}

// TestMemoryAdoptThenDelete adopts an existing Memory by its external name
// with zero API writes, settles, and deletes it.
func TestMemoryAdoptThenDelete(t *testing.T) {
	api, url := newFakeAPI(t)
	storeID, err := api.Seed(fakeapi.MemoryStores, "", map[string]any{"name": "runbooks"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := api.Seed(fakeapi.Memories, storeID, map[string]any{"path": "/runbooks/adopted.md", "content": "existing"})
	if err != nil {
		t.Fatal(err)
	}
	m := newMemory("adopted", storeID, "/runbooks/adopted.md", "existing")
	meta.SetExternalName(m, id)
	h := newMemoryHarness(t, m, url)

	h.settle(apiWrites{api})
	if err := h.delete(); err != nil {
		t.Fatalf("Delete() of an adopted memory error = %v", err)
	}
	if !api.Deleted(id) {
		t.Errorf("memory %s was not deleted", id)
	}
}
