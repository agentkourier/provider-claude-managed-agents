// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package clients

import (
	"context"
	"fmt"
	"strings"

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
//   - an Agent whose multiagent sets both coordinator and multiagent20261001,
//     whose multiagent20261001 advisor, subagents, or workflows switch sets
//     both enabled and disabled, or whose webFetch or webSearch tool config
//     sets both allowedDomains and blockedDomains or an explicit empty list
//     for either.
//   - a VaultCredential whose auth sets more than one variant among
//     staticBearer, mcpOauth, and environmentVariable, or whose
//     environmentVariable omits secretName or secretValueWoSecretRef.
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
// whose Secret is removed reports it with nothing to write. The write-only
// checks (Agent multiagent and web tools, VaultCredential auth variants,
// environmentVariable required fields, and networking) are the exception:
// they skip a resource whose management policies allow neither Create nor
// Update, as those fields reach the API only in those calls and an
// Observe-only resource never sends them. A resource being deleted is not
// checked, so a deleted Secret never blocks removing it.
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
// parameters the same way. The write-only checks inspect spec.forProvider and
// spec.initProvider directly so they catch both per-block and merged
// conflicts, preserve the distinction between omitted and empty domain lists,
// and honor Upjet taking initProvider-only fields from state once an object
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
		if err := checkAgentPreflight(mg); err != nil {
			return terraform.Setup{}, err
		}
		if err := checkCredentialAuth(mg); err != nil {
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

// checkAgentPreflight refuses Agent specs that violate high-risk upstream
// schema validators Upjet never invokes: mutually exclusive multiagent modes
// or switches, and invalid webFetch/webSearch domain filters. It skips
// resources whose management policies allow neither Create nor Update.
func checkAgentPreflight(mg resource.Managed) error {
	a, ok := mg.(*v1alpha1.Agent)
	if !ok || !writes(a) {
		return nil
	}
	if err := checkAgentMultiagent(a); err != nil {
		return err
	}
	return checkAgentWebTools(a)
}

func checkAgentMultiagent(a *v1alpha1.Agent) error {
	forM := a.Spec.ForProvider.Multiagent
	initM := a.Spec.InitProvider.Multiagent
	if forM == nil && initM == nil {
		return nil
	}
	const forField, initField = "spec.forProvider.multiagent", "spec.initProvider.multiagent"
	prefix := fmt.Sprintf("Agent %s/%s: ", a.GetNamespace(), a.GetName())

	forCoord := forM != nil && forM.Coordinator != nil
	forM26 := forM != nil && forM.Multiagent20261001 != nil
	initCoord := initM != nil && initM.Coordinator != nil
	initM26 := initM != nil && initM.Multiagent20261001 != nil

	switch {
	case forCoord && forM26:
		return fmt.Errorf("%s%s sets both coordinator and multiagent20261001; nothing is sent until at most one is set",
			prefix, forField)
	case initCoord && initM26:
		return fmt.Errorf("%s%s sets both coordinator and multiagent20261001; nothing is sent until at most one is set",
			prefix, initField)
	case forCoord && initM26:
		return fmt.Errorf("%s%s.coordinator and %s.multiagent20261001 are both set; nothing is sent until at most one multiagent mode is set",
			prefix, forField, initField)
	case forM26 && initCoord:
		return fmt.Errorf("%s%s.multiagent20261001 and %s.coordinator are both set; nothing is sent until at most one multiagent mode is set",
			prefix, forField, initField)
	}

	var for26 *v1alpha1.Multiagent20261001Parameters
	if forM != nil {
		for26 = forM.Multiagent20261001
	}
	var init26 *v1alpha1.Multiagent20261001InitParameters
	if initM != nil {
		init26 = initM.Multiagent20261001
	}
	if for26 == nil && init26 == nil {
		return nil
	}

	switches := []struct {
		name                      string
		forEnabled, forDisabled   bool
		initEnabled, initDisabled bool
	}{
		{
			name:         "advisor",
			forEnabled:   for26 != nil && for26.Advisor != nil && for26.Advisor.Enabled != nil,
			forDisabled:  for26 != nil && for26.Advisor != nil && for26.Advisor.Disabled != nil,
			initEnabled:  init26 != nil && init26.Advisor != nil && init26.Advisor.Enabled != nil,
			initDisabled: init26 != nil && init26.Advisor != nil && init26.Advisor.Disabled != nil,
		},
		{
			name:         "subagents",
			forEnabled:   for26 != nil && for26.Subagents != nil && for26.Subagents.Enabled != nil,
			forDisabled:  for26 != nil && for26.Subagents != nil && for26.Subagents.Disabled != nil,
			initEnabled:  init26 != nil && init26.Subagents != nil && init26.Subagents.Enabled != nil,
			initDisabled: init26 != nil && init26.Subagents != nil && init26.Subagents.Disabled != nil,
		},
		{
			name:         "workflows",
			forEnabled:   for26 != nil && for26.Workflows != nil && for26.Workflows.Enabled != nil,
			forDisabled:  for26 != nil && for26.Workflows != nil && for26.Workflows.Disabled != nil,
			initEnabled:  init26 != nil && init26.Workflows != nil && init26.Workflows.Enabled != nil,
			initDisabled: init26 != nil && init26.Workflows != nil && init26.Workflows.Disabled != nil,
		},
	}
	for _, sw := range switches {
		forPath := forField + ".multiagent20261001." + sw.name
		initPath := initField + ".multiagent20261001." + sw.name
		switch {
		case sw.forEnabled && sw.forDisabled:
			return fmt.Errorf("%s%s sets both enabled and disabled; nothing is sent until at most one is set", prefix, forPath)
		case sw.initEnabled && sw.initDisabled:
			return fmt.Errorf("%s%s sets both enabled and disabled; nothing is sent until at most one is set", prefix, initPath)
		case sw.forEnabled && sw.initDisabled:
			return fmt.Errorf("%s%s.enabled and %s.disabled are both set; nothing is sent until at most one is set", prefix, forPath, initPath)
		case sw.forDisabled && sw.initEnabled:
			return fmt.Errorf("%s%s.disabled and %s.enabled are both set; nothing is sent until at most one is set", prefix, forPath, initPath)
		}
	}
	return nil
}

func checkAgentWebTools(a *v1alpha1.Agent) error {
	prefix := fmt.Sprintf("Agent %s/%s: ", a.GetNamespace(), a.GetName())
	for i, tool := range a.Spec.ForProvider.Tools {
		if tool.AgentToolset20260401 == nil {
			continue
		}
		for j, cfg := range tool.AgentToolset20260401.Configs {
			base := fmt.Sprintf("spec.forProvider.tools[%d].agentToolset20260401.configs[%d]", i, j)
			if cfg.WebFetch != nil {
				if err := checkWebDomains(prefix, base+".webFetch", cfg.WebFetch.AllowedDomains, cfg.WebFetch.BlockedDomains); err != nil {
					return err
				}
			}
			if cfg.WebSearch != nil {
				if err := checkWebDomains(prefix, base+".webSearch", cfg.WebSearch.AllowedDomains, cfg.WebSearch.BlockedDomains); err != nil {
					return err
				}
			}
		}
	}
	// Check initProvider tools on their own too (including elements past the
	// end of spec.forProvider.tools, which err on the safe side if the list
	// later shrinks or is recreated from initProvider).
	for i, tool := range a.Spec.InitProvider.Tools {
		if tool.AgentToolset20260401 == nil {
			continue
		}
		for j, cfg := range tool.AgentToolset20260401.Configs {
			base := fmt.Sprintf("spec.initProvider.tools[%d].agentToolset20260401.configs[%d]", i, j)
			if cfg.WebFetch != nil {
				if err := checkWebDomains(prefix, base+".webFetch", cfg.WebFetch.AllowedDomains, cfg.WebFetch.BlockedDomains); err != nil {
					return err
				}
			}
			if cfg.WebSearch != nil {
				if err := checkWebDomains(prefix, base+".webSearch", cfg.WebSearch.AllowedDomains, cfg.WebSearch.BlockedDomains); err != nil {
					return err
				}
			}
		}
	}
	// Upjet merges spec.forProvider.tools and spec.initProvider.tools by index,
	// so catch allowedDomains in one and blockedDomains in the other at the
	// same tool and config index.
	for i := 0; i < len(a.Spec.ForProvider.Tools) && i < len(a.Spec.InitProvider.Tools); i++ {
		forTS := a.Spec.ForProvider.Tools[i].AgentToolset20260401
		initTS := a.Spec.InitProvider.Tools[i].AgentToolset20260401
		if forTS == nil || initTS == nil {
			continue
		}
		for j := 0; j < len(forTS.Configs) && j < len(initTS.Configs); j++ {
			forBase := fmt.Sprintf("spec.forProvider.tools[%d].agentToolset20260401.configs[%d]", i, j)
			initBase := fmt.Sprintf("spec.initProvider.tools[%d].agentToolset20260401.configs[%d]", i, j)
			forCfg, initCfg := forTS.Configs[j], initTS.Configs[j]
			if forCfg.WebFetch != nil && initCfg.WebFetch != nil {
				if err := checkMergedWebDomains(prefix, forBase+".webFetch", initBase+".webFetch",
					forCfg.WebFetch.AllowedDomains, forCfg.WebFetch.BlockedDomains,
					initCfg.WebFetch.AllowedDomains, initCfg.WebFetch.BlockedDomains); err != nil {
					return err
				}
			}
			if forCfg.WebSearch != nil && initCfg.WebSearch != nil {
				if err := checkMergedWebDomains(prefix, forBase+".webSearch", initBase+".webSearch",
					forCfg.WebSearch.AllowedDomains, forCfg.WebSearch.BlockedDomains,
					initCfg.WebSearch.AllowedDomains, initCfg.WebSearch.BlockedDomains); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func checkWebDomains(prefix, path string, allowed, blocked []*string) error {
	if allowed != nil && len(allowed) == 0 {
		return fmt.Errorf("%s%s.allowedDomains is an empty list, which is omitted on serialization and would leave no domain restriction; list at least one domain or remove the field intentionally", prefix, path)
	}
	if blocked != nil && len(blocked) == 0 {
		return fmt.Errorf("%s%s.blockedDomains is an empty list, which is omitted on serialization and would leave no domain restriction; list at least one domain or remove the field intentionally", prefix, path)
	}
	if allowed != nil && blocked != nil {
		return fmt.Errorf("%s%s sets both allowedDomains and blockedDomains; nothing is sent until at most one is set", prefix, path)
	}
	return nil
}

func checkMergedWebDomains(prefix, forPath, initPath string, forAllowed, forBlocked, initAllowed, initBlocked []*string) error {
	if forAllowed != nil && initBlocked != nil {
		return fmt.Errorf("%s%s.allowedDomains and %s.blockedDomains are both set; nothing is sent until at most one is set",
			prefix, forPath, initPath)
	}
	if forBlocked != nil && initAllowed != nil {
		return fmt.Errorf("%s%s.blockedDomains and %s.allowedDomains are both set; nothing is sent until at most one is set",
			prefix, forPath, initPath)
	}
	return nil
}

// checkCredentialAuth refuses a VaultCredential whose auth sets more than one
// variant among staticBearer, mcpOauth, and environmentVariable (in
// spec.forProvider, spec.initProvider, or across both), or whose
// environmentVariable omits secretName or secretValueWoSecretRef. When only
// spec.initProvider declares environmentVariable and the object already exists,
// state owns it, matching checkCredentialNetworking. It skips resources whose
// management policies allow neither Create nor Update.
func checkCredentialAuth(mg resource.Managed) error {
	c, ok := mg.(*v1alpha1.VaultCredential)
	if !ok || !writes(c) {
		return nil
	}
	forAuth := c.Spec.ForProvider.Auth
	initAuth := c.Spec.InitProvider.Auth
	const forField, initField = "spec.forProvider.auth", "spec.initProvider.auth"
	prefix := fmt.Sprintf("VaultCredential %s/%s: ", c.GetNamespace(), c.GetName())

	var forVariants, initVariants []string
	if forAuth != nil {
		if forAuth.StaticBearer != nil {
			forVariants = append(forVariants, "staticBearer")
		}
		if forAuth.McpOauth != nil {
			forVariants = append(forVariants, "mcpOauth")
		}
		if forAuth.EnvironmentVariable != nil {
			forVariants = append(forVariants, "environmentVariable")
		}
	}
	if initAuth != nil {
		if initAuth.StaticBearer != nil {
			initVariants = append(initVariants, "staticBearer")
		}
		if initAuth.McpOauth != nil {
			initVariants = append(initVariants, "mcpOauth")
		}
		if initAuth.EnvironmentVariable != nil {
			initVariants = append(initVariants, "environmentVariable")
		}
	}
	if len(forVariants) > 1 {
		return fmt.Errorf("%s%s sets more than one auth variant (%s); nothing is sent until at most one is set",
			prefix, forField, strings.Join(forVariants, ", "))
	}
	if len(initVariants) > 1 {
		return fmt.Errorf("%s%s sets more than one auth variant (%s); nothing is sent until at most one is set",
			prefix, initField, strings.Join(initVariants, ", "))
	}
	if len(forVariants) == 1 && len(initVariants) == 1 && forVariants[0] != initVariants[0] {
		return fmt.Errorf("%s%s.%s and %s.%s are both set; nothing is sent until only one auth variant is set",
			prefix, forField, forVariants[0], initField, initVariants[0])
	}

	var forEnv *v1alpha1.EnvironmentVariableParameters
	if forAuth != nil {
		forEnv = forAuth.EnvironmentVariable
	}
	var initEnv *v1alpha1.EnvironmentVariableInitParameters
	if initAuth != nil {
		initEnv = initAuth.EnvironmentVariable
	}
	if forEnv == nil && initEnv == nil {
		return nil
	}
	if forEnv == nil && created(c) {
		return nil
	}

	hasName := (forEnv != nil && forEnv.SecretName != nil && *forEnv.SecretName != "") ||
		(initEnv != nil && initEnv.SecretName != nil && *initEnv.SecretName != "")
	// After the object exists, Upjet takes initProvider-only paths from state
	// and never sends initProvider's write-only secret reference (matching
	// secretRefs). Require secretValueWoSecretRef in spec.forProvider once
	// created when spec.forProvider declares environmentVariable.
	hasValue := (forEnv != nil && forEnv.SecretValueWoSecretRef != nil) ||
		(!created(c) && initEnv != nil && initEnv.SecretValueWoSecretRef != nil)
	if hasName && hasValue {
		return nil
	}
	field := forField + ".environmentVariable"
	if forEnv == nil {
		field = initField + ".environmentVariable"
	}
	var missing []string
	if !hasName {
		missing = append(missing, "secretName")
	}
	if !hasValue {
		missing = append(missing, "secretValueWoSecretRef")
	}
	return fmt.Errorf("%s%s omits %s (in spec.forProvider and spec.initProvider); nothing is sent until both secretName and secretValueWoSecretRef are set",
		prefix, field, strings.Join(missing, " and "))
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
