<!--
Title: a Conventional Commit, for example `fix(vault): keep the credential's secret reference on update`.
One concern per pull request. A new managed resource kind, a new Go module dependency or a change to the generation
config (config/) needs an agreed issue first. See CONTRIBUTING.md.
-->

## What and why

<!-- What changes, and the problem it solves. Link the issue: "Closes #123". -->

## How it was tested

<!-- The commands you ran and what they showed. Say what you could not test. -->

- [ ] `make fmt lint test build`
- [ ] Generated code changed: `make generate` (Terraform at the Makefile's `SCHEMA_TERRAFORM_VERSION`), and the result committed
- [ ] Package or image changed: `make image xpkg`
- [ ] Workflows changed: `make lint-workflows`
- [ ] End-to-end, if the change needs a cluster: `make e2e`

## Checklist

- [ ] Tests cover the change, written first where possible.
- [ ] Every statement of behaviour the docs gain or change was checked against the code, not copied from another page.
- [ ] No real API key, Secret or workspace identifier in code, tests, fixtures or this description.
