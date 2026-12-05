#!/usr/bin/env bash
# Copyright 2026 The Agent Kourier Authors
# SPDX-License-Identifier: Apache-2.0
#
# Regenerates config/schema.json and config/provider-metadata.yaml from the
# Terraform provider module go.mod resolves (the fork that exports the
# provider's constructor). It builds the provider binary from the module
# cache, asks Terraform for its schema through a dev_overrides CLI
# configuration (no registry download, no init), and scrapes the resource docs
# the module ships.
#
# Needs: go, and terraform at SCHEMA_TERRAFORM_VERSION on PATH. The schema's JSON
# differs between Terraform versions, so any other version is refused: a
# different one would make generate-check fail for everyone else.
set -euo pipefail

: "${SCHEMA_TERRAFORM_VERSION:?set SCHEMA_TERRAFORM_VERSION, the Terraform version the schema is dumped with}"

# No update or security-bulletin check against HashiCorp's checkpoint service.
export CHECKPOINT_DISABLE=1

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

module=github.com/anthropics/terraform-provider-anthropic
source_address=anthropics/anthropic

have=$(terraform version | sed -n '1s/^Terraform v//p')
if [[ "$have" != "$SCHEMA_TERRAFORM_VERSION" ]]; then
	echo "schema.sh: terraform is $have; the schema is dumped with $SCHEMA_TERRAFORM_VERSION" >&2
	exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The module's directory in the module cache, after go.mod's replace.
go mod download "$module"
dir=$(go list -m -f '{{if .Replace}}{{.Replace.Dir}}{{else}}{{.Dir}}{{end}}' "$module")
if [[ -z "$dir" || ! -d "$dir" ]]; then
	echo "schema.sh: cannot find $module in the module cache" >&2
	exit 1
fi

# Built inside the module, against its own go.sum.
mkdir -p "$work/bin"
(cd "$dir" && GOWORK=off GOFLAGS=-mod=readonly go build -o "$work/bin/terraform-provider-anthropic" .)

cat >"$work/dev.tfrc" <<EOF
provider_installation {
  dev_overrides {
    "$source_address" = "$work/bin"
  }
  direct {}
}
EOF
cat >"$work/main.tf" <<EOF
terraform {
  required_providers {
    anthropic = { source = "$source_address" }
  }
}
EOF

# dev_overrides prints a warning on stderr; only a failure matters.
TF_CLI_CONFIG_FILE="$work/dev.tfrc" TF_IN_AUTOMATION=1 \
	terraform -chdir="$work" providers schema -json >"$work/schema.json" 2>"$work/terraform.err" || {
	cat "$work/terraform.err" >&2
	exit 1
}
mv "$work/schema.json" config/schema.json

# The scraper opens its output without truncating it: remove it first.
rm -f config/provider-metadata.yaml
go tool scraper -n "$source_address" -r "$dir/docs/resources" -o config/provider-metadata.yaml

echo "schema.sh: config/schema.json and config/provider-metadata.yaml from $(go list -m -f '{{.Replace.Path}} {{.Replace.Version}}' "$module")"
