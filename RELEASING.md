# Releasing

A release is a pushed tag `vX.Y.Z` (or `vX.Y.Z-rc.1`). It publishes two things, each for linux/amd64 and linux/arm64:

- the Crossplane package `ghcr.io/agentkourier/provider-claude-managed-agents:vX.Y.Z`, what a cluster installs: an
  index of one package per platform. Each package's image is the controller image with the package's metadata and CRDs
  added as a layer (`crossplane xpkg build --embed-runtime-image`), and Crossplane runs the package image itself as the
  provider's pod. Each platform package carries an SPDX SBOM as a cosign attestation, and the index and each platform
  package GitHub's SLSA build provenance (`actions/attest-build-provenance`);
- the controller image `ghcr.io/agentkourier/provider-claude-managed-agents/controller:vX.Y.Z`, the same build on its own,
  with BuildKit's SBOM and provenance attestations.

They are separate repositories because both carry the release's tag. Both are signed with cosign keyless by the tag's
release workflow, recursively: each index and every manifest it lists. The GitHub Release names both index digests,
and those digests are the release. A tag in GHCR can be pushed again by a later run; any digest the GitHub Release
does not name is not a release, signed or not.

## Cut a release

1. Merge what ships to `main`.
2. Confirm that `ci.yml` and `security.yml` completed successfully for that exact commit from a push to `main`. The
   release gate checks the same commit again; a missing, pending, failed or pull-request-only run blocks the release.
3. Run the dry run on that commit (below). It needs nothing but Docker, Go and jq, and catches a build, scan or package
   problem before a tag exists.
4. Tag the commit and push the tag. Only a repository admin can create a `v*` tag (see the settings below):

   ```sh
   git tag -s vX.Y.Z -m vX.Y.Z <commit>
   git push origin vX.Y.Z
   ```

5. Watch `.github/workflows/release.yml`. When it passes, the GitHub Release exists and names the verified digests; the
   build job's summary shows them too.

A prerelease tag (`vX.Y.Z-rc.1`, anything with a `-`) makes a GitHub Release marked as a prerelease.

## What the workflow does

- `gate` (read-only): `hack/release/check-ci.sh` requires a completed, successful push run on `main` of `ci.yml` and
  `security.yml` for the tagged SHA, with every required job present and successful and no job skipped or failed.
  `hack/release/check-release.sh` refuses a tag that already has a published GitHub Release. It cannot see a draft:
  GitHub's release-by-tag endpoint answers 404 for one, and listing drafts needs `contents: write`, which the gate
  does not hold. `publish` can, and refuses a draft (below).
- `build` (`contents: read`, `packages: write`): sets up a `docker-container` builder on BuildKit pinned by digest,
  logs in to GHCR with the workflow's own token and runs `hack/release/release.sh` with `PUSH=1`. For each platform the
  script builds the image alone, checks it (runs as 65532:65532, is the platform asked for, sets no `ANTHROPIC_*`
  variable, and on the runner's own platform shows `--poll=5m` in `--help`), scans it with the pinned Trivy (`HIGH` and
  `CRITICAL` fail, fixed or not, unless `.trivyignore.yaml` ignores them under the rules in
  [SECURITY.md](SECURITY.md#ignoring-a-finding)), builds that platform's package with the image embedded, checks that
  the package holds `package/`'s Provider metadata and exactly its CRDs (`hack/release/check-xpkg.sh`), and has Trivy
  write the package file's SPDX SBOM (`hack/release/sbom.sh`). Both Trivy runs, the scan and the SBOM, get an empty
  `--config`, so Trivy loads no `trivy.yaml`, and `scan-image.sh`, `sbom.sh` and `release.sh` (before it builds
  anything) refuse to run with any `TRIVY_*` variable set other than `TRIVY_BIN`, so neither can hide findings from
  the scan or drop packages from the SBOM. Only when every platform passed does it build and push the multi-platform
  image, from the same build cache, with `--provenance=mode=max` and an SBOM from the generator image pinned by digest
  in `release.sh`. Every build gets the commit's time as `SOURCE_DATE_EPOCH`. `hack/release/compare-image.sh` then
  reads the pushed index back and requires each platform image's layers (its config's `rootfs.diff_ids`) to equal
  those of the image that platform's check scanned and packaged, and fails the run if any differs. Last it pushes the
  platforms' packages as one index (`hack/release/push-xpkg.sh`, below). It writes the digests to `_output/release/`
  and keeps the SBOMs as the run's `package-sboms` artifact.
- `sign` (`packages: write`, `id-token: write`, `attestations: write`): `cosign sign --recursive` on the image's index
  digest and on the package's index digest, which signs each platform image and package (and the image's BuildKit
  attestation manifests) too. Then `cosign attest --type spdxjson` of each platform package's SBOM on that package's
  digest, and `actions/attest-build-provenance` on the package's index and on each platform package: GitHub's SLSA v1
  build provenance for this run, recorded with GitHub and pushed to GHCR beside each digest. Nothing else holds
  `id-token: write` or `attestations: write`, and the job runs no repository code.
- `verify` (`packages: read`, `attestations: read`): `cosign verify` of the image's index and each platform image, and
  of the package's index and each platform package, and `cosign verify-attestation` of the SBOM on each platform
  package, all against the identity
  `https://github.com/agentkourier/provider-claude-managed-agents/.github/workflows/release.yml@refs/tags/<tag>`, the
  issuer `https://token.actions.githubusercontent.com`, the tagged commit (`--certificate-github-workflow-sha`) and a
  push trigger. Then `gh attestation verify` of the provenance on the package's index and each platform package, from
  GHCR and from GitHub's API, pinned to this repository, the release workflow, the tag, the commit and GitHub-hosted
  runners.
- `publish` (`contents: write`, no checkout): lists every release, drafts included, and refuses if a draft or more
  than one release has the tag; delete the draft and re-run the job. A re-run that finds the published release leaves
  it if it names the same digests and fails if it names others. Otherwise it creates the GitHub Release with GitHub's
  generated notes (grouped by the labels in `.github/release.yml`) and a "Verified artifacts" section naming both
  digests. `make_latest` is `legacy`: GitHub marks the release latest by date and semantic version, and a prerelease
  never.

`crossplane xpkg push` writes each platform's package by digest and then the index under the tag, and prints no
digest: with `--verbose` it logs each package's reference by digest, never the index's. So `push-xpkg.sh` reads the tag
back once with `crane manifest` (crane is built from `tools/go.mod`, like the crossplane CLI) and takes it only if it is
an OCI index whose manifests are exactly the package digests xpkg push logged. The digest the workflow signs is the
sha256 of those bytes, so it names an index over the packages this run pushed and nothing else; if the tag was moved
in between to a manifest, or to an index of other packages, the build fails. `make test-scripts` tests that check
against a fake CLI and a fake crane.

## Dry run

```sh
# Once: a builder on the release workflow's BuildKit.
# renovate: datasource=docker depName=moby/buildkit
BUILDKIT=moby/buildkit:v0.35.1@sha256:baf6138eb8c37644800c7c913fba051e840ebb9ba13eaf92d92ef9a1712d0b4c
docker buildx create --name provider-claude-managed-agents-release --driver docker-container --driver-opt "image=${BUILDKIT}"
BUILDER=provider-claude-managed-agents-release make release-dry-run VERSION=v0.0.0-rc.0
```

`DRY_RUN=1` runs every build, check and scan the workflow's `PUSH=1` runs, for both platforms, and pushes and signs
nothing: the multi-platform image goes to an OCI archive and the packages stay files, all under `_output/release/`
with the Trivy reports and the packages' SBOMs (`sbom-<arch>.spdx.json`), and `compare-image.sh` holds the archive's
platform images to the scanned layers as the workflow holds the pushed ones. `PUSH=1` needs two platforms or more, the
default; a dry run takes one. A multi-platform build with attestations needs a `docker-container` builder (Docker's
default `docker` driver cannot export one without the containerd image store). The Go build cross-compiles, so no
emulation is needed; the `--help` check runs only on the host's own platform.

`PUSH=1` pushes, and only with explicit `REGISTRY` and `PACKAGE` repositories (no defaults), a clean tree, the tag at
`HEAD` and a registry login you made yourself. The workflow is the normal way.

## Verify a release

Take the digests from the GitHub Release (or the build job's summary):

```sh
TAG=vX.Y.Z
PACKAGE=ghcr.io/agentkourier/provider-claude-managed-agents
IMAGE=ghcr.io/agentkourier/provider-claude-managed-agents/controller
PACKAGE_DIGEST=sha256:...
IMAGE_DIGEST=sha256:...
COMMIT=...   # the tagged commit's full SHA: git rev-parse "${TAG}^{commit}"
IDENTITY="https://github.com/agentkourier/provider-claude-managed-agents/.github/workflows/release.yml@refs/tags/${TAG}"
ISSUER=https://token.actions.githubusercontent.com
CERT=(--certificate-oidc-issuer "$ISSUER" --certificate-identity "$IDENTITY"
  --certificate-github-workflow-sha "$COMMIT" --certificate-github-workflow-trigger push)

# The signatures: each index, then each platform image and package it lists.
for ref in "$PACKAGE@$PACKAGE_DIGEST" "$IMAGE@$IMAGE_DIGEST"; do
  cosign verify "$ref" "${CERT[@]}"
done
for digest in $(crane manifest "$IMAGE@$IMAGE_DIGEST" | jq -r '.manifests[] | select(.platform.os != "unknown") | .digest'); do
  cosign verify "$IMAGE@$digest" "${CERT[@]}"
done
packages=$(crane manifest "$PACKAGE@$PACKAGE_DIGEST" | jq -r '.manifests[].digest')
for digest in $packages; do
  cosign verify "$PACKAGE@$digest" "${CERT[@]}"
  cosign verify-attestation "$PACKAGE@$digest" --type spdxjson "${CERT[@]}"
done

# The package's provenance, on the index and each platform package.
for digest in "$PACKAGE_DIGEST" $packages; do
  gh attestation verify "oci://$PACKAGE@$digest" \
    --repo agentkourier/provider-claude-managed-agents \
    --signer-workflow agentkourier/provider-claude-managed-agents/.github/workflows/release.yml \
    --source-ref "refs/tags/$TAG" --source-digest "$COMMIT" --deny-self-hosted-runners
done

# The image's attestations are BuildKit's, in its index.
docker buildx imagetools inspect "$IMAGE@$IMAGE_DIGEST" --format '{{ json .SBOM }}'
docker buildx imagetools inspect "$IMAGE@$IMAGE_DIGEST" --format '{{ json .Provenance }}'
```

`cosign verify-attestation` prints each attestation as a DSSE envelope; the statement is its base64 `payload`, and
the SBOM is the statement's `predicate`. `gh attestation verify` reads the provenance from GitHub's API (add
`--bundle-from-oci` to read the copy in GHCR instead, which does not notice a renamed repository) and prints the
provenance with `--format json`. `crane` is go-containerregistry's CLI (`go build
-modfile=tools/go.mod -o crane github.com/google/go-containerregistry/cmd/crane` builds the pinned one).

The image's `org.opencontainers.image.revision` label names the tagged commit. Install the package by the digest you
verified:

```yaml
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-claude-managed-agents
spec:
  package: ghcr.io/agentkourier/provider-claude-managed-agents@sha256:...
```

## Roll back

Install by digest, never by tag. To roll back, set the Provider's `spec.package` to the previous release's digest. A
bad release is not deleted or retagged: cut a new tag with the fix.

If a release fails after a push (the layer comparison, the package push, signing or verification failed), the tags
are in GHCR without a GitHub Release. Such a digest is not a release, whether or not it got signed: install only the
digests a GitHub Release names, and re-run the workflow or cut a new tag.

## Who can release: repository settings

The workflow runs the files in the tagged commit, so it cannot police who tags; the repository settings do. The owner
applies them (Settings):

1. The `main` ruleset (target: the default branch, enforcement Active):
   - Require a pull request before merging, with 0 approvals; squash is the only merge method.
   - Require signed commits.
   - Require these status checks, with the branch up to date before merging: `lint`, `generate-check`, `test`,
     `build`, `e2e`, `xpkg-e2e (floor)` and `xpkg-e2e (latest)` from `ci`; `govulncheck`, `gitleaks`,
     `trivy (linux-amd64)` and `trivy (linux-arm64)` from `security`. These are `CI_REQUIRED_JOBS` and
     `SECURITY_REQUIRED_JOBS` in `hack/release/check-ci.sh`; a change to either list belongs with a change to the
     other.
   - Block force pushes and restrict deletions.
2. The `release tags` ruleset (target: tags matching `refs/tags/v*`): restrict creations, updates and deletions, and
   block force pushes, with repository admins on the bypass list. Only an admin can create a release tag, and a
   released tag cannot be moved or deleted.
3. Releases: enable release immutability, so a published release's assets and tag cannot change.
4. Actions: workflow permissions "Read repository contents" by default (the workflows ask for more by job).
5. Labels: create `breaking-change`, `dependencies` and `release`, which `.github/release.yml` names and a new
   repository lacks.
6. Once, after the first release pushes them: Packages, `provider-claude-managed-agents` and
   `provider-claude-managed-agents/controller`, check that each is linked to this repository and set it public, so a
   cluster pulls the package without a pull secret.
