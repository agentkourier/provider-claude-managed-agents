#!/usr/bin/env bash
# Tests of the release gate scripts, check-ci.sh and check-release.sh, against a fake gh that answers from JSON this
# script writes. Each case states what the gate must do: pass, or fail with a message that names the reason.
#
# Usage: test.sh (make test-scripts). Needs bash and jq.
set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
command -v jq >/dev/null || { echo "error: jq is required" >&2; exit 1; }

WORK=$(mktemp -d)
trap 'rm -rf "${WORK}"' EXIT

REPO=agentkourier/provider-claude-managed-agents
SHA=0123456789abcdef0123456789abcdef01234567

# The fake gh: `gh api [--header H] ENDPOINT` prints FAKE_GH_DIR's file for ENDPOINT, or fails as the real one does.
cat >"${WORK}/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
endpoint=${!#}
dir=${FAKE_GH_DIR:?}
case "${endpoint}" in
  */actions/workflows/*/runs\?*) w=${endpoint#*/actions/workflows/}; f="${dir}/${w%%/*}-runs.json" ;;
  */actions/runs/*/jobs\?*) id=${endpoint#*/actions/runs/}; f="${dir}/jobs-${id%%/*}.json" ;;
  */releases/tags/*)
    if [ -f "${dir}/release-error" ]; then cat "${dir}/release-error" >&2; exit 1; fi
    f="${dir}/release.json" ;;
  *) echo "fake gh: unexpected endpoint ${endpoint}" >&2; exit 2 ;;
esac
if [ ! -f "${f}" ]; then
  echo "gh: Not Found (HTTP 404)" >&2
  exit 1
fi
cat "${f}"
EOF
chmod +x "${WORK}/gh"
export GH="${WORK}/gh"

# run_json WORKFLOW ID STATUS CONCLUSION [EVENT] [BRANCH]: one workflow run of SHA.
run_json() {
  jq -n --argjson id "$2" --arg status "$3" --arg conclusion "$4" --arg event "${5:-push}" --arg branch "${6:-main}" \
    --arg sha "${SHA}" '{workflow_runs: [{id: $id, run_number: 1, run_attempt: 1, event: $event,
      head_branch: $branch, head_sha: $sha, status: $status, conclusion: (if $conclusion == "" then null else $conclusion end)}]}'
}

# jobs_json NAME=CONCLUSION...: a run's jobs.
jobs_json() {
  local j
  for j in "$@"; do jq -n --arg name "${j%%=*}" --arg c "${j#*=}" '{name: $name, status: "completed", conclusion: $c}'; done |
    jq -s '{jobs: .}'
}

CI_OK=(lint=success generate-check=success test=success build=success e2e=success)
SECURITY_OK=(govulncheck=success gitleaks=success 'trivy (linux-amd64)=success' 'trivy (linux-arm64)=success')

# fixture NAME: a directory with both workflows green; the caller then breaks one thing in it.
fixture() {
  local d="${WORK}/$1"
  mkdir -p "${d}"
  run_json ci.yml 100 completed success >"${d}/ci.yml-runs.json"
  jobs_json "${CI_OK[@]}" >"${d}/jobs-100.json"
  run_json security.yml 200 completed success >"${d}/security.yml-runs.json"
  jobs_json "${SECURITY_OK[@]}" >"${d}/jobs-200.json"
  echo "${d}"
}

failures=0
# expect pass|fail NAME PATTERN COMMAND...: run COMMAND; it must exit 0 (pass) or non-zero with PATTERN in its output.
expect() {
  local want=$1 name=$2 pattern=$3 out status
  shift 3
  set +e
  out=$("$@" 2>&1)
  status=$?
  set -e
  if [ "${want}" = pass ] && [ "${status}" -eq 0 ] && grep -qF -- "${pattern}" <<<"${out}"; then
    echo "ok: ${name}"
  elif [ "${want}" = fail ] && [ "${status}" -ne 0 ] && grep -qF -- "${pattern}" <<<"${out}"; then
    echo "ok: ${name}"
  else
    echo "FAIL: ${name}: wanted ${want} with '${pattern}', got exit ${status}:" >&2
    printf '%s\n' "${out}" >&2
    failures=$((failures + 1))
  fi
}

ci() { FAKE_GH_DIR=$1 "${HERE}/check-ci.sh" "${REPO}" "${SHA}" ci.yml security.yml; }

d=$(fixture success)
expect pass "both workflows green" "ok: security.yml run 200" ci "${d}"

d=$(fixture missing-job)
jobs_json lint=success generate-check=success test=success build=success >"${d}/jobs-100.json"
expect fail "a required job is missing" "required job 'e2e' is missing" ci "${d}"

d=$(fixture failed-job)
jobs_json "${SECURITY_OK[@]:0:3}" 'trivy (linux-arm64)=failure' >"${d}/jobs-200.json"
expect fail "a required job failed" "required job 'trivy (linux-arm64)' is failure" ci "${d}"

d=$(fixture extra-failure)
jobs_json "${CI_OK[@]}" extra=failure >"${d}/jobs-100.json"
expect fail "a job outside the list failed" "non-successful jobs: extra=failure" ci "${d}"

d=$(fixture skipped-job)
jobs_json "${CI_OK[@]}" extra=skipped >"${d}/jobs-100.json"
expect fail "a job was skipped" "unexpected skipped job(s): extra" ci "${d}"

d=$(fixture pending)
run_json ci.yml 100 in_progress "" >"${d}/ci.yml-runs.json"
expect fail "the run is still going" "run 100 is in_progress" ci "${d}"

d=$(fixture failed-run)
run_json security.yml 200 completed failure >"${d}/security.yml-runs.json"
expect fail "the run failed" "concluded 'failure'" ci "${d}"

d=$(fixture pr-only)
run_json ci.yml 100 completed success pull_request feature >"${d}/ci.yml-runs.json"
expect fail "only a pull request ran on the commit" "ci.yml: no push run on main exists" ci "${d}"

d=$(fixture no-run)
rm "${d}/security.yml-runs.json"
expect fail "the workflow's runs cannot be read" "could not read security.yml workflow runs" ci "${d}"

expect fail "a short SHA" "SHA must be a 40-character commit SHA" \
  env FAKE_GH_DIR="${WORK}" "${HERE}/check-ci.sh" "${REPO}" 0123456

release() { FAKE_GH_DIR=$1 "${HERE}/check-release.sh" "${REPO}" "$2"; }

d="${WORK}/release-none" && mkdir -p "${d}"
expect pass "no release for the tag" "no GitHub Release exists for v0.1.0" release "${d}" v0.1.0

d="${WORK}/release-published" && mkdir -p "${d}"
echo '{"tag_name": "v0.1.0", "draft": false}' >"${d}/release.json"
expect fail "the release exists" "release v0.1.0 already exists" release "${d}" v0.1.0

d="${WORK}/release-other-tag" && mkdir -p "${d}"
echo '{"tag_name": "v0.0.9", "draft": false}' >"${d}/release.json"
expect fail "GitHub answers with another tag's release" "GitHub returned release tag 'v0.0.9'" release "${d}" v0.1.0

d="${WORK}/release-auth" && mkdir -p "${d}"
echo 'gh: Bad credentials (HTTP 401)' >"${d}/release-error"
expect fail "the API refuses" "could not determine whether release v0.1.0 exists" release "${d}" v0.1.0

expect fail "a tag that is not a version" "TAG must be a version tag" release "${WORK}" main

[ "${failures}" -eq 0 ] || { echo "${failures} case(s) failed" >&2; exit 1; }
echo "all release gate cases passed"
