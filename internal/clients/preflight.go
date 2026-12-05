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
// managementPolicies is whether the controllers run with management policies
// enabled, in which case Upjet merges spec.initProvider into the parameters it
// sends; the Skill check reads the parameters the same way.
func WithPreflightChecks(setup terraform.SetupFn, managementPolicies bool) terraform.SetupFn {
	return func(ctx context.Context, c client.Client, mg resource.Managed) (terraform.Setup, error) {
		ts, err := setup(ctx, c, mg)
		if err != nil {
			return terraform.Setup{}, err
		}
		if meta.WasDeleted(mg) {
			return ts, nil
		}
		if err := checkSkillFiles(mg, managementPolicies); err != nil {
			return terraform.Setup{}, err
		}
		if err := checkSecretRefs(ctx, c, mg); err != nil {
			return terraform.Setup{}, err
		}
		return ts, nil
	}
}

// checkSkillFiles refuses a Skill with a file that sets no content, in the
// parameters Upjet sends: spec.forProvider, merged with spec.initProvider when
// mergeInit is set, as Upjet's getFrameworkExtendedParameters does when
// management policies are enabled.
// The CRD cannot require content: Upjet marks every nested forProvider field
// optional, as initProvider may supply it.
func checkSkillFiles(mg resource.Managed, mergeInit bool) error {
	s, ok := mg.(*v1alpha1.Skill)
	if !ok {
		return nil
	}
	params, err := s.GetMergedParameters(mergeInit)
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
