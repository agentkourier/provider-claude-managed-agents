#!/usr/bin/env bash
# Check a Trivy ignore file against the release vulnerability policy (SECURITY.md) before Trivy reads it.
#
#   check-trivyignore.sh [FILE]
#
# FILE defaults to the repository's .trivyignore.yaml. A missing file passes (nothing is ignored). Every entry needs a
# reason (statement), govulncheck evidence that the code does not reach the vulnerability (the Go vulnerability ID,
# `not called` or `not imported`, and the date checked), an expired_at date after today and at most 90 days after
# that check, and purls naming the Go packages (pkg:golang/...) it applies to; anything else, an unknown key, a purl
# or path Trivy could not use, or a file that is not one YAML document fails. The rules are in
# hack/security/trivyignore, which `go run` builds from the provider's module.
set -euo pipefail

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
[ "$#" -le 1 ] || die "usage: $0 [FILE]"
FILE=${1:-${ROOT}/.trivyignore.yaml}
case "${FILE}" in
  /*) ;;
  *) FILE="${PWD}/${FILE}" ;;
esac
command -v go >/dev/null || die "go is required"
go -C "${ROOT}" run ./hack/security/trivyignore "${FILE}"
