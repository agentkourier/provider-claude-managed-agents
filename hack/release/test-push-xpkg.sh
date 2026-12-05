#!/usr/bin/env bash
# Run push-xpkg.sh for real, with the pinned crossplane CLI and crane, against a registry on this host: CI's build job
# runs it, so a crossplane CLI whose xpkg push no longer logs what push-xpkg.sh reads fails a pull request rather than a
# release.
#
#   test-push-xpkg.sh XPKG
#
# XPKG is a package built with its runtime image (make xpkg). The script builds a second, distinct package from
# package/ with no runtime image, starts `crane registry serve` on 127.0.0.1 (in memory; stopped on exit), pushes both
# as one index through push-xpkg.sh, and requires the digest it reports to be the one the registry serves for the tag.
# CROSSPLANE and CRANE may name the binaries; otherwise both are built from tools/go.mod into a temporary directory.
set -euo pipefail

die() {
  echo "error: $*" >&2
  exit 1
}

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd "${HERE}/../.." && pwd)
[ $# -eq 1 ] || die "usage: test-push-xpkg.sh XPKG"
XPKG=$1
[ -f "${XPKG}" ] || die "no package file ${XPKG}"

WORK=$(mktemp -d)
REGISTRY_PID=
cleanup() {
  [ -z "${REGISTRY_PID}" ] || kill "${REGISTRY_PID}" 2>/dev/null || true
  rm -rf "${WORK}"
}
trap cleanup EXIT

if [ -z "${CROSSPLANE:-}" ]; then
  CROSSPLANE="${WORK}/crossplane"
  (cd "${ROOT}" && go build -modfile=tools/go.mod -o "${CROSSPLANE}" github.com/crossplane/cli/v2/cmd/crossplane)
fi
if [ -z "${CRANE:-}" ]; then
  CRANE="${WORK}/crane"
  (cd "${ROOT}" && go build -modfile=tools/go.mod -o "${CRANE}" github.com/google/go-containerregistry/cmd/crane)
fi
export CROSSPLANE CRANE

# The second package: the same metadata and CRDs without a runtime image, so its digest differs from XPKG's.
"${CROSSPLANE}" xpkg build --package-root="${ROOT}/package" --examples-root="${ROOT}/examples" \
  --package-file="${WORK}/metadata-only.xpkg" >/dev/null

"${CRANE}" registry serve --address 127.0.0.1:0 2>"${WORK}/registry.log" &
REGISTRY_PID=$!
port=
for _ in $(seq 50); do
  port=$(sed -n 's/.*serving on port \([0-9][0-9]*\).*/\1/p' "${WORK}/registry.log")
  [ -z "${port}" ] || break
  kill -0 "${REGISTRY_PID}" 2>/dev/null || { cat "${WORK}/registry.log" >&2; die "crane registry serve exited"; }
  sleep 0.2
done
[ -n "${port}" ] || { cat "${WORK}/registry.log" >&2; die "crane registry serve did not report its port"; }

target="127.0.0.1:${port}/agentkourier/provider-claude-managed-agents:v0.0.0-ci"
mkdir -p "${WORK}/out"
"${HERE}/push-xpkg.sh" "${target}" "${WORK}/out" "${XPKG}" "${WORK}/metadata-only.xpkg" 2>"${WORK}/push.log" ||
  { cat "${WORK}/push.log" >&2; die "push-xpkg.sh failed"; }
served=$("${CRANE}" digest "${target}")
[ "${served}" = "$(cat "${WORK}/out/package-digest")" ] ||
  die "push-xpkg.sh reported $(cat "${WORK}/out/package-digest"), the registry serves ${served} for the tag"
[ "$(grep -c . "${WORK}/out/package-manifests")" -eq 2 ] || die "push-xpkg.sh did not record two packages"
echo "ok: push-xpkg.sh pushed two packages through the pinned crossplane CLI and bound the index ${served}"
