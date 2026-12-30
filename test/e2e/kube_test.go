// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
)

// managedLists returns an empty list of each managed resource kind.
func managedLists() []client.ObjectList {
	return []client.ObjectList{
		&v1alpha1.AgentList{}, &v1alpha1.DeploymentList{}, &v1alpha1.EnvironmentList{}, &v1alpha1.VaultList{},
		&v1alpha1.VaultCredentialList{}, &v1alpha1.SkillList{}, &v1alpha1.MemoryStoreList{},
	}
}

// items returns a managed resource list's items.
func items(l client.ObjectList) []xpresource.Managed {
	var out []xpresource.Managed
	switch l := l.(type) {
	case *v1alpha1.AgentList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.DeploymentList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.EnvironmentList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.VaultList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.VaultCredentialList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.SkillList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *v1alpha1.MemoryStoreList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	}
	return out
}

// setupNamespace makes the run's namespace, the Secret in it that points at
// the fake, and the ClusterProviderConfig named after the namespace that
// reads it, which every managed resource names (spec). The fake's address is
// base_url, which the provider accepts only from a ClusterProviderConfig.
func setupNamespace(ctx context.Context, kube client.Client, ns, apiURL string) error {
	creds, err := json.Marshal(map[string]string{"api_key": fakeAPIKey, "base_url": apiURL})
	if err != nil {
		return err
	}
	objs := []client.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{runLabel: "true"}}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: credsSecret, Namespace: ns},
			StringData: map[string]string{"credentials": string(creds)},
		},
		&v1beta1.ClusterProviderConfig{
			ObjectMeta: metav1.ObjectMeta{Name: ns, Labels: map[string]string{runLabel: "true"}},
			Spec:       secretCredentials(ns, credsSecret),
		},
	}
	for _, o := range objs {
		if err := kube.Create(ctx, o); err != nil {
			return fmt.Errorf("creating %T %s: %w", o, o.GetName(), err)
		}
	}
	return nil
}

// secretCredentials is a provider config's spec that reads its credentials
// from the credentials key of the Secret ns/name.
func secretCredentials(ns, name string) v1beta1.ProviderConfigSpec {
	return v1beta1.ProviderConfigSpec{Credentials: v1beta1.ProviderCredentials{
		Source: xpv2.CredentialsSourceSecret,
		CommonCredentialSelectors: xpv2.CommonCredentialSelectors{SecretRef: &xpv2.SecretKeySelector{
			SecretReference: xpv2.SecretReference{Name: name, Namespace: ns}, Key: "credentials",
		}},
	}}
}

// tokenSecretObject returns the Secret name in ns that the credential named
// name reads its token and MCP URL from.
func tokenSecretObject(ns, name, token string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		StringData: map[string]string{"token": token, "url": credentialMCPURL(name)},
	}
}

// eventually calls cond every second until it returns true or timeout
// passes, then fails the test with cond's last description.
func eventually(t *testing.T, timeout time.Duration, what string, cond func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for {
		ok, desc := cond()
		if ok {
			return
		}
		last = desc
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s; last: %s", timeout, what, last)
		}
		time.Sleep(time.Second)
	}
}

func key(mg client.Object) client.ObjectKey { return client.ObjectKeyFromObject(mg) }

// create creates mg and returns it, retrying when the API server times out
// (kind's etcd does under load). A retry that finds the object made by the
// attempt that timed out takes it.
func create[T client.Object](t *testing.T, mg T) T {
	t.Helper()
	ctx := context.Background()
	var err error
	for attempt := range 5 {
		err = e2e.kube.Create(ctx, mg)
		switch {
		case err == nil:
			return mg
		case attempt > 0 && kerrors.IsAlreadyExists(err):
			get(t, mg)
			return mg
		case kerrors.IsTimeout(err) || kerrors.IsServerTimeout(err) || kerrors.IsInternalError(err) ||
			kerrors.IsTooManyRequests(err) || strings.Contains(err.Error(), "request timed out"):
			t.Logf("creating %s: %v; retrying", mg.GetName(), err)
			time.Sleep(2 * time.Second)
		default:
			t.Fatalf("creating %s: %v", mg.GetName(), err)
		}
	}
	t.Fatalf("creating %s: %v", mg.GetName(), err)
	return mg
}

func get(t *testing.T, mg client.Object) {
	t.Helper()
	if err := e2e.kube.Get(context.Background(), key(mg), mg); err != nil {
		t.Fatalf("getting %s: %v", mg.GetName(), err)
	}
	record(mg)
}

// seen holds the last copy the tests read of every managed resource, and the
// events about each one deleted, so noSecretLeaks also scans what a scenario
// has since deleted.
var seen = struct {
	sync.Mutex
	copies map[string][]byte
}{copies: map[string][]byte{}}

// record keeps a copy of obj, as JSON, under its type and name.
func record(obj client.Object) {
	recordAs(fmt.Sprintf("%T %s", obj, obj.GetName()), obj)
}

func recordAs(what string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	seen.Lock()
	defer seen.Unlock()
	seen.copies[what] = b
}

// seenCopies returns what record kept, by what it was.
func seenCopies() map[string][]byte {
	seen.Lock()
	defer seen.Unlock()
	return maps.Clone(seen.copies)
}

// change applies mutate to the latest copy of mg and updates it, retrying
// on a conflict with the provider's own writes.
func change(t *testing.T, mg client.Object, mutate func()) {
	t.Helper()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := e2e.kube.Get(context.Background(), key(mg), mg); err != nil {
			return err
		}
		mutate()
		return e2e.kube.Update(context.Background(), mg)
	})
	if err != nil {
		t.Fatalf("updating %s: %v", mg.GetName(), err)
	}
}

// remove deletes mg, after keeping its last copy and the events about it for
// noSecretLeaks.
func remove(t *testing.T, mg client.Object) {
	t.Helper()
	ctx := context.Background()
	if err := e2e.kube.Get(ctx, key(mg), mg); err == nil {
		record(mg)
	}
	var l corev1.EventList
	if err := e2e.kube.List(ctx, &l, client.InNamespace(mg.GetNamespace())); err == nil {
		for _, e := range l.Items {
			if e.InvolvedObject.Name == mg.GetName() {
				recordAs("event "+e.Name, e)
			}
		}
	}
	if err := e2e.kube.Delete(ctx, mg); err != nil {
		t.Fatalf("deleting %s: %v", mg.GetName(), err)
	}
}

// conditions describes mg's conditions for a failure message.
func conditions(mg xpresource.Managed) string {
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(mg)
	if err != nil {
		return err.Error()
	}
	status, _ := u["status"].(map[string]any)
	b, _ := json.Marshal(status["conditions"])
	return string(b)
}

// ready waits until mg is Ready and Synced with an external name, and
// returns the name.
func ready(t *testing.T, mg xpresource.Managed) string {
	t.Helper()
	eventually(t, 3*time.Minute, mg.GetName()+" Ready and Synced", func() (bool, string) {
		if err := e2e.kube.Get(context.Background(), key(mg), mg); err != nil {
			return false, err.Error()
		}
		record(mg)
		ok := mg.GetCondition(xpv2.TypeReady).Status == corev1.ConditionTrue &&
			mg.GetCondition(xpv2.TypeSynced).Status == corev1.ConditionTrue && externalName(mg) != ""
		return ok, conditions(mg) + " external-name=" + externalName(mg)
	})
	return externalName(mg)
}

func externalName(mg client.Object) string { return mg.GetAnnotations()["crossplane.io/external-name"] }

// gone waits until mg no longer exists.
func gone(t *testing.T, mg xpresource.Managed) {
	t.Helper()
	eventually(t, 2*time.Minute, mg.GetName()+" gone", func() (bool, string) {
		err := e2e.kube.Get(context.Background(), key(mg), mg)
		if kerrors.IsNotFound(err) {
			return true, ""
		}
		if err != nil {
			return false, err.Error()
		}
		return false, conditions(mg)
	})
}

// settle waits for three polls of the object and fails if any request other
// than a GET named it meanwhile. The three GETs must span two poll intervals,
// so the reads a write sets off at once do not pass for three polls, and the
// writes are counted again after one more GET, which catches an update the
// third poll made.
func settle(t *testing.T, id string) {
	t.Helper()
	start := time.Now()
	reads, writes := e2e.api.ObjectReads(id), e2e.api.ObjectWrites(id)
	eventually(t, 3*poll+time.Minute, fmt.Sprintf("three polls of %s", id), func() (bool, string) {
		got := e2e.api.ObjectReads(id) - reads
		return got >= 3 && time.Since(start) >= 2*poll, fmt.Sprintf("%d GETs in %s", got, time.Since(start).Round(time.Second))
	})
	polls(t, id, 1)
	if got := e2e.api.ObjectWrites(id) - writes; got != 0 {
		t.Errorf("%s: %d writes across three polls, want 0; requests: %v", id, got, requestsFor(id))
	}
}

// polls waits until the object has been read n more times: n polls of an
// object nothing else reads.
func polls(t *testing.T, id string, n int) {
	t.Helper()
	reads := e2e.api.ObjectReads(id)
	eventually(t, time.Duration(n)*poll+time.Minute, fmt.Sprintf("%d more polls of %s", n, id), func() (bool, string) {
		got := e2e.api.ObjectReads(id) - reads
		return got >= n, fmt.Sprintf("%d GETs", got)
	})
}

// requestsFor returns the fake's log records for one object, for failure
// messages.
func requestsFor(id string) []string {
	var out []string
	for _, r := range e2e.api.Requests() {
		if r.ID == id {
			out = append(out, r.String())
		}
	}
	return out
}

// events returns the events about the object named name in the run's
// namespace.
func events(t *testing.T, name string) []corev1.Event {
	t.Helper()
	var l corev1.EventList
	if err := e2e.kube.List(context.Background(), &l, client.InNamespace(e2e.ns)); err != nil {
		t.Fatalf("listing events: %v", err)
	}
	var out []corev1.Event
	for _, e := range l.Items {
		if e.InvolvedObject.Name == name {
			out = append(out, e)
		}
	}
	return out
}
