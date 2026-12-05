// Copyright 2026 The Agent Kourier Authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"

	ujconfig "github.com/crossplane/upjet/v2/pkg/config"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

const (
	skillFile         = "file"
	skillFileSource   = "source"
	skillFileContent  = "content"
	skillSourceSHA256 = "source_sha256"
)

// configureSkill takes a Skill file's `source` out of the API and refuses it.
//
// Upstream reads `source`, a path, from the local disk when it plans and when
// it uploads. Inside the provider that disk is the provider pod's, which holds
// its ServiceAccount token, and any namespace that may write a Skill could
// have the provider upload a file of its choosing to an API it names. A file's
// content is given as `content`.
//
// Without `source` in the schema, the generated types cannot carry it, so
// Upjet never passes it to upstream, and a manifest that sets it is refused
// by the API server's field validation or pruned. source_sha256, upstream's
// record of the hashes of such files, goes with it. The injector refuses a
// `source` in the parameters as well, should the field ever come back.
//
// The CRD cannot require a file's content: Upjet marks every nested
// forProvider field optional, since initProvider may supply it
// (pkg/types/builder.go, addParameterField). A file left without content is
// refused before any request by the provider's pre-flight check
// (internal/clients, WithPreflightChecks), which unlike an injector is
// skipped on delete.
func configureSkill(r *ujconfig.Resource) {
	if file, ok := r.TerraformResource.Schema[skillFile]; ok {
		if elem, ok := file.Elem.(*schema.Resource); ok {
			delete(elem.Schema, skillFileSource)
			if content, ok := elem.Schema[skillFileContent]; ok {
				content.Description = "The file's content as UTF-8 text."
			}
		}
	}
	delete(r.TerraformResource.Schema, skillSourceSHA256)
	if r.MetaResource != nil {
		// The generated docs take an argument's text from the scraped docs
		// as well as from the schema; the scraped text names source too.
		delete(r.MetaResource.ArgumentDocs, skillFileContent)
	}
	r.TerraformConfigurationInjector = chainInjectors(refuseSkillFileSource, r.TerraformConfigurationInjector)
}

// refuseSkillFileSource is a ConfigurationInjector that refuses a Skill whose
// parameters (tfMap, spec.forProvider merged with spec.initProvider) set
// `source` on any file. Upjet runs injectors in Connect
// (getFrameworkExtendedParameters), before it plans or calls the API, so the
// refusal ends in Synced=False and nothing is read from disk.
func refuseSkillFileSource(_ map[string]any, tfMap map[string]any) error {
	files, _ := tfMap[skillFile].([]any)
	for _, f := range files {
		file, _ := f.(map[string]any)
		if v, ok := file[skillFileSource]; ok && v != nil {
			path, _ := file["path"].(string)
			return fmt.Errorf("skill file %q sets %s, which this provider refuses: it would read a file from the provider's own disk; give the file's text as %s",
				path, skillFileSource, skillFileContent)
		}
	}
	return nil
}

// chainInjectors returns a ConfigurationInjector that runs each non-nil
// injector in order and stops at the first error. A resource has one
// injector, so each concern adds its own to the chain instead of replacing
// the one already set.
func chainInjectors(injectors ...ujconfig.ConfigurationInjector) ujconfig.ConfigurationInjector {
	return func(jsonMap map[string]any, tfMap map[string]any) error {
		for _, inject := range injectors {
			if inject == nil {
				continue
			}
			if err := inject(jsonMap, tfMap); err != nil {
				return err
			}
		}
		return nil
	}
}
