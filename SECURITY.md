# Security policy

## Report a vulnerability

Report suspected vulnerabilities privately through GitHub: on the repository's
[Security tab](https://github.com/agentkourier/provider-claude-managed-agents/security), choose "Report a
vulnerability" ([open a report](https://github.com/agentkourier/provider-claude-managed-agents/security/advisories/new)).
The report is visible only to you and the maintainer, and the fix can be coordinated in a private security advisory.
If you cannot use GitHub, email [security@agentkourier.dev](mailto:security@agentkourier.dev) instead. Do not
disclose a suspected vulnerability in a public issue or pull request before a fix and disclosure date have been
agreed with the maintainer.

Include the affected version or commit, the Crossplane version, the impact, and steps to reproduce. Use fake
credentials and redact API keys, Secret values and workspace identifiers. Ask for a secure transfer method before
sending material that cannot be redacted.

## Who handles reports

Travis Bickford, GitHub [@tbickford](https://github.com/tbickford), is the current security response maintainer. He
triages reports, coordinates fixes and releases, and agrees disclosure timing with the reporter.

The response targets are an acknowledgement within three business days and a triage update within seven business
days. These are targets, not a staffed support SLA. Fix timing depends on impact, exploitability, and whether a
dependency needs a fix.

## Supported versions

Until the first stable release, security fixes are developed on `main`; prereleases are for evaluation and have no
separate backport commitment. After the first stable release, security fixes target the latest release series.

## Fixes and disclosure

The maintainer confirms the affected versions and impact privately, prepares a fix and a regression test, and
coordinates a release and disclosure date with the reporter. A report that affects a dependency (Upjet, Crossplane's
runtime, or the Anthropic Terraform provider this provider is generated from) is coordinated with that project's
maintainers, and still needs an assessment of its impact here.

Disclosures state the affected and fixed versions, impact, mitigations, and any upgrade steps. Reporter credit is
included only with the reporter's consent.

## Release vulnerability policy

Every platform of a release's controller image must pass the vulnerability scan (`hack/security/scan-image.sh`) before
anything is pushed. High and critical findings block publication, including findings without an available fix, and so
does a scanner failure. The only exception is a finding listed in `.trivyignore.yaml` under the rules below. The scan
loads no Trivy config file and refuses to run with any `TRIVY_*` environment variable set other than `TRIVY_BIN`, so
neither can hide a finding. Do not disable scanning or ignore a finding any other way to cut a release. The scanned
image is the released one: after the multi-platform push, the release requires each platform image's layers to equal
those of the image it scanned, and stops before the package is pushed or anything is signed if they differ.

A signature identifies the release workflow that signed an artifact. It does not certify that the artifact has no
vulnerabilities. Verify signatures, install by digest, and assess scan results against your own deployment.

### Ignoring a finding

Trivy reports a vulnerability in a Go module, the standard library included, whether or not the provider's code
reaches it. Such a finding can be ignored by adding an entry to `.trivyignore.yaml` in a pull request. Each entry
needs all of:

- `id`: the finding's ID as Trivy reports it (`CVE-`, `GHSA-` or `GO-`). A `GO-` ID must equal `govulncheck.id`.
- `statement`: the reason the finding does not affect the provider.
- `govulncheck`: the evidence that the code does not reach the vulnerable symbol: the Go vulnerability ID (`id`,
  `GO-YYYY-NNNN`), the result (`result`: `not called` when the vulnerable package is imported but no vulnerable
  symbol is called, `not imported` when the module is required but the vulnerable package is not imported), and the
  date govulncheck was run (`checked`, not in the future).
- `expired_at`: a date (`YYYY-MM-DD`) after today and no more than 90 days after `checked`, so no more than 90 days
  away.
- `purls`: a non-empty list of the Go packages the entry applies to, each `pkg:golang/<module path>` with an optional
  `@<version>` (`pkg:golang/stdlib` for the standard library).

`purls` narrows each entry to Go packages through Trivy's purl matching: Trivy ignores the finding only in a package
whose purl matches one in the list. Trivy applies an entry to a finding whose package has no purl at all, so the
review still checks that the entry's scope is what it claims. `paths`, globs that narrow an entry to some files, is
allowed too. Any other key fails: Trivy skips a key it does not know, so a misspelt `expired_at` would never expire.
Only findings in Go code may be ignored: a finding govulncheck cannot speak to, such as one in the base image, has no
evidence to give.

`hack/security/check-trivyignore.sh` enforces these rules. It fails on an entry that lacks a field or breaks a rule
above, on a purl not of that form, on a path Trivy could not parse, on malformed YAML, a second YAML document or a
top-level key other than `vulnerabilities`, and on an ignore file whose name does not end in `.yaml` or `.yml`. An
empty or absent file passes. The check verifies that the evidence is there and well formed, not that it is true; the
pull request's review does that. It runs in `make test-scripts`, part of the `lint` check, and in `scan-image.sh`
before Trivy, which then does not scan if the check fails.

The scan hands Trivy only the file it checked (`.trivyignore.yaml`, or the file `TRIVYIGNORE` names); without the
file it tells Trivy to load no ignore file, so a `.trivyignore` is never read. It also passes an empty `--config`, so
Trivy loads no `trivy.yaml`, and it stops before Trivy runs if any `TRIVY_*` variable other than `TRIVY_BIN` is set,
naming the variable: Trivy reads `TRIVY_<FLAG>` as that flag, and `TRIVY_IGNORE_STATUS` or `TRIVY_VEX` would hide
findings. Trivy stops applying an entry at midnight UTC on its `expired_at` date, and the check fails from that UTC
date on, so the `lint` check and the image scans (which also run daily) fail until the entry is renewed with a new
govulncheck run and expiry, or removed.

## Scope

Reports about the provider's code, its package and image, and this repository's workflows are in scope. The
provider reads Secrets, as every Crossplane provider does, and a ProviderConfig's API key can manage every Managed
Agents object in its workspace: grant access to ProviderConfigs and their Secrets accordingly. Vulnerabilities in the
Claude API itself go to Anthropic, not here.

The provider treats a namespaced ProviderConfig as written by whoever can write in its namespace, and a
ClusterProviderConfig as written by the cluster's administrators. A namespaced ProviderConfig is refused when its
`source` would read the provider's own environment or files, or when its credentials set a non-empty `base_url`, which
decides where the API key and every Secret value are sent; it reads its Secret from its own namespace only. The provider
always sends an API address, the credentials' `base_url` or the default `https://api.anthropic.com/`, so the
`ANTHROPIC_BASE_URL` variable of the provider's process never moves requests. A way around any of these is in scope.
