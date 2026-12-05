// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	xpresource "github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	ujresource "github.com/crossplane/upjet/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced"
	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
)

// fakeSecretValue is what the test Secrets hold; no message may quote it.
const fakeSecretValue = "fake-secret-value-0000"

// kinds are every managed resource the provider serves, empty.
func kinds() map[string]func() ujresource.Terraformed {
	return map[string]func() ujresource.Terraformed{
		"Agent":           func() ujresource.Terraformed { return &v1alpha1.Agent{} },
		"Environment":     func() ujresource.Terraformed { return &v1alpha1.Environment{} },
		"Vault":           func() ujresource.Terraformed { return &v1alpha1.Vault{} },
		"VaultCredential": func() ujresource.Terraformed { return &v1alpha1.VaultCredential{} },
		"Skill":           func() ujresource.Terraformed { return &v1alpha1.Skill{} },
		"MemoryStore":     func() ujresource.Terraformed { return &v1alpha1.MemoryStore{} },
	}
}

// withEveryRef returns a resource of kind whose spec.forProvider sets every
// Secret reference the kind's generated mapping lists (the first element of
// each list) to key "token" of Secret "creds", and the fields those
// references are at.
func withEveryRef(t *testing.T, newKind func() ujresource.Terraformed) (ujresource.Terraformed, []string) {
	t.Helper()
	mapping := newKind().GetConnectionDetailsMapping()
	obj := map[string]any{}
	paved := fieldpath.Pave(obj)
	var fields []string
	for _, jp := range mapping {
		f := "spec.forProvider." + strings.ReplaceAll(jp, "[*]", "[0]")
		if err := paved.SetValue(f, map[string]any{"name": "creds", "key": "token"}); err != nil {
			t.Fatalf("SetValue(%s) error = %v", f, err)
		}
		fields = append(fields, f)
	}
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	mg := newKind()
	if err := json.Unmarshal(b, mg); err != nil {
		t.Fatal(err)
	}
	mg.SetName("res")
	mg.SetNamespace("team-a")
	return mg, fields
}

func secretsClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := namespaced.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func secret(namespace, name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

// TestSecretRefCheckCoversEverySensitiveArgument sets every Secret reference
// each kind's generated mapping lists, so a sensitive argument added upstream
// is checked without a change here, and checks that a missing Secret or key
// is refused unless the resource is being deleted.
func TestSecretRefCheckCoversEverySensitiveArgument(t *testing.T) {
	var refsSeen int
	for kind, newKind := range kinds() {
		t.Run(kind, func(t *testing.T) {
			mg, fields := withEveryRef(t, newKind)
			refs, err := secretRefs(mg)
			if err != nil {
				t.Fatalf("secretRefs() error = %v", err)
			}
			if len(refs) != len(fields) {
				t.Fatalf("secretRefs() found %d references, want %d (one per mapped argument): %+v", len(refs), len(fields), refs)
			}
			refsSeen += len(refs)

			for _, tc := range []struct {
				name    string
				secrets []client.Object
				deleted bool
				// want is the text the error names for each field; empty
				// wants no error.
				want string
			}{
				{name: "no Secret", want: `names Secret "creds", which does not exist`},
				{name: "no key", secrets: []client.Object{secret("team-a", "creds", map[string]string{"other": fakeSecretValue})},
					want: `names key "token" of Secret "creds", which has no such key`},
				{name: "Secret in another namespace", secrets: []client.Object{secret("other-ns", "creds", map[string]string{"token": fakeSecretValue})},
					want: `names Secret "creds", which does not exist`},
				{name: "present", secrets: []client.Object{secret("team-a", "creds", map[string]string{"token": fakeSecretValue})}},
				{name: "present but empty", secrets: []client.Object{secret("team-a", "creds", map[string]string{"token": ""})}},
				{name: "no Secret, being deleted", deleted: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					mg := mg.DeepCopyObject().(ujresource.Terraformed)
					if tc.deleted {
						now := metav1.Now()
						mg.SetDeletionTimestamp(&now)
					}
					err := checkSecretRefs(context.Background(), secretsClient(t, tc.secrets...), mg)
					if tc.want == "" || len(fields) == 0 {
						if err != nil {
							t.Fatalf("checkSecretRefs() error = %v, want none", err)
						}
						return
					}
					if err == nil {
						t.Fatal("checkSecretRefs() = nil, want a refusal")
					}
					for _, f := range fields {
						if !strings.Contains(err.Error(), f+" "+tc.want) {
							t.Errorf("error does not say %q:\n%v", f+" "+tc.want, err)
						}
					}
					if strings.Contains(err.Error(), fakeSecretValue) {
						t.Errorf("error quotes the Secret's value: %v", err)
					}
				})
			}
		})
	}
	// The mapping is generated from upstream's sensitive flags; an empty one
	// everywhere would pass the loop above vacuously.
	if refsSeen < 10 {
		t.Errorf("only %d Secret references across all kinds; want at least the Agent's MCP URL and the VaultCredential's nine", refsSeen)
	}
}

// TestSecretRefCheckReadsInitProvider: a reference in spec.initProvider is
// read into the create's parameters too, so it is checked too.
func TestSecretRefCheckReadsInitProvider(t *testing.T) {
	c := &v1alpha1.VaultCredential{}
	c.SetName("res")
	c.SetNamespace("team-a")
	c.Spec.InitProvider.Auth = &v1alpha1.AuthInitParameters{StaticBearer: &v1alpha1.StaticBearerInitParameters{
		TokenWoSecretRef: &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: "creds"}, Key: "token"},
	}}
	err := checkSecretRefs(context.Background(), secretsClient(t), c)
	if err == nil || !strings.Contains(err.Error(), "spec.initProvider.auth.staticBearer.tokenWoSecretRef") {
		t.Fatalf("checkSecretRefs() error = %v, want it to name spec.initProvider.auth.staticBearer.tokenWoSecretRef", err)
	}
}

// TestWithSecretRefCheck: the check runs after the wrapped setup succeeds,
// and a setup error is returned as it is.
func TestWithSecretRefCheck(t *testing.T) {
	mg, _ := withEveryRef(t, kinds()["VaultCredential"])
	kube := secretsClient(t)
	setupErr := errors.New("no provider config")

	var called bool
	ok := func(context.Context, client.Client, xpresource.Managed) (terraform.Setup, error) {
		called = true
		return terraform.Setup{Configuration: terraform.ProviderConfiguration{"api_key": fakeKey}}, nil
	}
	if _, err := WithSecretRefCheck(ok)(context.Background(), kube, mg); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("setup with a missing Secret: error = %v, want the refusal", err)
	}
	if !called {
		t.Error("the wrapped setup did not run")
	}

	failing := func(context.Context, client.Client, xpresource.Managed) (terraform.Setup, error) {
		return terraform.Setup{}, setupErr
	}
	if _, err := WithSecretRefCheck(failing)(context.Background(), kube, mg); !errors.Is(err, setupErr) {
		t.Errorf("setup error = %v, want %v", err, setupErr)
	}

	kube = secretsClient(t, secret("team-a", "creds", map[string]string{"token": fakeSecretValue}))
	ts, err := WithSecretRefCheck(ok)(context.Background(), kube, mg)
	if err != nil {
		t.Fatalf("setup with every Secret present: error = %v", err)
	}
	if ts.Configuration["api_key"] != fakeKey {
		t.Errorf("setup = %+v, want the wrapped setup's", redacted(ts.Configuration))
	}
}
