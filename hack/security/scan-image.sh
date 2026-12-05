#!/usr/bin/env bash
# Scan one image platform with the repository's release vulnerability policy.
#
# Usage: scan-image.sh IMAGE_REF PLATFORM OUTFILE
#
# IMAGE_REF may be a local tag or a registry reference. PLATFORM is one of the
# release platforms. OUTFILE is a SARIF report path; the report is written even
# when Trivy finds vulnerabilities so CI can retain it as an artifact.
#
# Trivy ignores only the findings in the repository's .trivyignore.yaml (TRIVYIGNORE selects another file), and only
# after check-trivyignore.sh has passed the file: every entry needs a reason, govulncheck evidence, an expiry and Go
# purls. When the file does not exist, Trivy is told to load no ignore file at all, not even a .trivyignore in the
# working directory. Nothing else may change what Trivy reports: it is told to load no config file (it would otherwise
# read a trivy.yaml in the working directory), and the scan refuses to run with any TRIVY_* variable set but
# TRIVY_BIN (refuse_trivy_env in trivy-lib.sh), since Trivy reads TRIVY_<FLAG> as that flag (TRIVY_IGNORE_STATUS or
# TRIVY_VEX would hide findings).
set -euo pipefail

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

[ "$#" -eq 3 ] || die "usage: $0 IMAGE_REF PLATFORM OUTFILE"
IMAGE_REF=$1
PLATFORM=$2
OUTFILE=$3
TRIVY_BIN=${TRIVY_BIN:-trivy}
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
# shellcheck source=hack/security/trivy-lib.sh
source "${ROOT}/hack/security/trivy-lib.sh"
TRIVYIGNORE=${TRIVYIGNORE:-${ROOT}/.trivyignore.yaml}

[ -n "${IMAGE_REF}" ] || die "IMAGE_REF must not be empty"
case "${PLATFORM}" in
  linux/amd64 | linux/arm64) ;;
  *) die "PLATFORM must be linux/amd64 or linux/arm64 (got '${PLATFORM}')" ;;
esac
[ -n "${OUTFILE}" ] || die "OUTFILE must not be empty"

if [[ "${TRIVY_BIN}" == */* ]]; then
  [ -x "${TRIVY_BIN}" ] || die "TRIVY_BIN is not executable: ${TRIVY_BIN}"
else
  command -v "${TRIVY_BIN}" >/dev/null || die "Trivy is required (set TRIVY_BIN or install trivy)"
fi

refuse_trivy_env

# An empty --ignorefile turns Trivy's ignore file off. A path given with --ignorefile that does not exist stops Trivy
# with "ignore file not found" (its report flags check that before reading the file), so an absent file is passed as
# the empty value.
"${ROOT}/hack/security/check-trivyignore.sh" "${TRIVYIGNORE}"
IGNOREFILE=
[ ! -e "${TRIVYIGNORE}" ] || IGNOREFILE=${TRIVYIGNORE}

mkdir -p "$(dirname -- "${OUTFILE}")"
"${TRIVY_BIN}" image \
  --config '' \
  --ignorefile "${IGNOREFILE}" \
  --platform "${PLATFORM}" \
  --scanners vuln \
  --severity HIGH,CRITICAL \
  --ignore-unfixed=false \
  --exit-code 1 \
  --format sarif \
  --output "${OUTFILE}" \
  --no-progress \
  "${IMAGE_REF}"

[ -s "${OUTFILE}" ] || die "Trivy did not write a SARIF report to ${OUTFILE}"
