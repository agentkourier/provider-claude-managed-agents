// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package controller

import (
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/crossplane/upjet/v2/pkg/controller"

	agent "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced/managedagents/agent"
	deployment "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced/managedagents/deployment"
	environment "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced/managedagents/environment"
	memorystore "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced/managedagents/memorystore"
	skill "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced/managedagents/skill"
	vault "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced/managedagents/vault"
	vaultcredential "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced/managedagents/vaultcredential"
	providerconfig "github.com/agentkourier/provider-claude-managed-agents/internal/controller/namespaced/providerconfig"
)

// Setup creates all controllers with the supplied logger and adds them to
// the supplied manager.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	for _, setup := range []func(ctrl.Manager, controller.Options) error{
		agent.Setup,
		deployment.Setup,
		environment.Setup,
		memorystore.Setup,
		skill.Setup,
		vault.Setup,
		vaultcredential.Setup,
		providerconfig.Setup,
	} {
		if err := setup(mgr, o); err != nil {
			return err
		}
	}
	return nil
}

// SetupGated creates all controllers with the supplied logger and adds them to
// the supplied manager gated.
func SetupGated(mgr ctrl.Manager, o controller.Options) error {
	for _, setup := range []func(ctrl.Manager, controller.Options) error{
		agent.SetupGated,
		deployment.SetupGated,
		environment.SetupGated,
		memorystore.SetupGated,
		skill.SetupGated,
		vault.SetupGated,
		vaultcredential.SetupGated,
		providerconfig.SetupGated,
	} {
		if err := setup(mgr, o); err != nil {
			return err
		}
	}
	return nil
}

// SetupWebhookWithManager registers conversion webhooks for all resource kinds in the group.
func SetupWebhookWithManager(mgr ctrl.Manager) error {
	for _, setup := range []func(ctrl.Manager) error{
		agent.SetupWebhookWithManager,
		deployment.SetupWebhookWithManager,
		environment.SetupWebhookWithManager,
		memorystore.SetupWebhookWithManager,
		skill.SetupWebhookWithManager,
		vault.SetupWebhookWithManager,
		vaultcredential.SetupWebhookWithManager,
		providerconfig.SetupWebhookWithManager,
	} {
		if err := setup(mgr); err != nil {
			return err
		}
	}
	return nil
}
