#!/usr/bin/env bash
# Tests of the release scripts against fakes: the gate's check-ci.sh and check-release.sh against a fake gh that answers
# from JSON this script writes, push-xpkg.sh's digest binding against a fake crossplane CLI and a fake crane, and
# sbom.sh's Trivy invocation against a fake Trivy. Each
# case states what the script must do: pass, or fail with a message that names the reason.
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

CI_OK=(lint=success generate-check=success test=success build=success e2e=success 'xpkg-e2e (floor)=success' 'xpkg-e2e (latest)=success')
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
jobs_json lint=success generate-check=success test=success build=success 'xpkg-e2e (floor)=success' 'xpkg-e2e (latest)=success' >"${d}/jobs-100.json"
expect fail "a required job is missing" "required job 'e2e' is missing" ci "${d}"

d=$(fixture missing-xpkg-floor)
jobs_json lint=success generate-check=success test=success build=success e2e=success 'xpkg-e2e (latest)=success' >"${d}/jobs-100.json"
expect fail "a required xpkg-e2e matrix leg is missing" "required job 'xpkg-e2e (floor)' is missing" ci "${d}"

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

# push-xpkg.sh: the fake crossplane logs FAKE_PUSH_LOG on stderr and exits FAKE_PUSH_EXIT (default 0); the fake crane
# prints FAKE_INDEX for `crane manifest`.
cat >"${WORK}/crossplane" <<'EOF'
#!/usr/bin/env bash
cat "${FAKE_PUSH_LOG}" >&2
exit "${FAKE_PUSH_EXIT:-0}"
EOF
cat >"${WORK}/crane" <<'EOF'
#!/usr/bin/env bash
[ "$1" = manifest ] || { echo "fake crane: unexpected $*" >&2; exit 2; }
cat "${FAKE_INDEX}"
EOF
chmod +x "${WORK}/crossplane" "${WORK}/crane"
PKG=ghcr.io/agentkourier/provider-claude-managed-agents
AMD=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
ARM=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
OTHER=sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc
touch "${WORK}/amd64.xpkg" "${WORK}/arm64.xpkg"

# push_log REPOSITORY DIGEST...: xpkg push --verbose's log for packages pushed to REPOSITORY by those digests.
push_log() {
  local repo=$1 d
  shift
  for d in "$@"; do
    printf '2026-12-05T09:27:10Z\tDEBUG\tPushed package\t{"path": "x.xpkg", "ref": "%s@%s"}\n' "${repo}" "${d}"
  done
  printf '2026-12-05T09:27:10Z\tDEBUG\tWrote OCI index\t{"ref": "%s:v0.1.0", "manifests": %d}\n' "${repo}" "$#"
}

# index_json MEDIA_TYPE ARCH=DIGEST...: a document of that media type listing those manifests.
index_json() {
  local mt=$1 m
  shift
  for m in "$@"; do
    jq -n --arg a "${m%%=*}" --arg d "${m#*=}" '{mediaType: "application/vnd.docker.distribution.manifest.v2+json",
      size: 2773, digest: $d, platform: {architecture: $a, os: "linux"}}'
  done | jq -cs --arg mt "${mt}" '{schemaVersion: 2, mediaType: $mt, manifests: .}'
}
OCI_INDEX=application/vnd.oci.image.index.v1+json

# push_case NAME LOG INDEX: a case directory holding xpkg push's log and what crane reads back for the tag.
push_case() {
  local d="${WORK}/$1"
  mkdir -p "${d}"
  printf '%s\n' "$2" >"${d}/log"
  printf '%s' "$3" >"${d}/index"
  echo "${d}"
}

# push DIR [EXIT]: push-xpkg.sh with DIR's log and index, the fake push exiting EXIT (default 0), writing into DIR.
push() {
  FAKE_PUSH_LOG="$1/log" FAKE_INDEX="$1/index" FAKE_PUSH_EXIT="${2:-0}" CROSSPLANE="${WORK}/crossplane" \
    CRANE="${WORK}/crane" "${HERE}/push-xpkg.sh" "${PKG}:v0.1.0" "$1" "${WORK}/amd64.xpkg" "${WORK}/arm64.xpkg"
}

d=$(push_case push-ok "$(push_log "${PKG}" "${AMD}" "${ARM}")" "$(index_json "${OCI_INDEX}" amd64="${AMD}" arm64="${ARM}")")
if command -v sha256sum >/dev/null; then want=$(sha256sum "${d}/index"); else want=$(shasum -a 256 "${d}/index"); fi
want=sha256:${want%% *}
expect pass "the tag's index lists exactly the pushed packages" "pushed ${PKG}@${want}" push "${d}"
expect pass "the digest is the sha256 of the index read back" "${want}" cat "${d}/package-digest"
expect pass "each platform's manifest is recorded" "linux/arm64 ${ARM}" cat "${d}/package-manifests"

d=$(push_case push-extra "$(push_log "${PKG}" "${AMD}" "${ARM}")" \
  "$(index_json "${OCI_INDEX}" amd64="${AMD}" arm64="${ARM}" arm64="${OTHER}")")
expect fail "the tag's index lists a manifest this run did not push" "lists manifests other than the packages" push "${d}"

d=$(push_case push-missing "$(push_log "${PKG}" "${AMD}" "${ARM}")" "$(index_json "${OCI_INDEX}" amd64="${AMD}")")
expect fail "the tag's index lacks a pushed package" "lists manifests other than the packages" push "${d}"

d=$(push_case push-replaced "$(push_log "${PKG}" "${AMD}" "${ARM}")" \
  "$(index_json "${OCI_INDEX}" amd64="${OTHER}" arm64="${ARM}")")
expect fail "the tag's index names another manifest" "lists manifests other than the packages" push "${d}"

d=$(push_case push-not-index "$(push_log "${PKG}" "${AMD}" "${ARM}")" \
  "$(index_json application/vnd.oci.image.manifest.v1+json amd64="${AMD}" arm64="${ARM}")")
expect fail "the tag holds something other than an OCI index" "is not an OCI image index" push "${d}"

d=$(push_case push-other-repo "$(push_log ghcr.io/someone/else "${AMD}" "${ARM}")" \
  "$(index_json "${OCI_INDEX}" amd64="${AMD}" arm64="${ARM}")")
expect fail "the log names another repository" "logged 0 package digest(s)" push "${d}"

d=$(push_case push-one-logged "$(push_log "${PKG}" "${AMD}")" "$(index_json "${OCI_INDEX}" amd64="${AMD}" arm64="${ARM}")")
expect fail "the log names fewer packages than were pushed" "logged 1 package digest(s)" push "${d}"

d=$(push_case push-failed "$(push_log "${PKG}" "${AMD}")" "")
expect fail "xpkg push fails" "crossplane xpkg push to ${PKG}:v0.1.0 failed" push "${d}" 1

expect fail "a single package" "two packages or more" \
  env CROSSPLANE="${WORK}/crossplane" CRANE="${WORK}/crane" "${HERE}/push-xpkg.sh" "${PKG}:v0.1.0" "${WORK}" \
  "${WORK}/amd64.xpkg"

# compare-image.sh, against an OCI layout this script writes: an index of an amd64 and an arm64 image and one of
# BuildKit's attestation manifests, read from an OCI archive and, through a fake crane, as a registry.
OCI="${WORK}/oci"
mkdir -p "${OCI}/blobs/sha256"
# put JSON: store JSON as a blob of the layout and print its digest.
put() {
  local f="${WORK}/blob.json" hex
  printf '%s' "$1" >"${f}"
  if command -v sha256sum >/dev/null; then hex=$(sha256sum "${f}"); else hex=$(shasum -a 256 "${f}"); fi
  hex=${hex%% *}
  mv "${f}" "${OCI}/blobs/sha256/${hex}"
  echo "sha256:${hex}"
}
L1=sha256:1111111111111111111111111111111111111111111111111111111111111111
L2=sha256:2222222222222222222222222222222222222222222222222222222222222222
L3=sha256:3333333333333333333333333333333333333333333333333333333333333333
image_of() { # ARCH DIFF_ID...: an image manifest whose config has those layers
  local arch=$1 config
  shift
  config=$(put "$(jq -cn --arg a "${arch}" '{architecture: $a, os: "linux", rootfs: {type: "layers", diff_ids: $ARGS.positional}}' --args "$@")")
  put "$(jq -cn --arg c "${config}" '{schemaVersion: 2, config: {digest: $c}, layers: []}')"
}
amd=$(image_of amd64 "${L1}" "${L2}")
arm=$(image_of arm64 "${L1}" "${L3}")
att=$(put '{"schemaVersion": 2, "config": {"digest": "sha256:0"}, "layers": []}')
INDEX_DIGEST=$(put "$(jq -cn --arg amd "${amd}" --arg arm "${arm}" --arg att "${att}" '{schemaVersion: 2, manifests: [
  {digest: $amd, platform: {os: "linux", architecture: "amd64"}},
  {digest: $arm, platform: {os: "linux", architecture: "arm64"}},
  {digest: $att, platform: {os: "unknown", architecture: "unknown"}}]}')")
jq -cn --arg d "${INDEX_DIGEST}" '{schemaVersion: 2, manifests: [{digest: $d}]}' >"${OCI}/index.json"
tar -cf "${WORK}/image.oci.tar" -C "${OCI}" index.json blobs
# The same layout with every member under ./, as tar writes a directory given as `.`.
tar -cf "${WORK}/image-dot.oci.tar" -C "${OCI}" .
cat >"${WORK}/crane-oci" <<'EOF'
#!/usr/bin/env bash
case "$1" in manifest | blob) d=${2#*@}; cat "${FAKE_OCI}/blobs/sha256/${d#sha256:}" ;; *) exit 2 ;; esac
EOF
chmod +x "${WORK}/crane-oci"

# scanned CASE AMD64_DIFF_IDS ARM64_DIFF_IDS: a case directory holding the scanned images' layers.
scanned() {
  local d="${WORK}/$1"
  mkdir -p "${d}"
  echo "$2" >"${d}/diff-ids-amd64.json"
  echo "$3" >"${d}/diff-ids-arm64.json"
  echo "${d}"
}
compare() { CRANE="${WORK}/crane-oci" FAKE_OCI="${OCI}" "${HERE}/compare-image.sh" "$@"; }

d=$(scanned image-same "[\"${L1}\",\"${L2}\"]" "[\"${L1}\",\"${L3}\"]")
expect pass "the archive's images have the scanned layers" "ok: linux/arm64 ${arm}" \
  compare "${WORK}/image.oci.tar" "${INDEX_DIGEST}" "${d}" linux/amd64 linux/arm64
expect pass "each platform image is recorded, the attestation left out" "linux/amd64 ${amd}" cat "${d}/image-manifests"
expect pass "an archive whose members start with ./" "ok: linux/arm64 ${arm}" \
  compare "${WORK}/image-dot.oci.tar" "${INDEX_DIGEST}" "${d}" linux/amd64 linux/arm64
expect pass "the registry's images have the scanned layers" "ok: linux/amd64 ${amd}" \
  compare ghcr.io/o/controller "${INDEX_DIGEST}" "${d}" linux/amd64 linux/arm64

d=$(scanned image-rebuilt "[\"${L1}\",\"${L2}\"]" "[\"${L1}\",\"${L2}\"]")
expect fail "a platform image's layers differ from the scanned image's" "linux/arm64: the image ${arm} has layers" \
  compare "${WORK}/image.oci.tar" "${INDEX_DIGEST}" "${d}" linux/amd64 linux/arm64
expect fail "the same through the registry" "linux/arm64: the image ${arm} has layers" \
  compare ghcr.io/o/controller "${INDEX_DIGEST}" "${d}" linux/amd64 linux/arm64

d=$(scanned image-platforms "[\"${L1}\",\"${L2}\"]" "[\"${L1}\",\"${L3}\"]")
expect fail "the index lacks a platform" "the image index holds linux/amd64 linux/arm64, not linux/amd64 linux/arm64 linux/s390x" \
  compare "${WORK}/image.oci.tar" "${INDEX_DIGEST}" "${d}" linux/amd64 linux/arm64 linux/s390x

tar -cf "${WORK}/not-oci.tar" -C "${OCI}" index.json
expect fail "an archive without blobs" "has no blobs/sha256/ members" \
  compare "${WORK}/not-oci.tar" "${INDEX_DIGEST}" "${d}" linux/amd64 linux/arm64

# sbom.sh against a fake Trivy that logs its arguments to FAKE_TRIVY_LOG, one per line, and writes an SBOM of
# FAKE_SBOM_PACKAGES packages (default 1). Like Trivy, it loads its config file (--config, default trivy.yaml in the
# working directory) unless the path is empty, and logs that it did.
cat >"${WORK}/trivy" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"${FAKE_TRIVY_LOG}"
config=trivy.yaml
out=/dev/null
while [ "$#" -gt 0 ]; do
  case "$1" in
    --output) out=$2 ;;
    --config) config=$2 ;;
  esac
  shift
done
if [ -n "${config}" ] && [ -f "${config}" ]; then echo "loaded config ${config}" >>"${FAKE_TRIVY_LOG}"; fi
jq -n --argjson n "${FAKE_SBOM_PACKAGES:-1}" '{spdxVersion: "SPDX-2.3", packages: [range($n) | {name: "p"}]}' >"${out}"
EOF
chmod +x "${WORK}/trivy"
SBOM_DIR="${WORK}/sbom"
mkdir -p "${SBOM_DIR}"
touch "${SBOM_DIR}/provider-amd64.xpkg"
# sbom [VAR=VALUE]...: sbom.sh on SBOM_DIR's package with the fake Trivy and those variables; then prints the fake's
# log (its arguments, one per line, and a loaded config).
sbom() {
  rm -f "${WORK}/trivy.log" "${WORK}/sbom.json"
  env "$@" TRIVY_BIN="${WORK}/trivy" FAKE_TRIVY_LOG="${WORK}/trivy.log" \
    "${HERE}/sbom.sh" "${SBOM_DIR}/provider-amd64.xpkg" "${WORK}/sbom.json" || return
  cat "${WORK}/trivy.log"
}
# sbom_args: the fake's arguments on one line, an empty one as ''.
sbom_args() { sbom "$@" | grep -v '^loaded config' | sed "s/^$/''/" | tr '\n' ' '; }
# no_trivy NAME: fails the case NAME if Trivy ran in the last sbom.
no_trivy() {
  [ ! -f "${WORK}/trivy.log" ] || { echo "FAIL: $1: Trivy ran" >&2; failures=$((failures + 1)); }
}

expect pass "the SBOM's Trivy loads no config file and reads the package by name" \
  "image --config '' --input provider-amd64.xpkg --format spdx-json --output ${WORK}/sbom.json" sbom_args
# A trivy.yaml where Trivy runs, which it would load by default; the fake logs loading it.
printf 'pkg:\n  types: [os]\n' >"${SBOM_DIR}/trivy.yaml"
fake_default() {
  (cd "${SBOM_DIR}" && FAKE_TRIVY_LOG="${WORK}/trivy.log" "${WORK}/trivy" image x) && cat "${WORK}/trivy.log"
}
expect pass "the fake Trivy loads a trivy.yaml by default" "loaded config trivy.yaml" fake_default
out=$(sbom 2>&1) || true
if grep -q '^loaded config' <<<"${out}" || ! grep -qx -- --config <<<"${out}"; then
  echo "FAIL: the SBOM's Trivy loads a trivy.yaml where it runs: ${out}" >&2
  failures=$((failures + 1))
else
  echo "ok: the SBOM's Trivy does not load a trivy.yaml where it runs"
fi
rm "${SBOM_DIR}/trivy.yaml"
expect fail "TRIVY_SKIP_FILES is refused before the SBOM's Trivy runs" \
  "TRIVY_SKIP_FILES is set; Trivy runs here with no TRIVY_* variable but TRIVY_BIN" sbom TRIVY_SKIP_FILES=usr/bin/x
no_trivy "TRIVY_SKIP_FILES was set"
expect fail "TRIVY_PKG_TYPES is refused before the SBOM's Trivy runs" "TRIVY_PKG_TYPES is set" sbom TRIVY_PKG_TYPES=os
no_trivy "TRIVY_PKG_TYPES was set"
expect pass "a variable that only contains TRIVY_ is not refused" "--config" sbom MY_TRIVY_PKG_TYPES=os
expect fail "an SBOM without packages" "Trivy wrote no SPDX SBOM of ${SBOM_DIR}/provider-amd64.xpkg" \
  sbom FAKE_SBOM_PACKAGES=0

[ "${failures}" -eq 0 ] || { echo "${failures} case(s) failed" >&2; exit 1; }
echo "all release script cases passed"
