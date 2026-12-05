# provider-claude-managed-agents

A Crossplane provider for Claude Managed Agents, generated with [Upjet](https://github.com/crossplane/upjet) from
Anthropic's Terraform provider. It is not an Anthropic or Upbound product. Work in progress: not released yet.

It serves namespaced managed resources in `managedagents.anthropic.m.agentkourier.dev/v1alpha1`: `Agent`,
`Environment`, `Vault`, `VaultCredential`, `Skill` and `MemoryStore`.

## Development

Run `make` for the targets. Go is all most of them need; `golangci-lint`, `goimports` and Upjet's docs scraper are
`go tool` dependencies pinned in `go.mod`.

`make generate` regenerates everything under `apis/`, `internal/controller/`, `package/crds/` and
`examples-generated/`, and first `config/schema.json` and `config/provider-metadata.yaml` with `hack/schema.sh`. That
script builds the Terraform provider from the module `go.mod` names and dumps its schema with `terraform`, which must be
the version the `Makefile` sets in `TERRAFORM_VERSION`; Terraform runs only there, never in the provider.
`make generate-check` fails when the committed generated code differs from a fresh run.
