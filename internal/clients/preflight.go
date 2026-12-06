// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"fmt"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/managedagents/v1alpha1"
)

// WithPreflightChecks returns a terraform.SetupFn that runs setup and then
// refuses a managed resource that would send the API something it did not
// mean to:
//
//   - a ...SecretRef whose Secret does not exist, or lacks the key it names.
//     Upjet reads either as an empty string and sends it, so that a resource
//     whose Secret went first can still be deleted.
//   - a Skill file with no content. Upstream would refuse it naming `source`,
//     a field this provider does not have.
//   - an environment variable VaultCredential whose networking is missing,
//     sets neither or both of unrestricted and limited, or is limited with no
//     allowed hosts. Upstream's validators that refuse these never run here,
//     and what upstream sends instead is no networking, unrestricted alone,
//     or limited with no hosts (checkCredentialNetworking).
//
// Upjet calls the setup function from Connect, before it reads any Secret
// value and before Observe, Create, Update or Delete, so a refusal fails the
// reconcile with Synced=False and no API call. The checks run on every
// reconcile except a delete, and that includes Observe: a refused resource is
// not observed either, Observe-only (imported) resources included. A resource
// being deleted is not checked, so a deleted Secret never blocks removing it.
//
// Nothing watches Secrets on a managed resource's behalf, so a refused
// resource is retried on the reconciler's error backoff and then the poll
// interval, not when its Secret appears.
//
// Only a missing Secret or key is refused: a key that is present but empty is
// sent as the empty string it holds. A Secret deleted between this check and
// Upjet's own read, moments later in the same Connect, is still sent as "".
//
// The provider always runs with management policies enabled, so Upjet merges
// spec.initProvider into the parameters it sends; the Skill check reads the
// parameters the same way, and the networking check takes networking from
// either.
func WithPreflightChecks(setup terraform.SetupFn) terraform.SetupFn {
	return func(ctx context.Context, c client.Client, mg resource.Managed) (terraform.Setup, error) {
		ts, err := setup(ctx, c, mg)
		if err != nil {
			return terraform.Setup{}, err
		}
		if meta.WasDeleted(mg) {
			return ts, nil
		}
		if err := checkSkillFiles(mg); err != nil {
			return terraform.Setup{}, err
		}
		if err := checkCredentialNetworking(mg); err != nil {
			return terraform.Setup{}, err
		}
		if err := checkSecretRefs(ctx, c, mg); err != nil {
			return terraform.Setup{}, err
		}
		return ts, nil
	}
}

// checkSkillFiles refuses a Skill with a file that sets no content, in the
// parameters Upjet sends: spec.forProvider merged with spec.initProvider, as
// Upjet's getFrameworkExtendedParameters does with management policies
// enabled, which they always are.
// The CRD cannot require content: Upjet marks every nested forProvider field
// optional, as initProvider may supply it.
func checkSkillFiles(mg resource.Managed) error {
	s, ok := mg.(*v1alpha1.Skill)
	if !ok {
		return nil
	}
	params, err := s.GetMergedParameters(true)
	if err != nil {
		return fmt.Errorf("cannot read the files of Skill %s/%s: %w", s.GetNamespace(), s.GetName(), err)
	}
	files, _ := params["file"].([]any)
	for i, f := range files {
		file, _ := f.(map[string]any)
		if file["content"] == nil {
			path, _ := file["path"].(string)
			return fmt.Errorf("file %d (path %q) of Skill %s/%s sets no content; every file needs its text in content",
				i, path, s.GetNamespace(), s.GetName())
		}
	}
	return nil
}

// checkCredentialNetworking refuses a VaultCredential whose environment
// variable auth has networking that upstream's validators would refuse, which
// never run here, so that it is not sent as upstream would send it:
//
//   - no networking. The API requires it: a run against the real API saw it
//     refuse a create without it (400, auth.networking: Field required) and
//     keep it when an update sent null for it, so the credential was updated
//     on every poll.
//   - neither unrestricted nor limited. Upstream sends no networking, as if
//     it were missing.
//   - both. Upstream sends unrestricted alone and drops limited's allowed
//     hosts, so the secret could be sent to any host.
//   - limited with no allowed hosts, or an empty list. Upstream sends limited
//     with no hosts; what the API does with that is unverified.
//
// Until the object is created, networking from spec.forProvider and
// spec.initProvider counts together, as Upjet merges them. Once it is created
// (has an external name, as checkSecretRefs counts it), Upjet takes the
// fields only spec.initProvider declares from the object: forProvider's
// networking is judged alone, and when forProvider declares none but
// initProvider does, or the environment variable is only in initProvider,
// the networking is the object's and is not checked.
func checkCredentialNetworking(mg resource.Managed) error {
	c, ok := mg.(*v1alpha1.VaultCredential)
	if !ok {
		return nil
	}
	var forEnv *v1alpha1.EnvironmentVariableParameters
	if a := c.Spec.ForProvider.Auth; a != nil {
		forEnv = a.EnvironmentVariable
	}
	var initEnv *v1alpha1.EnvironmentVariableInitParameters
	if a := c.Spec.InitProvider.Auth; a != nil {
		initEnv = a.EnvironmentVariable
	}
	exists := created(c)
	var field string
	switch {
	case forEnv != nil:
		field = "spec.forProvider.auth.environmentVariable"
	case initEnv != nil && !exists:
		field = "spec.initProvider.auth.environmentVariable"
	default:
		return nil
	}
	var n networkingView
	if forEnv != nil {
		n.addFor(forEnv.Networking)
	}
	if initEnv != nil && initEnv.Networking != nil {
		if exists {
			if forEnv.Networking == nil {
				return nil
			}
		} else {
			n.addInit(initEnv.Networking)
		}
	}
	ns, name := c.GetNamespace(), c.GetName()
	switch {
	case !n.set:
		return fmt.Errorf("VaultCredential %s/%s: %s sets no networking, in spec.forProvider or spec.initProvider; "+
			"the API requires networking for an environment variable credential, so nothing is sent until it is set "+
			"(networking.unrestricted, or networking.limited.allowedHosts)", ns, name, field)
	case !n.unrestricted && !n.limited:
		return fmt.Errorf("VaultCredential %s/%s: %s.networking sets neither unrestricted nor limited; upstream then "+
			"sends no networking, which the API refuses on a create and leaves as it was on an update, so the credential "+
			"would be updated on every poll; nothing is sent until exactly one is set", ns, name, field)
	case n.unrestricted && n.limited:
		return fmt.Errorf("VaultCredential %s/%s: %s.networking sets both unrestricted and limited; upstream then "+
			"sends unrestricted alone and drops limited.allowedHosts, so the secret could be sent to any host; nothing "+
			"is sent until exactly one is set", ns, name, field)
	case n.limited && !n.hosts:
		return fmt.Errorf("VaultCredential %s/%s: %s.networking.limited sets no allowedHosts; upstream then sends "+
			"limited with no hosts, and what the API does with that is unverified; nothing is sent until allowedHosts "+
			"names at least one host", ns, name, field)
	}
	return nil
}

// networkingView is what a credential's networking declares, across
// spec.forProvider and spec.initProvider as Upjet merges them.
type networkingView struct {
	set, unrestricted, limited, hosts bool
}

func (v *networkingView) addFor(n *v1alpha1.EnvironmentVariableNetworkingParameters) {
	if n == nil {
		return
	}
	v.set = true
	v.unrestricted = v.unrestricted || n.Unrestricted != nil
	if n.Limited != nil {
		v.limited = true
		v.hosts = v.hosts || len(n.Limited.AllowedHosts) > 0
	}
}

func (v *networkingView) addInit(n *v1alpha1.EnvironmentVariableNetworkingInitParameters) {
	v.set = true
	v.unrestricted = v.unrestricted || n.Unrestricted != nil
	if n.Limited != nil {
		v.limited = true
		v.hosts = v.hosts || len(n.Limited.AllowedHosts) > 0
	}
}
