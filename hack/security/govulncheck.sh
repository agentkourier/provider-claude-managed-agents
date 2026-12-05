#!/usr/bin/env bash
# Run the Go vulnerability scanner over a module directory (default: the current one).
#
# govulncheck is a tool of tools/go.mod, which pins its version and checksums; `go tool -modfile` builds it from
# there, and it then scans MODULE_DIR's own module.
set -euo pipefail

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
MODULE_DIR=${1:-.}

[ -d "${MODULE_DIR}" ] || die "module directory does not exist: ${MODULE_DIR}"
command -v go >/dev/null || die "go is required"
cd "${MODULE_DIR}"
go tool -modfile="${ROOT}/tools/go.mod" govulncheck ./...
