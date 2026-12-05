# Releasing

A release is a pushed tag `vX.Y.Z` (or `vX.Y.Z-rc.1`). It publishes two things, each for linux/amd64 and linux/arm64:

- the Crossplane package `ghcr.io/agentkourier/provider-claude-managed-agents:vX.Y.Z`, what a cluster installs: an
  index of one package per platform. Each package's image is the controller image with the package's metadata and CRDs
  added as a layer (`crossplane xpkg build --embed-runtime-image`), and Crossplane runs the package image itself as the
  provider's pod. Each platform package carries an SPDX SBOM, and the index and each platform package an SLSA
  provenance, as cosign attestations;
- the controller image `ghcr.io/agentkourier/provider-claude-managed-agents/controller:vX.Y.Z`, the same build on its own,
  with BuildKit's SBOM and provenance attestations.

They are separate repositories because both carry the release's tag. Both are signed with cosign keyless by the tag's
release workflow (the package recursively: the index and each platform package), and the GitHub Release names both
digests.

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
  does not hold. Delete any draft release on the tag before pushing it, or the release ends up beside the draft.
- `build` (`contents: read`, `packages: write`): refuses a tag that is not on `main`, logs in to GHCR with the
  workflow's own token and runs `hack/release/release.sh` with `PUSH=1`. For each platform the script builds the image
  alone, checks it (runs as 65532:65532, is the platform asked for, sets no `ANTHROPIC_*` variable, and on the runner's
  own platform shows `--poll=5m` in `--help`), scans it with the pinned Trivy (`HIGH` and `CRITICAL` fail, fixed or
  not), builds that platform's package with the image embedded, checks that the package holds `package/`'s Provider
  metadata and exactly its CRDs (`hack/release/check-xpkg.sh`), and has Trivy write the package file's SPDX SBOM. Only
  when every platform passed does it push: the multi-platform image with `--sbom=true --provenance=mode=max`, then the
  platforms' packages as one index (`hack/release/push-xpkg.sh`, below). It writes the digests to `_output/release/`
  and keeps the SBOMs as the run's `package-sboms` artifact.
- `sign` (`packages: write`, `id-token: write`): `cosign sign` on the image digest, and `cosign sign --recursive` on the
  package's index digest, which signs each platform package too. Then `cosign attest`: each platform package's SBOM
  (`--type spdxjson`) on that package's digest, and an SLSA v1 provenance (`--type slsaprovenance1`) on the index and on
  each platform package. The job writes the provenance from its own run: the builder is the tagged release workflow, the
  source is the repository at the tag and commit, and the invocation is the run; the signing certificate records the
  same workflow, ref, commit and run. Nothing else holds `id-token: write`, and the job runs no repository code.
- `verify` (`packages: read`): `cosign verify` of the image, the package's index and each platform package, and
  `cosign verify-attestation` of the provenance on the index and each platform package and of the SBOM on each
  platform package, all against the identity
  `https://github.com/agentkourier/provider-claude-managed-agents/.github/workflows/release.yml@refs/tags/<tag>` and the
  issuer `https://token.actions.githubusercontent.com`.
- `publish` (`contents: write`, no checkout): creates the GitHub Release with GitHub's generated notes (grouped by the
  labels in `.github/release.yml`) and a "Verified artifacts" section naming both digests. A re-run finds the release
  and leaves it if it names the same digests, and fails if it names others.

`crossplane xpkg push` writes each platform's package by digest and then the index under the tag, and prints no
digest: with `--verbose` it logs each package's reference by digest, never the index's. So `push-xpkg.sh` reads the tag
back once with `crane manifest` (crane is built from `tools/go.mod`, like the crossplane CLI) and takes it only if it is
an OCI index whose manifests are exactly the package digests xpkg push logged. The digest the workflow signs is the
sha256 of those bytes, so it names an index over the packages this run pushed and nothing else; if the tag was moved
in between to a manifest, or to an index of other packages, the build fails. `make test-scripts` tests that check
against a fake CLI and a fake crane.

## Dry run

```sh
docker buildx create --name provider-claude-managed-agents-release --driver docker-container   # once
BUILDER=provider-claude-managed-agents-release make release-dry-run VERSION=v0.0.0-rc.0
```

`DRY_RUN=1` runs every build, check and scan the workflow's `PUSH=1` runs, for both platforms, and pushes and signs
nothing: the multi-platform image goes to an OCI archive and the packages stay files, all under `_output/release/`
with the Trivy reports and the packages' SBOMs (`sbom-<arch>.spdx.json`). `PUSH=1` needs two platforms or more, the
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
IDENTITY="https://github.com/agentkourier/provider-claude-managed-agents/.github/workflows/release.yml@refs/tags/${TAG}"
ISSUER=https://token.actions.githubusercontent.com

for ref in "$PACKAGE@$PACKAGE_DIGEST" "$IMAGE@$IMAGE_DIGEST"; do
  cosign verify "$ref" --certificate-oidc-issuer "$ISSUER" --certificate-identity "$IDENTITY"
done

# The package: the provenance on the index, then each platform package's signature, provenance and SBOM.
cosign verify-attestation "$PACKAGE@$PACKAGE_DIGEST" --type slsaprovenance1 \
  --certificate-oidc-issuer "$ISSUER" --certificate-identity "$IDENTITY"
for digest in $(crane manifest "$PACKAGE@$PACKAGE_DIGEST" | jq -r '.manifests[].digest'); do
  cosign verify "$PACKAGE@$digest" --certificate-oidc-issuer "$ISSUER" --certificate-identity "$IDENTITY"
  for type in slsaprovenance1 spdxjson; do
    cosign verify-attestation "$PACKAGE@$digest" --type "$type" \
      --certificate-oidc-issuer "$ISSUER" --certificate-identity "$IDENTITY"
  done
done

# The image's attestations are BuildKit's, in its index.
docker buildx imagetools inspect "$IMAGE@$IMAGE_DIGEST" --format '{{ json .SBOM }}'
docker buildx imagetools inspect "$IMAGE@$IMAGE_DIGEST" --format '{{ json .Provenance }}'
```

`cosign verify-attestation` prints each attestation as a DSSE envelope; the statement is its base64 `payload`, and
the SBOM or provenance is the statement's `predicate`. `crane` is go-containerregistry's CLI (`go build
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

If a release fails after a push (the package push, signing or verification failed), the tags are in GHCR without a
verified GitHub Release. An unsigned digest is not a release: install only digests that `cosign verify` accepts, and
re-run the workflow or cut a new tag.

## Who can release: repository settings

The workflow runs the files in the tagged commit, so it cannot police who tags; the repository settings do. The owner
applies them (Settings):

1. The `main` ruleset (target: the default branch, enforcement Active):
   - Require a pull request before merging, with 0 approvals; squash is the only merge method.
   - Require signed commits.
   - Require these status checks, with the branch up to date before merging: `lint`, `generate-check`, `test`,
     `build` and `e2e` from `ci`; `govulncheck`, `gitleaks`, `trivy (linux-amd64)` and `trivy (linux-arm64)` from
     `security`. These are `CI_REQUIRED_JOBS` and `SECURITY_REQUIRED_JOBS` in `hack/release/check-ci.sh`; a change to
     either list belongs with a change to the other.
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
