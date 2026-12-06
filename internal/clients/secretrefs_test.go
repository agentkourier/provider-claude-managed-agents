// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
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
	// An environment variable credential needs networking, or the networking
	// check refuses it before the Secret references are read.
	const envVar = "spec.forProvider.auth.environmentVariable"
	if _, err := paved.GetValue(envVar); err == nil {
		if err := paved.SetValue(envVar+".networking.unrestricted", map[string]any{}); err != nil {
			t.Fatal(err)
		}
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
			refs, err := secretRefs(mg, false)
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
					_, err := WithPreflightChecks(okSetup)(context.Background(), secretsClient(t, tc.secrets...), mg)
					if tc.want == "" || len(fields) == 0 {
						if err != nil {
							t.Fatalf("setup error = %v, want none", err)
						}
						return
					}
					if err == nil {
						t.Fatal("setup succeeded, want a refusal")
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

// okSetup is a setup function that succeeds.
func okSetup(context.Context, client.Client, xpresource.Managed) (terraform.Setup, error) {
	return terraform.Setup{Configuration: terraform.ProviderConfiguration{"api_key": fakeKey}}, nil
}

func selector(name, key string) *xpv2.LocalSecretKeySelector {
	return &xpv2.LocalSecretKeySelector{LocalSecretReference: xpv2.LocalSecretReference{Name: name}, Key: key}
}

// TestSecretRefCheckInitProvider: a reference in spec.initProvider is read
// into the create's parameters, so it is checked until the object is created,
// unless spec.forProvider has its own reference for the attribute, which
// Upjet reads instead. Once the object exists Upjet takes the attributes only
// initProvider sets from state, so their Secrets may go.
func TestSecretRefCheckInitProvider(t *testing.T) {
	const initRef = "spec.initProvider.auth.staticBearer.tokenWoSecretRef"
	const forRef = "spec.forProvider.auth.staticBearer.tokenWoSecretRef"
	for _, tc := range []struct {
		name string
		// forName is the Secret forProvider's reference names; empty sets none.
		forName string
		mark    func(*v1alpha1.VaultCredential)
		secrets []client.Object
		// want is the field the refusal names; empty wants no error.
		want string
	}{
		{name: "not created", want: initRef},
		{name: "created", mark: func(c *v1alpha1.VaultCredential) { meta.SetExternalName(c, "vcrd_1") }},
		// The async connector's Create returns before the create runs, so the
		// annotation alone also follows a failed create.
		{name: "create succeeded annotation, no external name", want: initRef,
			mark: func(c *v1alpha1.VaultCredential) { meta.SetExternalCreateSucceeded(c, time.Now()) }},
		{name: "forProvider's Secret present", forName: "live",
			secrets: []client.Object{secret("team-a", "live", map[string]string{"token": fakeSecretValue})}},
		{name: "forProvider's Secret missing", forName: "live", want: forRef},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &v1alpha1.VaultCredential{}
			c.SetName("res")
			c.SetNamespace("team-a")
			c.Spec.InitProvider.Auth = &v1alpha1.AuthInitParameters{StaticBearer: &v1alpha1.StaticBearerInitParameters{
				TokenWoSecretRef: selector("first-token", "token"),
			}}
			if tc.forName != "" {
				c.Spec.ForProvider.Auth = &v1alpha1.AuthParameters{StaticBearer: &v1alpha1.StaticBearerParameters{
					TokenWoSecretRef: selector(tc.forName, "token"),
				}}
			}
			if tc.mark != nil {
				tc.mark(c)
			}
			_, err := WithPreflightChecks(okSetup)(context.Background(), secretsClient(t, tc.secrets...), c)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("setup error = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("setup error = %v, want a refusal naming %s", err, tc.want)
			}
			if tc.want == forRef && strings.Contains(err.Error(), initRef) {
				t.Errorf("error names the initProvider reference, which forProvider's replaces: %v", err)
			}
		})
	}
}

// TestCheckSkillFiles: a Skill file with no content is refused, naming its
// path and content, unless the Skill is being deleted; empty content is
// content. initProvider supplies content, as Upjet merges it.
func TestCheckSkillFiles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		files    []v1alpha1.FileParameters
		initFile []v1alpha1.FileInitParameters
		deleted  bool
		refused  bool
	}{
		{name: "content", files: []v1alpha1.FileParameters{{Path: new("s/SKILL.md"), Content: new("---\nname: s\n---\n")}}},
		{name: "empty content", files: []v1alpha1.FileParameters{{Path: new("s/SKILL.md"), Content: new("")}}},
		{name: "no content", refused: true, files: []v1alpha1.FileParameters{{Path: new("s/SKILL.md"), Content: new("x")}, {Path: new("s/token")}}},
		{name: "no content, being deleted", deleted: true, files: []v1alpha1.FileParameters{{Path: new("s/token")}}},
		{name: "content from initProvider, merged",
			files: []v1alpha1.FileParameters{{Path: new("s/SKILL.md")}}, initFile: []v1alpha1.FileInitParameters{{Content: new("x")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &v1alpha1.Skill{}
			s.SetName("res")
			s.SetNamespace("team-a")
			s.Spec.ForProvider.File = tc.files
			s.Spec.InitProvider.File = tc.initFile
			if tc.deleted {
				now := metav1.Now()
				s.SetDeletionTimestamp(&now)
			}
			_, err := WithPreflightChecks(okSetup)(context.Background(), secretsClient(t), s)
			if !tc.refused {
				if err != nil {
					t.Fatalf("setup error = %v, want none", err)
				}
				return
			}
			if err == nil {
				t.Fatal("setup succeeded, want a refusal")
			}
			for _, want := range []string{`"s/token"`, "no content"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to contain %s", err, want)
				}
			}
			if strings.Contains(err.Error(), "source") {
				t.Errorf("error names source, which the Skill does not have: %q", err)
			}
		})
	}
}

// TestCheckCredentialNetworking: an environment variable credential whose
// spec sets no networking, networking with neither or both of unrestricted
// and limited, or limited with no allowed hosts, is refused, naming the field,
// unless it is being deleted. Networking that spec.forProvider declares is
// judged on its own, before and after the object is created, as Upjet takes
// the fields only initProvider declares from the object once it exists; it
// is also judged merged with initProvider's, before and after, as the
// initProvider-only variant may be the object's. Networking only
// spec.initProvider declares counts until the object is created, and is not
// checked after.
func TestCheckCredentialNetworking(t *testing.T) {
	limited := &v1alpha1.EnvironmentVariableNetworkingParameters{
		Limited: &v1alpha1.NetworkingLimitedParameters{AllowedHosts: []*string{new("api.example.test")}},
	}
	const forField, initField = "spec.forProvider.auth.environmentVariable", "spec.initProvider.auth.environmentVariable"
	const missing, neither, both, noHosts = " sets no networking", ".networking sets neither unrestricted nor limited",
		".networking sets both unrestricted and limited", ".networking.limited sets no allowedHosts"
	unrestricted := &v1alpha1.EnvironmentVariableNetworkingParameters{Unrestricted: &v1alpha1.NetworkingUnrestrictedParameters{}}
	for _, tc := range []struct {
		name    string
		forEnv  *v1alpha1.EnvironmentVariableParameters
		initEnv *v1alpha1.EnvironmentVariableInitParameters
		bearer  bool // spec.forProvider.auth is a static bearer token instead
		created bool
		deleted bool
		// want is what the refusal says; empty wants no error.
		want string
		// own: the refusal says forProvider's networking must be complete
		// on its own.
		own bool
	}{
		{name: "limited", forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"), Networking: limited}},
		{name: "unrestricted", forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"), Networking: unrestricted}},
		{name: "no networking", forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E")}, want: forField + missing},
		{name: "no networking, created", forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E")},
			created: true, want: forField + missing},
		{name: "empty networking", want: forField + neither, forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"),
			Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{}}},
		{name: "empty networking, created", created: true, want: forField + neither,
			forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"), Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{}}},
		{name: "empty networking, being deleted", deleted: true,
			forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"), Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{}}},
		{name: "both", want: forField + both, forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"),
			Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{Unrestricted: unrestricted.Unrestricted, Limited: limited.Limited}}},
		{name: "both, one from initProvider, merged", want: forField + both,
			forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"), Networking: limited},
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
				Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{}}}},
		{name: "limited without allowedHosts", want: forField + noHosts, forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"),
			Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{Limited: &v1alpha1.NetworkingLimitedParameters{}}}},
		{name: "limited with empty allowedHosts", want: forField + noHosts, forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"),
			Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{Limited: &v1alpha1.NetworkingLimitedParameters{AllowedHosts: []*string{}}}}},
		{name: "limited, allowedHosts only in initProvider", want: forField + noHosts, own: true,
			forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"),
				Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{Limited: &v1alpha1.NetworkingLimitedParameters{}}},
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
				Limited: &v1alpha1.NetworkingLimitedInitParameters{AllowedHosts: []*string{new("api.example.test")}}}}},
		{name: "limited, allowedHosts only in initProvider, created", created: true, want: forField + noHosts, own: true,
			forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"),
				Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{Limited: &v1alpha1.NetworkingLimitedParameters{}}},
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
				Limited: &v1alpha1.NetworkingLimitedInitParameters{AllowedHosts: []*string{new("api.example.test")}}}}},
		// Judged merged after the create too: initProvider's unrestricted
		// is taken from an object that holds it, and upstream would send
		// unrestricted alone on every update.
		{name: "both, one from initProvider, created", created: true, want: forField + both,
			forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"), Networking: limited},
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
				Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{}}}},
		{name: "only in initProvider, limited without allowedHosts", want: initField + noHosts,
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{SecretName: new("E"), Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
				Limited: &v1alpha1.NetworkingLimitedInitParameters{}}}},
		{name: "empty networking, the variant from initProvider, created", created: true, want: forField + neither, own: true,
			forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"), Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{}},
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
				Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{}}}},
		{name: "no networking in forProvider, initProvider's empty one, created", created: true,
			forEnv:  &v1alpha1.EnvironmentVariableParameters{SecretName: new("E")},
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{}}},
		{name: "empty networking, the variant from initProvider", want: forField + neither, own: true,
			forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E"), Networking: &v1alpha1.EnvironmentVariableNetworkingParameters{}},
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
				Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{}}}},
		{name: "no networking, being deleted", forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E")},
			deleted: true},
		{name: "networking from initProvider, merged", forEnv: &v1alpha1.EnvironmentVariableParameters{SecretName: new("E")},
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{
				Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{}}}},
		{name: "only in initProvider, no networking", initEnv: &v1alpha1.EnvironmentVariableInitParameters{SecretName: new("E")},
			want: initField + missing},
		{name: "only in initProvider, no networking, created", created: true,
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{SecretName: new("E")}},
		{name: "only in initProvider, empty networking", want: initField + neither,
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{SecretName: new("E"), Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{}}},
		{name: "only in initProvider, empty networking, created", created: true,
			initEnv: &v1alpha1.EnvironmentVariableInitParameters{SecretName: new("E"), Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{}}},
		{name: "only in initProvider, networking", initEnv: &v1alpha1.EnvironmentVariableInitParameters{SecretName: new("E"),
			Networking: &v1alpha1.EnvironmentVariableNetworkingInitParameters{Unrestricted: &v1alpha1.NetworkingUnrestrictedInitParameters{}}}},
		{name: "static bearer", bearer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &v1alpha1.VaultCredential{}
			c.SetName("res")
			c.SetNamespace("team-a")
			if tc.forEnv != nil {
				c.Spec.ForProvider.Auth = &v1alpha1.AuthParameters{EnvironmentVariable: tc.forEnv}
			}
			if tc.bearer {
				c.Spec.ForProvider.Auth = &v1alpha1.AuthParameters{StaticBearer: &v1alpha1.StaticBearerParameters{}}
			}
			if tc.initEnv != nil {
				c.Spec.InitProvider.Auth = &v1alpha1.AuthInitParameters{EnvironmentVariable: tc.initEnv}
			}
			if tc.created {
				meta.SetExternalName(c, "vcrd_1")
			}
			if tc.deleted {
				now := metav1.Now()
				c.SetDeletionTimestamp(&now)
			}
			_, err := WithPreflightChecks(okSetup)(context.Background(), secretsClient(t), c)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("setup error = %v, want none", err)
				}
				return
			}
			if err == nil {
				t.Fatal("setup succeeded, want a refusal")
			}
			wants := []string{tc.want, "team-a/res"}
			switch {
			case strings.HasSuffix(tc.want, missing):
				wants = append(wants, "the API requires networking")
			case strings.HasSuffix(tc.want, both):
				wants = append(wants, "sends unrestricted alone", "any host")
			case strings.HasSuffix(tc.want, neither):
				wants = append(wants, "sends no networking", "every poll")
			case strings.HasSuffix(tc.want, noHosts):
				wants = append(wants, "unverified")
			}
			if tc.own {
				wants = append(wants, "must be complete on its own")
			}
			for _, want := range wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to contain %q", err, want)
				}
			}
		})
	}
}

// TestSecretRefEmptyKey: a reference whose key is present but empty names the
// Secret's "" key, as Upjet reads it, and is refused when the Secret has no
// such key; a reference with no key field takes the whole Secret.
func TestSecretRefEmptyKey(t *testing.T) {
	c := &v1alpha1.VaultCredential{}
	c.SetName("res")
	c.SetNamespace("team-a")
	c.Spec.ForProvider.Auth = &v1alpha1.AuthParameters{StaticBearer: &v1alpha1.StaticBearerParameters{
		TokenWoSecretRef: selector("creds", ""),
	}}
	kube := secretsClient(t, secret("team-a", "creds", map[string]string{"token": fakeSecretValue}))
	_, err := WithPreflightChecks(okSetup)(context.Background(), kube, c)
	if err == nil || !strings.Contains(err.Error(), `names key "" of Secret "creds", which has no such key`) {
		t.Fatalf("setup error = %v, want a refusal of the empty key", err)
	}

	kube = secretsClient(t, secret("team-a", "creds", map[string]string{"": fakeSecretValue}))
	if _, err := WithPreflightChecks(okSetup)(context.Background(), kube, c); err != nil {
		t.Errorf("setup with the Secret's \"\" key present: error = %v, want none", err)
	}

	if got := selectorRefs("f", map[string]any{"name": "creds"}); len(got) != 1 || !got[0].whole {
		t.Errorf("selectorRefs() of a reference with no key = %+v, want one whole-Secret reference", got)
	}
}

// TestSecretRefCheckAgentInitProvider checks the initProvider/forProvider
// counterpart lookup index by index on a list: an initProvider MCP server URL
// is skipped where forProvider's server at the same index has its own
// reference, and checked where it has none.
func TestSecretRefCheckAgentInitProvider(t *testing.T) {
	a := &v1alpha1.Agent{}
	a.SetName("res")
	a.SetNamespace("team-a")
	a.Spec.ForProvider.McpServers = []v1alpha1.McpServersParameters{
		{URL: &v1alpha1.URLParameters{Name: new("docs"), URLSecretRef: selector("live", "url")}},
		{URL: &v1alpha1.URLParameters{Name: new("tickets")}},
	}
	a.Spec.InitProvider.McpServers = []v1alpha1.McpServersInitParameters{
		{URL: &v1alpha1.URLInitParameters{URLSecretRef: selector("gone", "url")}},
		{URL: &v1alpha1.URLInitParameters{URLSecretRef: selector("gone", "url")}},
	}
	kube := secretsClient(t, secret("team-a", "live", map[string]string{"url": fakeSecretValue}))
	_, err := WithPreflightChecks(okSetup)(context.Background(), kube, a)
	if err == nil {
		t.Fatal("setup succeeded, want a refusal of initProvider's second server")
	}
	if want := `spec.initProvider.mcpServers[1].url.urlSecretRef names Secret "gone"`; !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want it to say %s", err, want)
	}
	if strings.Contains(err.Error(), "spec.initProvider.mcpServers[0]") {
		t.Errorf("error names initProvider's first server, which forProvider's reference replaces: %v", err)
	}
}

// TestWithPreflightChecks: the checks run after the wrapped setup succeeds,
// and a setup error is returned as it is.
func TestWithPreflightChecks(t *testing.T) {
	mg, _ := withEveryRef(t, kinds()["VaultCredential"])
	kube := secretsClient(t)
	setupErr := errors.New("no provider config")

	var called bool
	ok := func(ctx context.Context, c client.Client, mg xpresource.Managed) (terraform.Setup, error) {
		called = true
		return okSetup(ctx, c, mg)
	}
	if _, err := WithPreflightChecks(ok)(context.Background(), kube, mg); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("setup with a missing Secret: error = %v, want the refusal", err)
	}
	if !called {
		t.Error("the wrapped setup did not run")
	}

	failing := func(context.Context, client.Client, xpresource.Managed) (terraform.Setup, error) {
		return terraform.Setup{}, setupErr
	}
	if _, err := WithPreflightChecks(failing)(context.Background(), kube, mg); !errors.Is(err, setupErr) {
		t.Errorf("setup error = %v, want %v", err, setupErr)
	}

	kube = secretsClient(t, secret("team-a", "creds", map[string]string{"token": fakeSecretValue}))
	ts, err := WithPreflightChecks(ok)(context.Background(), kube, mg)
	if err != nil {
		t.Fatalf("setup with every Secret present: error = %v", err)
	}
	if ts.Configuration["api_key"] != fakeKey {
		t.Errorf("setup = %+v, want the wrapped setup's", redacted(ts.Configuration))
	}
}
