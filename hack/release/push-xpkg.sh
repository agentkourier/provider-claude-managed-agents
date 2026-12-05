#!/usr/bin/env bash
# Push the per-platform Crossplane packages as one index and report the index's digest, bound to what was pushed.
#
#   push-xpkg.sh REPOSITORY:TAG OUT XPKG XPKG...
#
#   CROSSPLANE  the crossplane CLI (release.sh builds it from tools/go.mod)
#   CRANE       crane (likewise)
#
# `crossplane xpkg push` writes each package by digest and then an OCI index of them under the tag, and prints no
# digest; with --verbose it logs each package's reference by digest. So the script reads the tag back once, with
# crane, and takes the index only if it is an OCI index whose manifests are exactly the digests xpkg push logged, one
# per package: anything else under the tag (another index, a missing or extra manifest) fails. The digest it reports
# is the sha256 of the index bytes it read, so what the release signs is that index and the packages this run pushed.
#
# It writes OUT/package-digest (sha256:...), OUT/package-manifests (one "<os>/<arch> <digest>" line per package),
# OUT/package-index.json (the index as read) and OUT/xpkg-push.log (xpkg push's log). It needs two packages or more:
# xpkg push writes a single package to the tag itself, without an index or a logged digest.
set -euo pipefail

die() {
  echo "error: $*" >&2
  exit 1
}

[ $# -ge 4 ] || die "usage: push-xpkg.sh REPOSITORY:TAG OUT XPKG XPKG... (two packages or more)"
TARGET=$1
OUT=$2
shift 2
[[ "${TARGET}" =~ ^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9._-]+)+:[A-Za-z0-9_][A-Za-z0-9_.-]*$ ]] ||
  die "the target must be REPOSITORY:TAG (got '${TARGET}')"
REPO=${TARGET%:*}
[ -x "${CROSSPLANE:-}" ] || die "CROSSPLANE must name the crossplane CLI"
[ -x "${CRANE:-}" ] || die "CRANE must name crane"
command -v jq >/dev/null || die "jq is required"
[ -d "${OUT}" ] || die "OUT is not a directory: ${OUT}"
for x in "$@"; do [ -f "${x}" ] || die "no package file ${x}"; done

sha256_of() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

log="${OUT}/xpkg-push.log"
index="${OUT}/package-index.json"
rm -f "${log}" "${index}" "${OUT}/package-digest" "${OUT}/package-manifests"

files=$(IFS=,; echo "$*")
if ! "${CROSSPLANE}" --verbose xpkg push -f "${files}" "${TARGET}" 2>"${log}"; then
  cat "${log}" >&2
  die "crossplane xpkg push to ${TARGET} failed"
fi
cat "${log}" >&2

# The digests xpkg push logged for this repository, e.g.
#   DEBUG  Pushed package  {"path": "...", "ref": "ghcr.io/o/r@sha256:..."}
pushed=$(grep -F 'Pushed package' "${log}" | grep -F "\"${REPO}@sha256:" | grep -oE 'sha256:[0-9a-f]{64}' | sort -u) || true
[ "$(grep -c . <<<"${pushed}")" -eq $# ] ||
  die "xpkg push logged $(grep -c . <<<"${pushed}") package digest(s) for ${REPO}, not one for each of the $# packages"

"${CRANE}" manifest "${TARGET}" >"${index}" || die "could not read ${TARGET} back"
jq -e '.mediaType == "application/vnd.oci.image.index.v1+json"' "${index}" >/dev/null ||
  die "${TARGET} is not an OCI image index"
listed=$(jq -r '.manifests[].digest' "${index}" | sort)
[ "${listed}" = "${pushed}" ] ||
  die "${TARGET} lists manifests other than the packages this run pushed: listed [${listed//$'\n'/ }], pushed [${pushed//$'\n'/ }]"

jq -r '.manifests[] | "\(.platform.os)/\(.platform.architecture) \(.digest)"' "${index}" >"${OUT}/package-manifests"
echo "sha256:$(sha256_of "${index}")" >"${OUT}/package-digest"
echo "pushed ${REPO}@$(cat "${OUT}/package-digest") (tag ${TARGET##*:}) over:"
sed 's/^/  /' "${OUT}/package-manifests"
