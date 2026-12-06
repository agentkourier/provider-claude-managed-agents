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
//   - an environment variable VaultCredential with no networking. The API
//     refuses to create one, and keeps the networking an update leaves out,
//     so the provider would update it on every poll. Upstream's validator
//     that requires it never runs here. Networking with neither or both of
//     unrestricted and limited is refused too, as upstream would.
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
// variable auth sets no networking, in spec.forProvider or spec.initProvider,
// which Upjet merges. The API requires networking for an environment_variable
// credential: it refuses a create without it (400, auth.networking: Field
// required) and keeps it when an update leaves it out, so a spec without it
// would be planned as a change on every poll. Upstream's validator requiring
// it is a schema validator, which never runs here.
//
// It also refuses networking that, merged, sets neither or both of
// unrestricted and limited, which upstream's ExactlyOneOf validator would
// refuse; what the API does with either has not been checked.
//
// An environment variable only in spec.initProvider is checked until the
// object is created (has an external name, as checkSecretRefs counts it):
// after that Upjet takes initProvider-only fields from the object, which has
// networking, and sends no change.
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
	var field string
	switch {
	case forEnv != nil:
		field = "spec.forProvider.auth.environmentVariable"
	case initEnv != nil && !created(c):
		field = "spec.initProvider.auth.environmentVariable"
	default:
		return nil
	}
	var set, unrestricted, limited bool
	if forEnv != nil && forEnv.Networking != nil {
		set = true
		unrestricted = forEnv.Networking.Unrestricted != nil
		limited = forEnv.Networking.Limited != nil
	}
	if initEnv != nil && initEnv.Networking != nil {
		set = true
		unrestricted = unrestricted || initEnv.Networking.Unrestricted != nil
		limited = limited || initEnv.Networking.Limited != nil
	}
	const exactlyOne = "set exactly one: upstream requires it, and what the API does otherwise is unverified, " +
		"so nothing is sent until then"
	switch {
	case !set:
		return fmt.Errorf("VaultCredential %s/%s: %s sets no networking, in spec.forProvider or spec.initProvider; "+
			"the API requires networking for an environment variable credential, so nothing is sent until it is set "+
			"(networking.unrestricted, or networking.limited.allowedHosts)", c.GetNamespace(), c.GetName(), field)
	case !unrestricted && !limited:
		return fmt.Errorf("VaultCredential %s/%s: %s.networking sets neither unrestricted nor limited, in spec.forProvider "+
			"or spec.initProvider; %s", c.GetNamespace(), c.GetName(), field, exactlyOne)
	case unrestricted && limited:
		return fmt.Errorf("VaultCredential %s/%s: %s.networking sets both unrestricted and limited, across spec.forProvider "+
			"and spec.initProvider; %s", c.GetNamespace(), c.GetName(), field, exactlyOne)
	}
	return nil
}
