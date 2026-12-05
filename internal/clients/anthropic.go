// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

// Package clients configures the in-process Terraform provider for each
// managed resource from the ProviderConfig or ClusterProviderConfig it names.
package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/upjet/v2/pkg/terraform"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/anthropics/terraform-provider-anthropic/xpprovider"

	"github.com/agentkourier/provider-claude-managed-agents/apis/namespaced/v1beta1"
	"github.com/agentkourier/provider-claude-managed-agents/config"
)

// OrganizationUnchecked is the organization_id the Terraform provider takes
// to skip its organization check, which costs an identity request each time
// it is configured.
const OrganizationUnchecked = "unchecked"

// credentials is the JSON a ProviderConfig's Secret key holds.
type credentials struct {
	// APIKey is the workspace API key. Required.
	APIKey string `json:"api_key"`
	// OrganizationID is the organization's UUID. When set, the Terraform
	// provider stops if the key belongs to another organization. Optional;
	// absent or empty sends OrganizationUnchecked.
	OrganizationID string `json:"organization_id"`
	// BaseURL overrides the API's address, for a fake API in tests. Optional.
	BaseURL string `json:"base_url"`
}

// TerraformSetupBuilder returns the terraform.SetupFn that configures the
// in-process Terraform provider from the managed resource's provider config,
// and runs WithPreflightChecks. managementPolicies is whether the controllers
// run with management policies enabled.
func TerraformSetupBuilder(managementPolicies bool) terraform.SetupFn {
	return WithPreflightChecks(func(ctx context.Context, c client.Client, mg resource.Managed) (terraform.Setup, error) {
		pcSpec, err := resolveProviderConfig(ctx, c, mg)
		if err != nil {
			return terraform.Setup{}, fmt.Errorf("cannot resolve provider config: %w", err)
		}
		data, err := resource.CommonCredentialExtractor(ctx, pcSpec.Credentials.Source, c, pcSpec.Credentials.CommonCredentialSelectors)
		if err != nil {
			return terraform.Setup{}, fmt.Errorf("cannot extract credentials: %w", err)
		}
		cfg, err := terraformConfiguration(data)
		if err != nil {
			return terraform.Setup{}, err
		}
		return terraform.Setup{
			Configuration:     cfg,
			FrameworkProvider: xpprovider.GetProvider(config.TerraformProviderVersion),
		}, nil
	}, managementPolicies)
}

// terraformConfiguration turns the credentials JSON into the Terraform
// provider's configuration. Its errors never quote the input: it holds the
// API key.
func terraformConfiguration(data []byte) (terraform.ProviderConfiguration, error) {
	var creds credentials
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&creds); err != nil {
		return nil, credentialsError(err, dec.InputOffset())
	}
	// Anything after the object, even a stray } or ], is refused: More()
	// would miss those.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("cannot parse credentials: trailing data after the JSON object (at byte %d)", dec.InputOffset())
	}
	if creds.APIKey == "" {
		return nil, errors.New("credentials have no api_key")
	}
	cfg := terraform.ProviderConfiguration{
		"api_key":         creds.APIKey,
		"organization_id": OrganizationUnchecked,
	}
	if creds.OrganizationID != "" {
		cfg["organization_id"] = creds.OrganizationID
	}
	if creds.BaseURL != "" {
		cfg["base_url"] = creds.BaseURL
	}
	return cfg, nil
}

// credentialsError describes a decoding error without the input's bytes: a
// json.SyntaxError's message quotes the character it stopped at, and an
// unknown field's quotes the key. offset is where decoding stopped.
func credentialsError(err error, offset int64) error {
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return fmt.Errorf("cannot parse credentials: not valid JSON (at byte %d)", syntaxErr.Offset)
	}
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) {
		if typeErr.Field == "" {
			return errors.New("cannot parse credentials: not a JSON object")
		}
		return fmt.Errorf("cannot parse credentials: %s must be a string, not a JSON %s", typeErr.Field, typeErr.Value)
	}
	if errors.Is(err, io.EOF) {
		return errors.New("cannot parse credentials: empty")
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.New("cannot parse credentials: the JSON ends early")
	}
	// encoding/json has no error type for a key DisallowUnknownFields
	// refuses, and its message quotes the key.
	if strings.HasPrefix(err.Error(), "json: unknown field ") {
		return fmt.Errorf("cannot parse credentials: unknown field at byte %d; the keys are api_key, organization_id and base_url", offset)
	}
	return errors.New("cannot parse credentials")
}

func resolveProviderConfig(ctx context.Context, c client.Client, mg resource.Managed) (*v1beta1.ProviderConfigSpec, error) {
	m, ok := mg.(resource.ModernManaged)
	if !ok {
		return nil, errors.New("resource is not a namespaced managed resource")
	}
	ref := m.GetProviderConfigReference()
	if ref == nil {
		return nil, errors.New("no providerConfigRef provided")
	}

	var spec v1beta1.ProviderConfigSpec
	switch ref.Kind {
	case v1beta1.ProviderConfigKind:
		pc := &v1beta1.ProviderConfig{}
		if err := c.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: m.GetNamespace()}, pc); err != nil {
			return nil, fmt.Errorf("cannot get referenced %s: %w", ref.Kind, err)
		}
		spec = pc.Spec
		// A namespaced ProviderConfig is its namespace's to write. Reading
		// the provider pod's environment or files would hand the namespace
		// whatever they hold; only a ClusterProviderConfig may.
		switch src := spec.Credentials.Source; src {
		case xpv2.CredentialsSourceEnvironment, xpv2.CredentialsSourceFilesystem:
			return nil, fmt.Errorf("%s %s/%s: credentials source %s reads the provider's own environment or files, which only a %s may do; use source Secret",
				ref.Kind, m.GetNamespace(), ref.Name, src, v1beta1.ClusterProviderConfigKind)
		}
		// It reads its Secret from the managed resource's namespace,
		// whatever its secretRef says.
		if spec.Credentials.SecretRef != nil {
			spec.Credentials.SecretRef.Namespace = m.GetNamespace()
		}
	case v1beta1.ClusterProviderConfigKind:
		pc := &v1beta1.ClusterProviderConfig{}
		if err := c.Get(ctx, types.NamespacedName{Name: ref.Name}, pc); err != nil {
			return nil, fmt.Errorf("cannot get referenced %s: %w", ref.Kind, err)
		}
		spec = pc.Spec
	default:
		return nil, fmt.Errorf("unknown provider config kind %q", ref.Kind)
	}
	if err := resource.NewProviderConfigUsageTracker(c, &v1beta1.ProviderConfigUsage{}).Track(ctx, m); err != nil {
		return nil, fmt.Errorf("cannot track provider config usage: %w", err)
	}
	return &spec, nil
}
