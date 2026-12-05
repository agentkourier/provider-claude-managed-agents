#!/usr/bin/env bash
# Run the Go vulnerability scanner over the given module directories, or with none over every module of the
# repository but tools/: the provider's at the root, and the nested ones (test/livecheck) that ./... leaves out.
#
# govulncheck is a tool of tools/go.mod, which pins its version and checksums; `go tool -modfile` builds it from
# there, and it then scans each directory's own module. The tools module (the crossplane CLI that builds the package,
# and govulncheck itself) ships nothing and is not scanned by default.
set -euo pipefail

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
command -v go >/dev/null || die "go is required"

if [ "$#" -eq 0 ]; then
  command -v git >/dev/null || die "git is required to find the modules"
  set -- .
  while IFS= read -r mod; do
    dir=$(dirname -- "${mod}")
    [ "${dir}" = tools ] || set -- "$@" "${dir}"
  done < <(git -C "${ROOT}" ls-files -- '*/go.mod')
  cd "${ROOT}"
fi

status=0
for dir in "$@"; do
  [ -d "${dir}" ] || die "module directory does not exist: ${dir}"
  printf '==> govulncheck %s\n' "${dir}"
  (cd "${dir}" && go tool -modfile="${ROOT}/tools/go.mod" govulncheck ./...) || status=1
done
exit "${status}"
