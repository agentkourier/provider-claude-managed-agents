#!/usr/bin/env bash
# Lint the repository's GitHub Actions workflows with zizmor and fail on any finding. First proves the policy
# (.github/zizmor.yml) still fails each fixture under testdata/zizmor, so a loosened config cannot pass silently.
#
# Usage: lint-workflows.sh
# ZIZMOR_BIN selects a zizmor binary; without it the pinned release is installed (install-zizmor.sh). GH_TOKEN or
# GITHUB_TOKEN, when set, enables zizmor's online audits of the repository's workflows (impostor commits, known
# vulnerable actions); the fixtures are audited offline. It then fails on any `zizmor: ignore` comment in the
# workflows and on actions/cache in release.yml.
set -euo pipefail

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd -- "${SCRIPT_DIR}/../.." && pwd)
CONFIG="${ROOT}/.github/zizmor.yml"
FIXTURES="${SCRIPT_DIR}/testdata/zizmor"

if [ -z "${ZIZMOR_BIN:-}" ]; then
  ZIZMOR_BIN=$("${SCRIPT_DIR}/install-zizmor.sh")
fi
[ -x "${ZIZMOR_BIN}" ] || die "ZIZMOR_BIN is not executable: ${ZIZMOR_BIN}"
[ -f "${CONFIG}" ] || die "zizmor config does not exist: ${CONFIG}"

# --config: zizmor's own discovery looks for the config at the git root, which in a worktree is the main checkout's.
ARGS=(--config "${CONFIG}" --persona regular --no-progress --color never)

# Each fixture is named <audit>--<case>.yml and must produce a finding from <audit>.
found=0
for fixture in "${FIXTURES}"/*--*.yml; do
  [ -f "${fixture}" ] || continue
  found=$((found + 1))
  audit=$(basename -- "${fixture}")
  audit=${audit%%--*}
  output=$("${ZIZMOR_BIN}" "${ARGS[@]}" --offline --quiet "${fixture}" 2>&1) && die "zizmor passed ${fixture}"
  grep -F -- "[${audit}]:" <<<"${output}" >/dev/null || {
    printf '%s\n' "${output}" >&2
    die "zizmor did not report ${audit} for ${fixture}"
  }
done
[ "${found}" -gt 0 ] || die "no zizmor fixtures in ${FIXTURES}"
printf 'zizmor reported the expected finding for %d unsafe fixtures\n' "${found}"

cd "${ROOT}"
"${ZIZMOR_BIN}" "${ARGS[@]}" .

# An inline `# zizmor: ignore[...]` covers every finding whose span holds the comment (zizmor reports each trigger of an
# `on:` block as one finding spanning the whole block), so one ignore can hide more than its author meant. The workflows
# have none, and may not: fix the finding instead.
if grep -rn 'zizmor: ignore' .github/workflows; then
  die "a workflow suppresses a zizmor finding with an ignore comment; fix the finding instead"
fi
echo "no zizmor ignore comments in .github/workflows"

# A release restores no cache: a cache an earlier run wrote could change what the release builds, and zizmor v1.30.1's
# cache-poisoning audit does not see actions/cache/restore (.github/zizmor.yml).
if grep -nE 'uses:[[:space:]]*actions/cache' .github/workflows/release.yml; then
  die "release.yml uses actions/cache; a release restores no cache"
fi
echo "release.yml uses no actions/cache"
