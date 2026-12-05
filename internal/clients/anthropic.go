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

	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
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
// in-process Terraform provider from the managed resource's provider config.
func TerraformSetupBuilder() terraform.SetupFn {
	return func(ctx context.Context, c client.Client, mg resource.Managed) (terraform.Setup, error) {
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
	}
}

// terraformConfiguration turns the credentials JSON into the Terraform
// provider's configuration. Its errors never quote the input: it holds the
// API key.
func terraformConfiguration(data []byte) (terraform.ProviderConfiguration, error) {
	var creds credentials
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&creds); err != nil {
		return nil, credentialsError(err)
	}
	if dec.More() {
		return nil, errors.New("cannot parse credentials: more than one JSON value")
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
// json.SyntaxError's message quotes the character it stopped at.
func credentialsError(err error) error {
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
	// What remains names an unknown key, or reports truncated input; neither
	// quotes a value.
	return fmt.Errorf("cannot parse credentials: %w", err)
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
	obj, err := c.Scheme().New(v1beta1.SchemeGroupVersion.WithKind(ref.Kind))
	if err != nil {
		return nil, fmt.Errorf("unknown provider config kind %q: %w", ref.Kind, err)
	}
	pcObj, ok := obj.(client.Object)
	if !ok {
		return nil, fmt.Errorf("provider config kind %q is not an object", ref.Kind)
	}
	// The namespace is ignored for the cluster-scoped ClusterProviderConfig.
	if err := c.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: m.GetNamespace()}, pcObj); err != nil {
		return nil, fmt.Errorf("cannot get referenced %s: %w", ref.Kind, err)
	}

	var spec v1beta1.ProviderConfigSpec
	switch pc := pcObj.(type) {
	case *v1beta1.ProviderConfig:
		spec = pc.Spec
		// A namespaced ProviderConfig reads its Secret from the managed
		// resource's namespace, whatever its secretRef says.
		if spec.Credentials.SecretRef != nil {
			spec.Credentials.SecretRef.Namespace = m.GetNamespace()
		}
	case *v1beta1.ClusterProviderConfig:
		spec = pc.Spec
	default:
		return nil, fmt.Errorf("unknown provider config kind %q", ref.Kind)
	}
	if err := resource.NewProviderConfigUsageTracker(c, &v1beta1.ProviderConfigUsage{}).Track(ctx, m); err != nil {
		return nil, fmt.Errorf("cannot track provider config usage: %w", err)
	}
	return &spec, nil
}
