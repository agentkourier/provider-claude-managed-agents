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

Every platform of a release's controller image must pass the vulnerability scan (`hack/security/scan-image.sh`)
before anything is pushed. High and critical findings block publication, including findings without an available
fix, and so does a scanner failure. Do not disable scanning or silently ignore a finding to cut a release. The
scanned image is the released one: after the multi-platform push, the release requires each platform image's layers
to equal those of the image it scanned, and stops before the package is pushed or anything is signed if they differ.

A signature identifies the release workflow that signed an artifact. It does not certify that the artifact has no
vulnerabilities. Verify signatures, install by digest, and assess scan results against your own deployment.

## Scope

Reports about the provider's code, its package and image, and this repository's workflows are in scope. The
provider reads Secrets, as every Crossplane provider does, and a ProviderConfig's API key can manage every Managed
Agents object in its workspace: grant access to ProviderConfigs and their Secrets accordingly. Vulnerabilities in the
Claude API itself go to Anthropic, not here.
