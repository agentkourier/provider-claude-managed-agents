// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"fmt"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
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
//     or limited with no hosts. Networking declared in both spec.forProvider
//     and spec.initProvider is refused too (checkCredentialNetworking).
//
// Upjet calls the setup function from Connect, before it reads any Secret
// value and before Observe, Create, Update or Delete, so a refusal fails the
// reconcile with Synced=False and no API call. The checks run on every
// reconcile except a delete, and that includes Observe: a refused resource is
// not observed either, Observe-only (imported) resources included, so one
// whose Secret is removed reports it with nothing to write. The networking
// check is the exception: it skips a resource whose management policies allow
// neither Create nor Update, as networking reaches the API only in those
// calls and an Observe-only resource never sends it. A resource being deleted
// is not checked, so a deleted Secret never blocks removing it.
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
// parameters the same way. The networking check reads the two apart, as
// Upjet takes what only initProvider declares from the object once it
// exists.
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
		if err := checkDeploymentResources(mg); err != nil {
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
// It also refuses networking declared in both spec.forProvider and
// spec.initProvider. Upjet merges the two for the create, but once the
// object exists (has an external name, as checkSecretRefs counts it) it
// takes every path only initProvider declares from the object
// (preserveInitProviderExclusiveParams): a variant forProvider leaves out, or
// an allowed host at an index past the end of forProvider's list. So
// narrowing forProvider's hosts below initProvider's would never be sent, and
// forProvider's limited with initProvider's unrestricted would be sent as
// both, which upstream sends as unrestricted alone.
//
// Networking declared in one of them is judged on its own before and after
// the create: spec.forProvider's is sent by every create and update, and
// spec.initProvider's by a create, including one after the object vanished
// (deleted out of band, or adopted under a wrong external name), when Upjet
// creates it again. Networking declared in neither is refused, except when
// only spec.initProvider declares the environment variable and the object
// exists: then Upjet takes the whole environment variable from the object,
// networking included, so an object whose networking is set only on the API
// can be adopted.
//
// The check runs only when the management policies allow Create or Update,
// as networking reaches the API only in those calls.
func checkCredentialNetworking(mg resource.Managed) error {
	c, ok := mg.(*v1alpha1.VaultCredential)
	if !ok || !writes(c) {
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
	const forField, initField = "spec.forProvider.auth.environmentVariable", "spec.initProvider.auth.environmentVariable"
	what := func(field string) string {
		return fmt.Sprintf("VaultCredential %s/%s: %s", c.GetNamespace(), c.GetName(), field)
	}
	forSet := forEnv != nil && forEnv.Networking != nil
	initSet := initEnv != nil && initEnv.Networking != nil
	switch {
	case forSet && initSet:
		return fmt.Errorf("%s.networking and %s.networking are both set; once the object exists, what only "+
			"spec.initProvider declares (a variant, or allowed hosts past the end of spec.forProvider's list) is taken "+
			"from the object, so a change to spec.forProvider's networking might never be sent; nothing is sent until "+
			"you declare networking in only one of them", what(forField), initField)
	case forSet:
		n := forEnv.Networking
		var hosts []*string
		if n.Limited != nil {
			hosts = n.Limited.AllowedHosts
		}
		return checkNetworking(what(forField), n.Unrestricted != nil, n.Limited != nil, hosts)
	case initSet:
		n := initEnv.Networking
		var hosts []*string
		if n.Limited != nil {
			hosts = n.Limited.AllowedHosts
		}
		return checkNetworking(what(initField), n.Unrestricted != nil, n.Limited != nil, hosts)
	case forEnv != nil:
		return missingNetworking(what(forField))
	case initEnv != nil && !created(c):
		return missingNetworking(what(initField))
	}
	return nil
}

// missingNetworking returns the refusal of an environment variable, named by
// what, with networking in neither spec.forProvider nor spec.initProvider.
func missingNetworking(what string) error {
	return fmt.Errorf("%s sets no networking, in spec.forProvider or spec.initProvider; the API requires networking "+
		"for an environment variable credential, so nothing is sent until it is set (networking.unrestricted, or "+
		"networking.limited.allowedHosts)", what)
}

// checkNetworking returns the refusal of the networking of the environment
// variable named by what, which declares unrestricted, limited and limited's
// allowed hosts as given, or nil if it is not refused.
func checkNetworking(what string, unrestricted, limited bool, hosts []*string) error {
	switch {
	case !unrestricted && !limited:
		return fmt.Errorf("%s.networking sets neither unrestricted nor limited; upstream then sends no networking, which "+
			"the API refuses on a create and leaves as it was on an update, so the credential would be updated on every "+
			"poll; nothing is sent until exactly one is set", what)
	case unrestricted && limited:
		return fmt.Errorf("%s.networking sets both unrestricted and limited; upstream then sends unrestricted alone and "+
			"drops limited.allowedHosts, so the secret could be sent to any host; nothing is sent until exactly one is "+
			"set", what)
	case limited && len(hosts) == 0:
		return fmt.Errorf("%s.networking.limited sets no allowedHosts; upstream then sends limited with no hosts, and "+
			"what the API does with that is unverified; nothing is sent until allowedHosts names at least one host", what)
	}
	return nil
}

// checkDeploymentResources refuses a Deployment that declares a GitHub
// repository authorizationTokenWoSecretRef in spec.initProvider.resources.
// Upstream replaces the entire resources list on every update, and once the
// object exists Upjet takes initProvider-only paths from state, where
// write-only secrets are never stored; any later update would send resources
// without the token and drop it.
func checkDeploymentResources(mg resource.Managed) error {
	d, ok := mg.(*v1alpha1.Deployment)
	if !ok || !writes(d) {
		return nil
	}
	for i, res := range d.Spec.InitProvider.Resources {
		if res.GithubRepository != nil && res.GithubRepository.AuthorizationTokenWoSecretRef != nil {
			return fmt.Errorf("deployment %s/%s: spec.initProvider.resources[%d].githubRepository sets authorizationTokenWoSecretRef; "+
				"upstream replaces the entire resources list on every update and initProvider-only write-only secrets are not kept in state after create, "+
				"so a later update would drop the token; declare resources in spec.forProvider instead",
				d.GetNamespace(), d.GetName(), i)
		}
	}
	return nil
}

// writes reports whether mg's management policies let crossplane-runtime
// create or update the external object. internal/controller/lateinit has the
// same helper; that package imports this one, so it is repeated here rather
// than shared.
func writes(mg resource.Managed) bool {
	for _, a := range mg.GetManagementPolicies() {
		if a == xpv2.ManagementActionAll || a == xpv2.ManagementActionCreate || a == xpv2.ManagementActionUpdate {
			return true
		}
	}
	return false
}
