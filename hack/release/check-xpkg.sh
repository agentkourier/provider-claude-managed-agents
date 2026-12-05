#!/usr/bin/env bash
# Check that a built package holds what package/ holds: the Provider metadata named provider-claude-managed-agents,
# and exactly the CustomResourceDefinitions of package/crds, no more and no fewer. Prints the CRDs' names.
#
#   check-xpkg.sh XPKG_FILE
#
# CROSSPLANE, the crossplane CLI to run, defaults to the tools module's (tools/go.mod).
set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd "${HERE}/../.." && pwd)

die() {
  echo "error: $*" >&2
  exit 1
}

[ $# -eq 1 ] || die "usage: check-xpkg.sh XPKG_FILE"
XPKG=$1
[ -f "${XPKG}" ] || die "no package at ${XPKG}"
read -r -a CROSSPLANE <<<"${CROSSPLANE:-go tool -modfile=${ROOT}/tools/go.mod crossplane}"

work=$(mktemp -d)
trap 'rm -rf "${work}"' EXIT

# crd_names: the metadata.name of each CustomResourceDefinition in the YAML stream on stdin, sorted. Generated YAML
# puts kind and metadata at the top level of each document, with name two spaces in under metadata.
crd_names() {
  awk '
    function flush() { if (kind == "CustomResourceDefinition" && name != "") print name; kind = ""; name = ""; meta = 0 }
    /^---/ { flush(); next }
    /^kind: / { kind = $2 }
    /^metadata:/ { meta = 1; next }
    /^[^ ]/ { meta = 0 }
    meta && /^  name: / { name = $2 }
    END { flush() }
  ' | sort
}

"${CROSSPLANE[@]}" xpkg extract --from-xpkg "${XPKG}" -o "${work}/package.gz" >/dev/null
gunzip -c "${work}/package.gz" >"${work}/package.yaml"

grep -q '^kind: Provider$' "${work}/package.yaml" || die "${XPKG} has no Provider metadata"
grep -q '^  name: provider-claude-managed-agents$' "${work}/package.yaml" ||
  die "${XPKG}'s metadata does not name provider-claude-managed-agents"

got=$(crd_names <"${work}/package.yaml")
want=$(for f in "${ROOT}"/package/crds/*.yaml; do echo ---; cat "${f}"; done | crd_names)
[ -n "${want}" ] || die "package/crds holds no CustomResourceDefinition"
if [ "${got}" != "${want}" ]; then
  diff <(echo "${want}") <(echo "${got}") >&2 || true
  die "${XPKG}'s CRDs differ from package/crds (< package/crds, > the package)"
fi
printf '%s\n' "${got}"
echo "ok: ${XPKG} holds the Provider metadata and the $(grep -c . <<<"${got}") CRDs of package/crds"
