# Contributing to provider-claude-managed-agents

Thanks for helping. This provider is prerelease software with one maintainer, so a short issue before a large change
saves both of us time.

## Before you start

- **Bugs and questions:** open an issue with the bug or question form. Redact API keys, Secret values and workspace
  identifiers.
- **Security problems:** do not open an issue. Follow [SECURITY.md](SECURITY.md).
- **Features and larger changes:** open an issue first. A new managed resource kind, a new Go module dependency, or a
  change to the generation config under `config/` needs agreement before code.

## Build and test

Use the Go version declared in [go.mod](go.mod). The Go tools the build needs (golangci-lint, goimports, Upjet's
scraper) are pinned in `go.mod` and run through `go tool`; the `crossplane` CLI that builds the package, and
govulncheck, are pinned in `tools/go.mod`, a module of its own because the CLI's dependencies do not fit the provider's
Kubernetes version.

```sh
make fmt lint test build
```

`make fmt lint test` cover `test/livecheck` too, a module of its own; its tests are offline. The livecheck itself
(`make livecheck`) runs the provider against the real API with the maintainer's key, before a release, and never in CI:
see [test/livecheck/README.md](test/livecheck/README.md).

`make` with no target lists every target. `make image xpkg` needs Docker. `make generate` needs Terraform at the
version the `Makefile` sets in `SCHEMA_TERRAFORM_VERSION`, and no other. `make lint-workflows` downloads the pinned
zizmor into `.cache/security-tools` (once; a later run reuses it).

## Pull requests

- The pull request template lists the checks to run and what to confirm.
- One concern per pull request. Split a change that mixes a fix, a refactor and a feature.
- Write the test first where you can.
- Use [Conventional Commits](https://www.conventionalcommits.org/) for commit messages and the pull request title, for
  example `fix(vault): keep the credential's secret reference on update`. Give the pull request the label its release
  note belongs under (`enhancement`, `bug`, `documentation`, `dependencies`, or `breaking-change` for a breaking
  change); [.github/release.yml](.github/release.yml) maps the labels to the release notes' sections.
- Opening a pull request asks the code owner in [.github/CODEOWNERS](.github/CODEOWNERS) for a review.
- Never commit a real API key or Secret. Test credentials are fake constants.

## Checks

A pull request merges into `main` only when these checks pass:

- From `ci`: `lint` (`make fmt` leaves no diff, `make lint`, `make test-scripts` and `make lint-workflows`),
  `generate-check` (`make generate-check` with the pinned Terraform), `test` (`make test`), `build`
  (`make build image xpkg`, and the package holds `package/`'s metadata and CRDs) and `e2e` (`make e2e` in a kind
  cluster).
- From `security`: `govulncheck`, `gitleaks` (a secret scan of the whole git history), and `trivy (linux-amd64)` and
  `trivy (linux-arm64)` (a vulnerability scan of the controller image built for each platform).

`make lint-workflows` audits `.github/workflows` with [zizmor](https://docs.zizmor.sh) and fails on any finding: a
`pull_request_target` or `workflow_run` trigger, a value an outsider controls expanded into a `run` step, a checkout
that keeps its credentials, a cache in the release workflow, or an action not pinned by a full commit SHA. It also
fails on a `zizmor: ignore` comment in a workflow and on `actions/cache` in `release.yml`, which zizmor's own
cache-poisoning audit misses in its `restore` form. `.github/zizmor.yml` is zizmor's policy.

## Conduct

Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).

## License

Contributions are made under the [Apache License 2.0](LICENSE), the project's license.
