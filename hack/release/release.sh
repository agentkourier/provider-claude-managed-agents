#!/usr/bin/env bash
# Build the provider's multi-architecture controller image and Crossplane package, check and scan every platform, and
# with PUSH=1 push both. Behind .github/workflows/release.yml and `make release-dry-run`, so a human and the workflow
# build the same artifacts. It signs and attests nothing: the workflow's sign job does, by the digests this script
# writes and with the package SBOMs it generates.
#
#   VERSION    the release tag, vX.Y.Z or vX.Y.Z-rc.1 (required); it becomes the binary's version and both tags
#   PUSH       1 to push (the workflow). Needs REGISTRY and PACKAGE, two platforms or more, a clean tree, the tag
#              VERSION at HEAD, and a registry login (docker login; the crossplane CLI and crane read the same
#              credentials)
#   DRY_RUN    1 to run every build, check and scan PUSH=1 runs and push nothing: the image goes to an OCI archive and
#              the packages stay as files. Exactly one of PUSH=1 and DRY_RUN=1 is required
#   REGISTRY   the controller image's repository, e.g. ghcr.io/agentkourier/provider-claude-managed-agents/controller
#   PACKAGE    the package's repository, e.g. ghcr.io/agentkourier/provider-claude-managed-agents
#   PLATFORMS  comma-separated, default linux/amd64,linux/arm64
#   OUT        the output directory, default _output/release
#   BUILDER    a buildx builder name, if the current one cannot build multi-platform images with attestations
#   TRIVY_BIN  the scanner; default: the release hack/security/install-trivy.sh pins, installed under OUT
#   BUILD_ATTEMPTS, BUILD_RETRY_WAIT  a failed build runs again up to BUILD_ATTEMPTS times in all (default 3), waiting
#              BUILD_RETRY_WAIT seconds (default 15) before the first retry and twice as long before each next one
#
# For each platform it builds the image alone into the local image store and checks it: non-root (65532:65532), the
# platform asked for, no ANTHROPIC_* variable in its environment, and on the host's own platform that `--help` shows the
# 5m poll default. It then scans it with Trivy (HIGH and CRITICAL fail, fixed or not, unless .trivyignore.yaml ignores
# them) and builds that platform's package with the image embedded as its runtime, which check-xpkg.sh holds to
# package/'s metadata and CRDs, and Trivy writes the package's SPDX SBOM to OUT/sbom-<arch>.spdx.json. Only when every
# platform passed does it build the multi-platform image, with SBOM and max-mode provenance, from the cache the checks
# filled, and push it (or write it to the OCI archive). compare-image.sh then requires each platform image in it to have
# exactly the layers that platform's check scanned and packaged, and fails the run before any package is pushed if one
# differs; an image already pushed by then is left unsigned, which is not a release. Last it pushes the packages (one
# index over the platforms' packages, push-xpkg.sh). The digests go to OUT/image-digest and OUT/image-manifests (each
# platform's image), OUT/package-digest (the index) and OUT/package-manifests (each platform's package). Every build
# gets the commit's time as SOURCE_DATE_EPOCH.
set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd "${HERE}/../.." && pwd)

die() {
  echo "error: $*" >&2
  exit 1
}

VERSION=${VERSION:-}
PUSH=${PUSH:-}
DRY_RUN=${DRY_RUN:-}
REGISTRY=${REGISTRY:-}
PACKAGE=${PACKAGE:-}
PLATFORMS=${PLATFORMS:-linux/amd64,linux/arm64}
OUT=${OUT:-${ROOT}/_output/release}
BUILD_ATTEMPTS=${BUILD_ATTEMPTS:-3}
BUILD_RETRY_WAIT=${BUILD_RETRY_WAIT:-15}
SOURCE_URL=https://github.com/agentkourier/provider-claude-managed-agents
NAME=provider-claude-managed-agents

[[ "${VERSION}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$ ]] ||
  die "VERSION must be a version tag such as v1.2.3 (got '${VERSION}')"
case "${PUSH}/${DRY_RUN}" in
  1/ | 1/0) MODE=push ;;
  /1 | 0/1) MODE=dry-run ;;
  1/1) die "PUSH=1 and DRY_RUN=1 together: choose one" ;;
  *) die "set PUSH=1 to push or DRY_RUN=1 for a dry run (got PUSH='${PUSH}' DRY_RUN='${DRY_RUN}')" ;;
esac
[[ "${BUILD_ATTEMPTS}" =~ ^[1-9][0-9]*$ ]] || die "BUILD_ATTEMPTS must be a whole number of 1 or more (got '${BUILD_ATTEMPTS}')"
[[ "${BUILD_RETRY_WAIT}" =~ ^[0-9]+$ ]] || die "BUILD_RETRY_WAIT must be a whole number of seconds (got '${BUILD_RETRY_WAIT}')"
command -v docker >/dev/null || die "docker is required"
command -v jq >/dev/null || die "jq is required"
command -v go >/dev/null || die "go is required (it builds the crossplane CLI from tools/go.mod)"

REVISION=$(git -C "${ROOT}" rev-parse HEAD)
DIRTY=$(git -C "${ROOT}" status --porcelain)
REPO_RE='^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9._-]+)+$'
if [ "${MODE}" = push ]; then
  [[ "${REGISTRY}" =~ ${REPO_RE} ]] ||
    die "PUSH=1 needs REGISTRY, a repository without a tag or scheme (got '${REGISTRY}')"
  [[ "${PACKAGE}" =~ ${REPO_RE} ]] ||
    die "PUSH=1 needs PACKAGE, a repository without a tag or scheme (got '${PACKAGE}')"
  [ "${REGISTRY}" != "${PACKAGE}" ] || die "REGISTRY and PACKAGE must differ: both would be tagged ${VERSION}"
  [[ "${PLATFORMS}" == *,* ]] ||
    die "PUSH=1 needs two platforms or more: xpkg push writes an index, and reports its packages' digests, only then"
  [ -z "${DIRTY}" ] || die "refusing to push from a working tree with uncommitted or untracked files"
  [ "$(git -C "${ROOT}" rev-parse -q --verify "refs/tags/${VERSION}^{commit}" || true)" = "${REVISION}" ] ||
    die "refusing to push: the tag ${VERSION} does not exist at HEAD (${REVISION})"
fi
[ -z "${DIRTY}" ] || REVISION="${REVISION}-dirty"
# The commit's own time, not the clock: the label is the same on every build of a commit, and BuildKit takes the same
# time as SOURCE_DATE_EPOCH for the image's timestamps.
CREATED=$(TZ=UTC git -C "${ROOT}" show -s --date=format-local:%Y-%m-%dT%H:%M:%SZ --format=%cd HEAD)
EPOCH=$(git -C "${ROOT}" show -s --format=%ct HEAD)
IMAGE_NAME=${REGISTRY:-${NAME}-release}:${VERSION}
PACKAGE_NAME=${PACKAGE:-${NAME}-release-package}:${VERSION}

mkdir -p "${OUT}"
OUT=$(cd "${OUT}" && pwd)
rm -f "${OUT}"/*.xpkg "${OUT}"/*.oci.tar "${OUT}"/*.sarif "${OUT}"/sbom-*.spdx.json "${OUT}"/diff-ids-*.json \
  "${OUT}/metadata.json" "${OUT}/image-digest" "${OUT}/image-manifests" "${OUT}/package-digest" \
  "${OUT}/package-manifests" "${OUT}/package-index.json" "${OUT}/xpkg-push.log"

# The crossplane CLI and crane, built once from the tools module.
CROSSPLANE="${OUT}/bin/crossplane"
CRANE="${OUT}/bin/crane"
(cd "${ROOT}" && go build -modfile=tools/go.mod -o "${CROSSPLANE}" github.com/crossplane/cli/v2/cmd/crossplane)
(cd "${ROOT}" && go build -modfile=tools/go.mod -o "${CRANE}" github.com/google/go-containerregistry/cmd/crane)
export CROSSPLANE CRANE

if [ -z "${TRIVY_BIN:-}" ]; then
  TRIVY_BIN=$("${ROOT}/hack/security/install-trivy.sh" "${OUT}/bin")
fi
export TRIVY_BIN

LABELS=(
  org.opencontainers.image.source="${SOURCE_URL}"
  org.opencontainers.image.revision="${REVISION}"
  org.opencontainers.image.version="${VERSION}"
  org.opencontainers.image.created="${CREATED}"
)
BUILDX=(docker buildx build)
[ -z "${BUILDER:-}" ] || BUILDX+=(--builder "${BUILDER}")
IFS=, read -r -a PLATFORM_LIST <<<"${PLATFORMS}"
# The labels again as annotations on the index, where GHCR reads a multi-platform image's source repository (a
# single-platform build cannot take them).
ANNOTATIONS=()
for l in "${LABELS[@]}"; do
  BUILDX+=(--label "${l}")
  [ ${#PLATFORM_LIST[@]} -lt 2 ] || ANNOTATIONS+=(--annotation "index:${l}")
done
BUILD=("${BUILDX[@]}" -f "${ROOT}/Dockerfile" --build-arg "VERSION=${VERSION}" --build-arg "SOURCE_DATE_EPOCH=${EPOCH}")
# The image's SBOM generator, pinned by digest (BuildKit's default is a moving tag). Renovate updates it.
# renovate: datasource=docker depName=docker/buildkit-syft-scanner
SBOM_GENERATOR=docker/buildkit-syft-scanner:1.13.0@sha256:a190379321cf51fba8c284a1834555b55e7bf58d577d574db23370461defc430

CHECKS=()
cleanup() {
  [ ${#CHECKS[@]} -eq 0 ] || docker rmi -f "${CHECKS[@]}" >/dev/null 2>&1 || true
}
trap cleanup EXIT

# retry_build WHAT COMMAND...: run a build COMMAND, and again while it fails, BUILD_ATTEMPTS times in all, then die
# naming WHAT. Registries fail for a moment; BuildKit caches the steps that finished, so a retry redoes only the rest.
retry_build() {
  local what=$1 attempt=1 wait=${BUILD_RETRY_WAIT}
  shift
  until "$@"; do
    [ "${attempt}" -lt "${BUILD_ATTEMPTS}" ] || die "${what}: the build failed ${attempt} time(s); giving up"
    echo "==> ${what}: build attempt ${attempt} of ${BUILD_ATTEMPTS} failed; trying again in ${wait}s" >&2
    sleep "${wait}"
    attempt=$((attempt + 1))
    wait=$((wait * 2))
  done
}

HOST_PLATFORM=linux/$(docker version --format '{{.Server.Arch}}')

# check_platform PLATFORM: build, check and scan that platform's image, then build and check its package.
check_platform() {
  local platform=$1 arch=${1#*/} ref env help xpkg
  ref="${NAME}-release-check:${VERSION}-${arch}"
  CHECKS+=("${ref}")
  echo "==> ${platform}: build"
  retry_build "${platform}" "${BUILD[@]}" --platform "${platform}" --load -t "${ref}" "${ROOT}"

  [ "$(docker image inspect --format '{{.Config.User}}' "${ref}")" = 65532:65532 ] ||
    die "${platform}: the image does not run as 65532:65532"
  [ "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "${ref}")" = "${platform}" ] ||
    die "${platform}: the image was built for $(docker image inspect --format '{{.Os}}/{{.Architecture}}' "${ref}")"
  env=$(docker image inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "${ref}")
  ! grep -q '^ANTHROPIC_' <<<"${env}" || die "${platform}: the image sets an ANTHROPIC_ variable"
  if [ "${platform}" = "${HOST_PLATFORM}" ]; then
    help=$(docker run --rm "${ref}" --help 2>&1) || die "${platform}: the binary's --help failed: ${help}"
    grep -q -- '--poll=5m' <<<"${help}" || die "${platform}: --help does not show the 5m poll default"
  fi
  echo "    ok: non-root, ${platform}, no ANTHROPIC_ variable${help:+, --help shows --poll=5m}"
  # The layers scanned and packaged here, which compare-image.sh holds the released image to.
  docker image inspect --format '{{json .RootFS.Layers}}' "${ref}" >"${OUT}/diff-ids-${arch}.json"

  echo "==> ${platform}: vulnerability scan"
  bash "${ROOT}/hack/security/scan-image.sh" "${ref}" "${platform}" "${OUT}/trivy-${arch}.sarif"

  xpkg="${OUT}/${NAME}-${VERSION}-${arch}.xpkg"
  echo "==> ${platform}: package"
  "${CROSSPLANE}" xpkg build --package-root="${ROOT}/package" --examples-root="${ROOT}/examples" \
    --embed-runtime-image="${ref}" --package-file="${xpkg}"
  "${HERE}/check-xpkg.sh" "${xpkg}" | tail -1
  XPKGS+=("${xpkg}")

  # The package's SBOM, which the release workflow attests on the platform's package digest. Trivy reads the file
  # (a Docker image archive); the SPDX format turns its vulnerability scan off, so it needs no database.
  echo "==> ${platform}: SBOM"
  (cd "${OUT}" && "${TRIVY_BIN}" image --input "${xpkg##*/}" --format spdx-json --output "sbom-${arch}.spdx.json" \
    --no-progress --quiet)
  jq -e '.spdxVersion and (.packages | length > 0)' "${OUT}/sbom-${arch}.spdx.json" >/dev/null ||
    die "${platform}: Trivy wrote no SPDX SBOM of ${xpkg}"
  echo "    ok: OUT/sbom-${arch}.spdx.json, $(jq '.packages | length' "${OUT}/sbom-${arch}.spdx.json") packages"
}

XPKGS=()
for p in "${PLATFORM_LIST[@]}"; do check_platform "${p}"; done

# "${ANNOTATIONS[@]+...}": an empty array is unset to bash 3.2.
RELEASE_BUILD=("${BUILD[@]}" --platform "${PLATFORMS}" --provenance=mode=max --sbom="generator=${SBOM_GENERATOR}"
  ${ANNOTATIONS[@]+"${ANNOTATIONS[@]}"} --metadata-file "${OUT}/metadata.json" -t "${IMAGE_NAME}")
if [ "${MODE}" = push ]; then
  echo "==> pushing ${IMAGE_NAME} (${PLATFORMS})"
  retry_build "${IMAGE_NAME}" "${RELEASE_BUILD[@]}" --push "${ROOT}"
else
  archive="${OUT}/${NAME}-${VERSION}.oci.tar"
  echo "==> building ${IMAGE_NAME} (${PLATFORMS}) to ${archive}; nothing is pushed"
  retry_build "${IMAGE_NAME}" "${RELEASE_BUILD[@]}" --output "type=oci,dest=${archive}" "${ROOT}"
fi
image_digest=$(jq -r '."containerimage.digest" // empty' "${OUT}/metadata.json")
[[ "${image_digest}" =~ ^sha256:[0-9a-f]{64}$ ]] || die "the build did not report an image digest in ${OUT}/metadata.json"
echo "${image_digest}" >"${OUT}/image-digest"

# The multi-platform build is a second build, from the cache the checks filled. Each of its platform images must have
# exactly the layers that platform's check built, scanned and packaged; a cache miss that rebuilt a layer fails here.
echo "==> ${IMAGE_NAME}: each platform's layers are the scanned image's"
if [ "${MODE}" = push ]; then
  "${HERE}/compare-image.sh" "${REGISTRY}" "${image_digest}" "${OUT}" "${PLATFORM_LIST[@]}"
else
  "${HERE}/compare-image.sh" "${archive}" "${image_digest}" "${OUT}" "${PLATFORM_LIST[@]}"
fi

if [ "${MODE}" = push ]; then
  echo "==> pushing ${PACKAGE_NAME} (${PLATFORMS})"
  "${HERE}/push-xpkg.sh" "${PACKAGE_NAME}" "${OUT}" "${XPKGS[@]}"
  [ "$(cut -d' ' -f1 "${OUT}/package-manifests" | sort)" = "$(printf '%s\n' "${PLATFORM_LIST[@]}" | sort)" ] ||
    die "the package index's platforms ($(cut -d' ' -f1 "${OUT}/package-manifests" | xargs)) are not ${PLATFORMS}"
  echo "pushed ${REGISTRY}@${image_digest} (tag ${VERSION})"
else
  echo "dry run: would push ${IMAGE_NAME} (${image_digest}) and ${PACKAGE_NAME} from:"
  for x in "${XPKGS[@]}"; do echo "  ${x#"${ROOT}"/}"; done
  echo "dry run: the release workflow would then sign both, attest each package's SBOM (OUT/sbom-*.spdx.json) with"
  echo "cosign and the package's provenance with GitHub, and verify them; nothing was pushed, signed or attested"
fi
