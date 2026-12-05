#!/usr/bin/env bash
# Write a Crossplane package file's SPDX SBOM with Trivy; the release workflow attests it on the package's digest.
#
# Usage: sbom.sh XPKG OUTFILE
#
# Trivy reads XPKG (a Docker image archive) from XPKG's own directory, so the SBOM names it by its file name. The SPDX
# format turns Trivy's vulnerability scan off, so it needs no database. Nothing but this script's flags may change
# what the SBOM lists: Trivy is told to load no config file (it would otherwise read a trivy.yaml in its working
# directory), and the script refuses to run with any TRIVY_* variable set but TRIVY_BIN (refuse_trivy_env in
# hack/security/trivy-lib.sh), since TRIVY_SKIP_FILES, TRIVY_SKIP_DIRS or TRIVY_PKG_TYPES would drop packages. It
# fails unless the SBOM is SPDX and lists a package. TRIVY_BIN selects the Trivy binary (default: trivy on PATH).
set -euo pipefail

die() {
  echo "error: $*" >&2
  exit 1
}

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
# shellcheck source=hack/security/trivy-lib.sh
source "${ROOT}/hack/security/trivy-lib.sh"

[ "$#" -eq 2 ] || die "usage: $0 XPKG OUTFILE"
XPKG=$1
OUTFILE=$2
TRIVY_BIN=${TRIVY_BIN:-trivy}
[ -f "${XPKG}" ] || die "XPKG is not a file: ${XPKG}"
[ -n "${OUTFILE}" ] || die "OUTFILE must not be empty"
command -v jq >/dev/null || die "jq is required"
refuse_trivy_env

mkdir -p "$(dirname -- "${OUTFILE}")"
OUTFILE="$(cd "$(dirname -- "${OUTFILE}")" && pwd)/$(basename -- "${OUTFILE}")"
(cd "$(dirname -- "${XPKG}")" && "${TRIVY_BIN}" image --config '' --input "$(basename -- "${XPKG}")" \
  --format spdx-json --output "${OUTFILE}" --no-progress --quiet)
jq -e '.spdxVersion and (.packages | length > 0)' "${OUTFILE}" >/dev/null || die "Trivy wrote no SPDX SBOM of ${XPKG}"
