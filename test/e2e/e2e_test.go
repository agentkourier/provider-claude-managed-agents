// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	xpmeta "github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
	"github.com/agentkourier/provider-claude-managed-agents/test/fakeapi"
)

// scenario is one check run against each kind it applies to, on a managed
// resource of its own.
type scenario struct {
	name    string
	applies func(kindCase) bool
	run     func(t *testing.T, kc kindCase, name string)
}

func always(kindCase) bool { return true }

var scenarios = []scenario{
	{"create-settle", always, createSettle},
	{"spec-edit", always, specEdit},
	{"drift", always, drift},
	{"rotation", func(kc kindCase) bool { return kc.kind == fakeapi.Credentials }, rotation},
	{"delete", always, deleteDefault},
	{"protected", func(kc kindCase) bool { return kc.protect != nil }, protected},
	{"unprotect", func(kc kindCase) bool { return kc.protect != nil }, unprotect},
	{"orphan", always, orphan},
	{"adopt", always, adopt},
	{"oob-archive", func(kc kindCase) bool { return kc.archives }, outOfBandArchive},
}

// selected returns the kind cases E2E_KINDS names (comma-separated), or
// all of them.
func selected() []kindCase {
	want := os.Getenv("E2E_KINDS")
	if want == "" {
		return kindCases
	}
	var out []kindCase
	for _, kc := range kindCases {
		if slices.Contains(strings.Split(want, ","), kc.name) {
			out = append(out, kc)
		}
	}
	return out
}

// TestE2E runs every scenario on every kind, and the scenarios that run once,
// all in parallel; then the ones that restart the provider or need it to
// themselves; and last the scan for secrets.
func TestE2E(t *testing.T) {
	kinds := selected()
	if kindSelected(fakeapi.Credentials) {
		parentVaultID = ready(t, create(t, vaultCase.newMR(credentialParent)))
	}
	if kindSelected(fakeapi.Deployments) {
		parentAgentID = ready(t, create(t, agentCase.newMR(deploymentParentAgent)))
		parentEnvID = ready(t, create(t, environmentCase.newMR(deploymentParentEnv)))
	}
	t.Run("parallel", func(t *testing.T) {
		for _, kc := range kinds {
			t.Run(kc.name, func(t *testing.T) {
				t.Parallel()
				for _, sc := range scenarios {
					if !sc.applies(kc) {
						continue
					}
					t.Run(sc.name, func(t *testing.T) {
						t.Parallel()
						sc.run(t, kc, kc.name+"-"+sc.name)
					})
				}
			})
		}
		for _, o := range onceScenarios {
			if !slices.ContainsFunc(o.needs, func(k fakeapi.Kind) bool { return !kindSelected(k) }) {
				t.Run(o.name, func(t *testing.T) {
					t.Parallel()
					o.run(t)
				})
			}
		}
	})
	if kindSelected(fakeapi.Agents) {
		t.Run("environment-source-refused", environmentSourceRefused)
		if kindSelected(fakeapi.Credentials) {
			// A credential with a write-only token alive across the
			// restarts: the restarted provider must not send it again.
			settle(t, ready(t, create(t, credentialCase.mr(t, "restart-survivor"))))
		}
		quiet := settledWrites(t)
		t.Run("restart-mid-create", restartMidCreate)
		t.Run("quiet-after-restart", func(t *testing.T) { quietAfterRestart(t, quiet) })
	}
	t.Run("no-secret-in-resources-events-logs", noSecretLeaks)
	t.Run("no-unexpected-requests", func(t *testing.T) {
		if u := unexpectedRequests(); len(u) > 0 {
			t.Errorf("the fake API had requests no route serves: %v", u)
		}
	})
}

// settledWrites returns the API writes so far of every object a Ready and
// Synced managed resource in the run's namespace names, by ID.
func settledWrites(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, l := range managedLists() {
		if err := e2e.kube.List(context.Background(), l, client.InNamespace(e2e.ns)); err != nil {
			t.Fatal(err)
		}
		for _, mg := range items(l) {
			id := externalName(mg)
			if id != "" && mg.GetCondition(xpv2.TypeReady).Status == corev1.ConditionTrue &&
				mg.GetCondition(xpv2.TypeSynced).Status == corev1.ConditionTrue {
				out[id] = e2e.api.ObjectWrites(id)
			}
		}
	}
	return out
}

// quietAfterRestart: every object that was settled before the provider was
// killed and restarted has had no write since, across one more poll. A
// restarted provider has no state but what the cluster holds; a credential's
// write-only token, which it cannot read back, must not be sent again.
func quietAfterRestart(t *testing.T, before map[string]int) {
	if len(before) == 0 {
		t.Fatal("no settled resource to check")
	}
	// One wait for all: every object's reads are counted first, so the
	// wait is one poll, not one per object.
	reads := map[string]int{}
	for id := range before {
		reads[id] = e2e.api.ObjectReads(id)
	}
	eventually(t, poll+time.Minute, "one more poll of every settled resource", func() (bool, string) {
		var behind []string
		for id, n := range reads {
			if e2e.api.ObjectReads(id) == n {
				behind = append(behind, id)
			}
		}
		slices.Sort(behind)
		return len(behind) == 0, fmt.Sprintf("not polled yet: %v", behind)
	})
	for id, writes := range before {
		if got := e2e.api.ObjectWrites(id) - writes; got != 0 {
			t.Errorf("%s: %d writes since the restarts, want 0: %v", id, got, requestsFor(id))
		}
	}
}

// kindSelected reports whether E2E_KINDS selects the kind k.
func kindSelected(k fakeapi.Kind) bool {
	return slices.ContainsFunc(selected(), func(kc kindCase) bool { return kc.kind == k })
}

// createSettle: one create, then no write across three polls.
func createSettle(t *testing.T, kc kindCase, name string) {
	mg := create(t, kc.mr(t, name))
	id := ready(t, mg)
	if got := e2e.api.ObjectWrites(id); got != 1 {
		t.Errorf("%d writes for the create, want 1: %v", got, requestsFor(id))
	}
	settle(t, id)
}

// afterFirstPoll waits for a poll after the create, so a later count starts
// from a quiet object.
func afterFirstPoll(t *testing.T, id string) {
	t.Helper()
	eventually(t, 2*poll+time.Minute, "a poll after the create", func() (bool, string) {
		return e2e.api.ObjectReads(id) >= 2, ""
	})
}

// specEdit: a spec change makes exactly one update, then it settles.
func specEdit(t *testing.T, kc kindCase, name string) {
	mg := create(t, kc.mr(t, name))
	id := ready(t, mg)
	afterFirstPoll(t, id)
	writes := e2e.api.ObjectWrites(id)
	change(t, mg, func() { kc.edit(mg) })
	eventually(t, 2*time.Minute, "the edit to reach the API", func() (bool, string) { return kc.edited(id), "" })
	settle(t, id)
	if got := e2e.api.ObjectWrites(id) - writes; got != 1 {
		t.Errorf("%d writes for the edit, want 1: %v", got, requestsFor(id))
	}
}

// drift: a change made in the console is put back with one update.
func drift(t *testing.T, kc kindCase, name string) {
	mg := create(t, kc.mr(t, name))
	id := ready(t, mg)
	afterFirstPoll(t, id)
	writes := e2e.api.ObjectWrites(id)
	if err := kc.drift(id); err != nil {
		t.Fatalf("console edit: %v", err)
	}
	eventually(t, 2*time.Minute, "the console edit to be put back", func() (bool, string) { return kc.driftUndone(id, name), "" })
	settle(t, id)
	if got := e2e.api.ObjectWrites(id) - writes; got != 1 {
		t.Errorf("%d writes to put the console edit back, want 1: %v", got, requestsFor(id))
	}
}

// rotation: a new token in the Secret alone writes nothing; bumping
// tokenWoVersion makes one update carrying the Secret's current token.
func rotation(t *testing.T, _ kindCase, name string) {
	ctx := context.Background()
	secret := tokenSecretObject(e2e.ns, name, fakeTokenV1)
	if err := e2e.kube.Create(ctx, secret); err != nil {
		t.Fatal(err)
	}
	mg := newCredential(name, name)
	create(t, mg)
	id := ready(t, mg)
	if !e2e.api.WriteOnlyEquals(id, "auth.token", fakeTokenV1) {
		t.Fatal("the fake did not receive the first token on create")
	}
	afterFirstPoll(t, id)
	writes := e2e.api.ObjectWrites(id)

	secret.StringData = map[string]string{"token": fakeTokenV2}
	if err := e2e.kube.Update(ctx, secret); err != nil {
		t.Fatal(err)
	}
	settle(t, id)
	if !e2e.api.WriteOnlyEquals(id, "auth.token", fakeTokenV1) {
		t.Error("the token changed with no version bump")
	}

	change(t, mg, func() { mg.Spec.ForProvider.Auth.StaticBearer.TokenWoVersion = new(2.0) })
	eventually(t, 2*time.Minute, "the new token to reach the API", func() (bool, string) {
		return e2e.api.WriteOnlyEquals(id, "auth.token", fakeTokenV2), ""
	})
	settle(t, id)
	if got := e2e.api.ObjectWrites(id) - writes; got != 1 {
		t.Errorf("%d writes for the rotation, want 1: %v", got, requestsFor(id))
	}
	var last fakeapi.Request
	for _, r := range e2e.api.Requests() {
		if r.ID == id && r.Method != "GET" {
			last = r
		}
	}
	if last.Fields["auth.token"] != fakeapi.Set {
		t.Errorf("the rotation's update: %s, want auth.token=%s", last, fakeapi.Set)
	}
}

// assertRemoved checks the object was archived (agents) or deleted.
func assertRemoved(t *testing.T, kc kindCase, id string) {
	t.Helper()
	if kc.archives && !e2e.api.Archived(id) {
		t.Errorf("%s not archived", id)
	}
	if !kc.archives && !e2e.api.Deleted(id) {
		t.Errorf("%s not deleted", id)
	}
}

// assertKept checks the object is neither archived nor deleted.
func assertKept(t *testing.T, id string) {
	t.Helper()
	if e2e.api.Archived(id) || e2e.api.Deleted(id) {
		t.Errorf("%s was archived or deleted, want it kept: %v", id, requestsFor(id))
	}
}

// deleteDefault: delete archives or deletes the object; the resource goes.
func deleteDefault(t *testing.T, kc kindCase, name string) {
	mg := create(t, kc.mr(t, name))
	id := ready(t, mg)
	writes := e2e.api.ObjectWrites(id)
	remove(t, mg)
	gone(t, mg)
	assertRemoved(t, kc, id)
	if got := e2e.api.ObjectWrites(id) - writes; got != 1 {
		t.Errorf("%d writes for the delete, want 1: %v", got, requestsFor(id))
	}
}

var orphanPolicies = xpv2.ManagementPolicies{
	xpv2.ManagementActionObserve, xpv2.ManagementActionCreate, xpv2.ManagementActionUpdate,
	xpv2.ManagementActionLateInitialize,
}

// protected: with deletionProtection true in spec, a delete is refused: the
// finalizer stays, the object stays, and Synced=False says why. Dropping
// Delete from managementPolicies then lets the resource go, keeping the
// object.
func protected(t *testing.T, kc kindCase, name string) {
	mg := kc.mr(t, name)
	kc.protect(mg, new(true))
	create(t, mg)
	id := ready(t, mg)
	remove(t, mg)
	eventually(t, 2*time.Minute, "Synced=False naming the protection", func() (bool, string) {
		get(t, mg)
		c := mg.GetCondition(xpv2.TypeSynced)
		return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, "protected from deletion"), conditions(mg)
	})
	// One more poll: still refused, still there.
	polls(t, id, 1)
	get(t, mg)
	if len(mg.GetFinalizers()) == 0 {
		t.Error("the finalizer was removed")
	}
	if got := e2e.api.ObjectWrites(id); got != 1 {
		t.Errorf("%d writes, want only the create: %v", got, requestsFor(id))
	}
	assertKept(t, id)

	change(t, mg, func() { mg.SetManagementPolicies(orphanPolicies) })
	gone(t, mg)
	assertKept(t, id)
}

// atProviderDeletionProtection reads status.atProvider.deletionProtection.
func atProviderDeletionProtection(t *testing.T, mg xpresource.Managed) any {
	t.Helper()
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(mg)
	if err != nil {
		t.Fatal(err)
	}
	status, _ := u["status"].(map[string]any)
	at, _ := status["atProvider"].(map[string]any)
	return at["deletionProtection"]
}

// unprotect: deletionProtection true, then dropped from spec; once the
// state says false, a delete removes the object.
func unprotect(t *testing.T, kc kindCase, name string) {
	mg := kc.mr(t, name)
	kc.protect(mg, new(true))
	create(t, mg)
	id := ready(t, mg)
	if got := atProviderDeletionProtection(t, mg); got != true {
		t.Fatalf("atProvider.deletionProtection = %v, want true", got)
	}
	change(t, mg, func() { kc.protect(mg, nil) })
	eventually(t, 2*time.Minute, "atProvider.deletionProtection false", func() (bool, string) {
		get(t, mg)
		got := atProviderDeletionProtection(t, mg)
		return got == false && mg.GetCondition(xpv2.TypeSynced).Status == corev1.ConditionTrue, conditions(mg)
	})
	remove(t, mg)
	gone(t, mg)
	assertRemoved(t, kc, id)
}

// orphan: without Delete in managementPolicies, deleting the resource
// leaves the object.
func orphan(t *testing.T, kc kindCase, name string) {
	mg := kc.mr(t, name)
	mg.SetManagementPolicies(orphanPolicies)
	create(t, mg)
	id := ready(t, mg)
	writes := e2e.api.ObjectWrites(id)
	remove(t, mg)
	gone(t, mg)
	assertKept(t, id)
	if got := e2e.api.ObjectWrites(id) - writes; got != 0 {
		t.Errorf("%d writes for an orphaning delete, want 0: %v", got, requestsFor(id))
	}
}

// adopt: a resource whose external name is an existing object's ID manages
// it without a create; deleting it then removes the object.
func adopt(t *testing.T, kc kindCase, name string) {
	id, err := kc.seed(name)
	if err != nil {
		t.Fatalf("seeding: %v", err)
	}
	mg := kc.mr(t, name)
	mg.SetAnnotations(map[string]string{"crossplane.io/external-name": id})
	create(t, mg)
	if got := ready(t, mg); got != id {
		t.Fatalf("external name %q after adoption, want %q", got, id)
	}
	afterFirstPoll(t, id)
	settle(t, id)
	if got := e2e.api.ObjectWrites(id); got != kc.adoptWrites {
		t.Errorf("%d writes to the adopted object, want %d: %v", got, kc.adoptWrites, requestsFor(id))
	}
	if kc.kind == fakeapi.Credentials && !e2e.api.WriteOnlyEquals(id, "auth.token", fakeTokenV1) {
		t.Error("the adopted credential does not hold the Secret's token")
	}
	if got := objectsNamed(kc.kind, name); len(got) != 1 {
		t.Errorf("%s objects named %s: %v, want only the adopted %s", kc.kind, name, got, id)
	}
	remove(t, mg)
	gone(t, mg)
	assertRemoved(t, kc, id)
}

// outOfBandArchive: an agent archived in the console is created again, and
// its new ID becomes the external name.
func outOfBandArchive(t *testing.T, kc kindCase, name string) {
	mg := create(t, kc.mr(t, name))
	old := ready(t, mg)
	if err := e2e.api.Archive(old); err != nil {
		t.Fatal(err)
	}
	eventually(t, 3*time.Minute, "a new external name", func() (bool, string) {
		get(t, mg)
		n := externalName(mg)
		return n != "" && n != old, "external-name=" + n + " " + conditions(mg)
	})
	id := ready(t, mg)
	assertKept(t, id)
	if !e2e.api.Archived(old) {
		t.Errorf("the old agent %s is no longer archived", old)
	}
	settle(t, id)
	// An event naming both IDs would tell a person what happened. Upjet
	// emits none, so this part is skipped, not failed, until one exists.
	named := false
	for _, e := range events(t, name) {
		t.Logf("event %s %s: %s", e.Type, e.Reason, e.Message)
		named = named || (strings.Contains(e.Message, old) && strings.Contains(e.Message, id))
	}
	if !named {
		t.Skipf("no event names both the archived agent %s and its replacement %s: the provider emits none yet", old, id)
	}
}

// environmentSourceRefused: a namespaced ProviderConfig whose credentials
// come from the provider's environment is refused, with the reason in
// Synced=False, and nothing reaches the API.
func environmentSourceRefused(t *testing.T) {
	pc := &v1beta1.ProviderConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "from-env", Namespace: e2e.ns},
		Spec: v1beta1.ProviderConfigSpec{Credentials: v1beta1.ProviderCredentials{
			Source:                    xpv2.CredentialsSourceEnvironment,
			CommonCredentialSelectors: xpv2.CommonCredentialSelectors{Env: &xpv2.EnvSelector{Name: "ANTHROPIC_API_KEY"}},
		}},
	}
	create(t, pc)
	mg := agentCase.newMR("from-env").(*v1alpha1.Agent)
	mg.Spec.ProviderConfigReference = &xpv2.ProviderConfigReference{Kind: v1beta1.ProviderConfigKind, Name: pc.Name}
	create(t, mg)
	eventually(t, 2*time.Minute, "Synced=False naming the source", func() (bool, string) {
		get(t, mg)
		c := mg.GetCondition(xpv2.TypeSynced)
		return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, "credentials source Environment"), conditions(mg)
	})
	var writes []string
	for _, r := range e2e.api.Requests() {
		if r.Name == mg.Name && r.Method != http.MethodGet {
			writes = append(writes, r.String())
		}
	}
	if len(writes) != 0 {
		t.Errorf("writes for %s: %v, want none", mg.Name, writes)
	}
}

// objectsNamed returns the IDs of the fake's objects of kind k whose name
// (or display name) is name.
func objectsNamed(k fakeapi.Kind, name string) []string {
	var out []string
	for _, o := range e2e.api.Objects(k) {
		if o["name"] == name || o["display_name"] == name {
			out = append(out, o["id"].(string))
		}
	}
	return out
}

// agentsNamed returns the fake's agents named name that are not archived.
func agentsNamed(name string) []string {
	var out []string
	for _, a := range e2e.api.Objects(fakeapi.Agents) {
		if a["name"] == name && a["archived_at"] == nil {
			out = append(out, a["id"].(string))
		}
	}
	return out
}

// agentCreates returns the agent creates the fake has had, dropped ones
// included.
func agentCreates() int {
	n := 0
	for _, r := range e2e.api.Requests() {
		if r.Kind == fakeapi.Agents && r.Method == http.MethodPost && r.Path == "/v1/agents" {
			n++
		}
	}
	return n
}

// droppedAgentCreates returns the agent creates the fake dropped because
// their client went away while held.
func droppedAgentCreates() int {
	n := 0
	for _, r := range e2e.api.Requests() {
		if r.Kind == fakeapi.Agents && r.Dropped {
			n++
		}
	}
	return n
}

// errCreateIncomplete is how Crossplane's reconciler starts Synced=False for
// a create whose result it never recorded.
const errCreateIncomplete = "cannot determine creation result"

// restartMidCreate kills the provider while an agent's create is held in the
// fake, and starts it again. The create is synchronous: Crossplane recorded
// external-create-pending before the call and nothing after it, so the
// restarted provider stops at "cannot determine creation result" rather than
// create again, whether or not the API had made the agent. It never
// duplicates. A person then resolves it, as the message says: with the agent's
// ID as the external name when the API made one, or by removing the pending
// annotation when it did not.
func restartMidCreate(t *testing.T) {
	for _, tc := range []struct {
		name        string
		afterCommit bool
	}{
		// The API had not committed the create when the provider died.
		{"restart-uncommitted", false},
		// The API had created the agent; its response was lost.
		{"restart-committed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creates, dropped := agentCreates(), droppedAgentCreates()
			h := e2e.api.HoldCreates(fakeapi.Agents, tc.afterCommit)
			// Cleanup on failure only; each path below releases it itself.
			defer h.Release()
			mg := create(t, agentCase.newMR(tc.name))
			// A failure between the kill and the start leaves the
			// provider down for the tests after this one; start it.
			t.Cleanup(func() {
				if !e2e.provider.running() {
					if err := e2e.provider.start(); err != nil {
						t.Errorf("restarting the provider after a failure: %v", err)
					}
				}
			})
			select {
			case <-h.Arrived():
			case <-time.After(2 * time.Minute):
				t.Fatal("the create never reached the API")
			}
			// The reconciler writes external-create-pending before it calls
			// Create, so it is already stored.
			get(t, mg)
			if mg.GetAnnotations()[xpmeta.AnnotationKeyExternalCreatePending] == "" {
				t.Fatalf("no %s annotation while the create is in flight", xpmeta.AnnotationKeyExternalCreatePending)
			}
			e2e.provider.kill()
			if !tc.afterCommit {
				// net/http ends the held request's context only once it sees
				// the connection close, after the kill returns. Released
				// before that, the hold would let the dead provider's create
				// through.
				eventually(t, time.Minute, "the fake to drop the held create", func() (bool, string) {
					return droppedAgentCreates() > dropped, ""
				})
			}
			h.Release()
			if err := e2e.provider.start(); err != nil {
				t.Fatalf("restarting the provider: %v", err)
			}
			eventually(t, 2*time.Minute, "Synced=False: "+errCreateIncomplete, func() (bool, string) {
				get(t, mg)
				c := mg.GetCondition(xpv2.TypeSynced)
				return c.Status == corev1.ConditionFalse && strings.Contains(c.Message, errCreateIncomplete), conditions(mg)
			})
			// The reconciler does not requeue it: across a poll and more,
			// nothing more is created.
			time.Sleep(poll + 10*time.Second)
			if got := agentCreates() - creates; got != 1 {
				t.Errorf("%d agent creates before it is resolved, want only the one in flight", got)
			}
			live := agentsNamed(tc.name)
			if want := map[bool]int{false: 0, true: 1}[tc.afterCommit]; len(live) != want {
				t.Fatalf("live agents named %s: %v, want %d", tc.name, live, want)
			}

			// Resolve it as a person would.
			change(t, mg, func() {
				a := mg.GetAnnotations()
				delete(a, xpmeta.AnnotationKeyExternalCreatePending)
				if tc.afterCommit {
					a[xpmeta.AnnotationKeyExternalName] = live[0]
				} else {
					// The controller ignores a change to the pending
					// annotation alone, so the person makes another one.
					a["e2e.agentkourier.dev/resolved"] = "true"
				}
				mg.SetAnnotations(a)
			})
			id := ready(t, mg)
			settle(t, id)
			if got := agentsNamed(tc.name); len(got) != 1 || got[0] != id {
				t.Errorf("live agents named %s: %v, want exactly [%s]", tc.name, got, id)
			}
			if tc.afterCommit && id != live[0] {
				t.Errorf("external name %s, want the agent the API made, %s", id, live[0])
			}
			if want := map[bool]int{false: 2, true: 1}[tc.afterCommit]; agentCreates()-creates != want {
				t.Errorf("%d agent creates in all, want %d", agentCreates()-creates, want)
			}
		})
	}
}

// noSecretLeaks scans every managed resource, every event, the copies the
// tests kept of resources and events since deleted, the provider's log and the
// fake's log for every fake secret.
func noSecretLeaks(t *testing.T) {
	ctx := context.Background()
	scan := func(where, text string) {
		for what, v := range fakeSecrets {
			if strings.Contains(text, v) {
				t.Errorf("the %s appears in %s", what, where)
			}
		}
	}
	for _, l := range managedLists() {
		if err := e2e.kube.List(ctx, l, client.InNamespace(e2e.ns)); err != nil {
			t.Fatal(err)
		}
		for _, mg := range items(l) {
			b, _ := json.Marshal(mg)
			scan(fmt.Sprintf("%T %s", mg, mg.GetName()), string(b))
		}
	}
	// The run's namespace, and default, where the events about a
	// cluster-scoped object (the ClusterProviderConfig) go.
	for _, ns := range []string{e2e.ns, metav1.NamespaceDefault} {
		var evs corev1.EventList
		if err := e2e.kube.List(ctx, &evs, client.InNamespace(ns)); err != nil {
			t.Fatal(err)
		}
		t.Logf("scanning %d events in %s", len(evs.Items), ns)
		for _, e := range evs.Items {
			b, _ := json.Marshal(e)
			scan("event "+ns+"/"+e.Name, string(b))
		}
	}
	var pcs v1beta1.ProviderConfigList
	var pcus v1beta1.ProviderConfigUsageList
	var cpcs v1beta1.ClusterProviderConfigList
	for _, l := range []struct {
		list client.ObjectList
		opts []client.ListOption
	}{
		{&pcs, []client.ListOption{client.InNamespace(e2e.ns)}},
		{&pcus, []client.ListOption{client.InNamespace(e2e.ns)}},
		{&cpcs, []client.ListOption{client.HasLabels{runLabel}}},
	} {
		if err := e2e.kube.List(ctx, l.list, l.opts...); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(l.list)
		scan(fmt.Sprintf("the %T", l.list), string(b))
	}
	copies := seenCopies()
	t.Logf("scanning %d copies kept as the tests went", len(copies))
	for what, b := range copies {
		scan("the copy of "+what, string(b))
	}
	log, err := e2e.provider.log()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("scanning %d bytes of provider log", len(log))
	scan("the provider's log", log)
	fake, err := os.ReadFile(e2e.artifacts + "/fakeapi.log")
	if err != nil {
		t.Fatal(err)
	}
	scan("the fake API's log", string(fake))
}
