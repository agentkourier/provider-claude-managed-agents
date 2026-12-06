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

// DefaultBaseURL is the API's address, as the Go SDK's own default
// (option.WithEnvironmentProduction) gives it. The provider sends it as
// base_url whenever the credentials name none: given no base_url, the
// Terraform provider and the SDK would each take ANTHROPIC_BASE_URL from the
// provider's process environment, and send the API key and every Secret
// value there.
const DefaultBaseURL = "https://api.anthropic.com/"

// credentials is the JSON a ProviderConfig's Secret key holds.
type credentials struct {
	// APIKey is the workspace API key. Required.
	APIKey string `json:"api_key"`
	// OrganizationID is the organization's UUID. When set, the Terraform
	// provider stops if the key belongs to another organization. Optional;
	// absent or empty sends OrganizationUnchecked.
	OrganizationID string `json:"organization_id"`
	// BaseURL overrides the API's address, for a fake API in tests. Optional;
	// absent or empty sends DefaultBaseURL. Accepted only from a
	// ClusterProviderConfig.
	BaseURL string `json:"base_url"`
}

// TerraformSetupBuilder returns the terraform.SetupFn that configures the
// in-process Terraform provider from the managed resource's provider config,
// and runs WithPreflightChecks.
func TerraformSetupBuilder() terraform.SetupFn {
	return WithPreflightChecks(func(ctx context.Context, c client.Client, mg resource.Managed) (terraform.Setup, error) {
		pc, err := resolveProviderConfig(ctx, c, mg)
		if err != nil {
			return terraform.Setup{}, fmt.Errorf("cannot resolve provider config: %w", err)
		}
		data, err := resource.CommonCredentialExtractor(ctx, pc.spec.Credentials.Source, c, pc.spec.Credentials.CommonCredentialSelectors)
		if err != nil {
			return terraform.Setup{}, fmt.Errorf("cannot extract credentials: %w", err)
		}
		creds, err := parseCredentials(data)
		if err != nil {
			return terraform.Setup{}, err
		}
		// A namespaced ProviderConfig is its namespace's to write, and
		// base_url says where the API key and every Secret value go. Its
		// error names the field, never the URL: it can hold userinfo.
		if pc.namespaced() && creds.BaseURL != "" {
			return terraform.Setup{}, fmt.Errorf("%s: credentials set base_url, which is accepted only from a %s; remove it, or name a %s",
				pc, v1beta1.ClusterProviderConfigKind, v1beta1.ClusterProviderConfigKind)
		}
		return terraform.Setup{
			Configuration:     creds.terraformConfiguration(),
			FrameworkProvider: xpprovider.GetProvider(config.TerraformProviderVersion),
		}, nil
	})
}

// parseCredentials reads the credentials JSON. Its errors never quote the
// input: it holds the API key.
func parseCredentials(data []byte) (credentials, error) {
	var creds credentials
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&creds); err != nil {
		return credentials{}, credentialsError(err, dec.InputOffset())
	}
	// Anything after the object, even a stray } or ], is refused: More()
	// would miss those.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return credentials{}, fmt.Errorf("cannot parse credentials: trailing data after the JSON object (at byte %d)", dec.InputOffset())
	}
	if creds.APIKey == "" {
		return credentials{}, errors.New("credentials have no api_key")
	}
	return creds, nil
}

// terraformConfiguration is the Terraform provider's configuration. It always
// sets base_url, so the provider's process environment never chooses where
// requests go.
func (c credentials) terraformConfiguration() terraform.ProviderConfiguration {
	cfg := terraform.ProviderConfiguration{
		"api_key":         c.APIKey,
		"organization_id": OrganizationUnchecked,
		"base_url":        DefaultBaseURL,
	}
	if c.OrganizationID != "" {
		cfg["organization_id"] = c.OrganizationID
	}
	if c.BaseURL != "" {
		cfg["base_url"] = c.BaseURL
	}
	return cfg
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

// providerConfig is the provider config a managed resource names, resolved.
type providerConfig struct {
	// kind is ProviderConfig or ClusterProviderConfig.
	kind string
	// namespace is a ProviderConfig's namespace; empty for a
	// ClusterProviderConfig.
	namespace, name string
	spec            v1beta1.ProviderConfigSpec
}

// namespaced reports whether it is a namespaced ProviderConfig, which its
// namespace writes, rather than a ClusterProviderConfig.
func (p *providerConfig) namespaced() bool { return p.kind == v1beta1.ProviderConfigKind }

// String names it for an error message, as "ProviderConfig ns/name" or
// "ClusterProviderConfig name".
func (p *providerConfig) String() string {
	if p.namespace == "" {
		return p.kind + " " + p.name
	}
	return p.kind + " " + p.namespace + "/" + p.name
}

func resolveProviderConfig(ctx context.Context, c client.Client, mg resource.Managed) (*providerConfig, error) {
	m, ok := mg.(resource.ModernManaged)
	if !ok {
		return nil, errors.New("resource is not a namespaced managed resource")
	}
	ref := m.GetProviderConfigReference()
	if ref == nil {
		return nil, errors.New("no providerConfigRef provided")
	}

	out := &providerConfig{kind: ref.Kind, name: ref.Name}
	switch ref.Kind {
	case v1beta1.ProviderConfigKind:
		pc := &v1beta1.ProviderConfig{}
		if err := c.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: m.GetNamespace()}, pc); err != nil {
			return nil, fmt.Errorf("cannot get referenced %s: %w", ref.Kind, err)
		}
		out.namespace, out.spec = m.GetNamespace(), pc.Spec
		// A namespaced ProviderConfig is its namespace's to write. Reading
		// the provider pod's environment or files would hand the namespace
		// whatever they hold; only a ClusterProviderConfig may.
		switch src := out.spec.Credentials.Source; src {
		case xpv2.CredentialsSourceEnvironment, xpv2.CredentialsSourceFilesystem:
			return nil, fmt.Errorf("%s: credentials source %s reads the provider's own environment or files, which only a %s may do; use source Secret",
				out, src, v1beta1.ClusterProviderConfigKind)
		}
		// It reads its Secret from the managed resource's namespace,
		// whatever its secretRef says.
		if out.spec.Credentials.SecretRef != nil {
			out.spec.Credentials.SecretRef.Namespace = m.GetNamespace()
		}
	case v1beta1.ClusterProviderConfigKind:
		pc := &v1beta1.ClusterProviderConfig{}
		if err := c.Get(ctx, types.NamespacedName{Name: ref.Name}, pc); err != nil {
			return nil, fmt.Errorf("cannot get referenced %s: %w", ref.Kind, err)
		}
		out.spec = pc.Spec
	default:
		return nil, fmt.Errorf("unknown provider config kind %q", ref.Kind)
	}
	if err := resource.NewProviderConfigUsageTracker(c, &v1beta1.ProviderConfigUsage{}).Track(ctx, m); err != nil {
		return nil, fmt.Errorf("cannot track provider config usage: %w", err)
	}
	return out, nil
}
