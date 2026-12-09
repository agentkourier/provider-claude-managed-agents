#!/usr/bin/env bash
# Offline tests of hack/ci/xpkg-e2e.sh: shellcheck (when installed), pin loading and validation, Crossplane chart
# checksum enforcement, runtime/SafeStart/RBAC/DRC assertions, and Vault/Agent lifecycle checks against a fake kubectl.
#
# Usage: test-xpkg-e2e.sh (make test-scripts). Needs bash.
# shellcheck source-path=SCRIPTDIR
set -euo pipefail

HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
TARGET="${HERE}/xpkg-e2e.sh"

WORK=$(mktemp -d)
trap 'rm -rf "${WORK}"' EXIT

failures=0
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

# Syntax and static analysis of CI scripts.
check_syntax() {
  bash -n "${TARGET}" && bash -n "${HERE}/test-xpkg-e2e.sh" && echo "syntax ok"
}
expect pass "bash -n accepts xpkg-e2e.sh and test-xpkg-e2e.sh" "syntax ok" check_syntax

check_shellcheck() {
  shellcheck -x "${TARGET}" "${HERE}/test-xpkg-e2e.sh" "${HERE}/install-kind-tools.sh" && echo "shellcheck ok"
}
if command -v shellcheck >/dev/null; then
  expect pass "shellcheck passes on hack/ci scripts" "shellcheck ok" check_shellcheck
fi

source_target() {
  # shellcheck source=xpkg-e2e.sh
  source "${TARGET}"
}

# Pin loading from hack/demo.sh and Dockerfile.
run_load_pins() (
  set -euo pipefail
  unset CROSSPLANE_CHART_VERSION CROSSPLANE_CHART_SHA256 CROSSPLANE_IMAGE \
    KIND_NODE_IMAGE REGISTRY_IMAGE DISTROLESS_IMAGE
  local arg
  for arg in "$@"; do
    case "${arg}" in
      CROSSPLANE_CHART_VERSION=*) CROSSPLANE_CHART_VERSION=${arg#*=} ;;
      CROSSPLANE_CHART_SHA256=*) CROSSPLANE_CHART_SHA256=${arg#*=} ;;
      CROSSPLANE_IMAGE=*) CROSSPLANE_IMAGE=${arg#*=} ;;
      KIND_NODE_IMAGE=*) KIND_NODE_IMAGE=${arg#*=} ;;
      REGISTRY_IMAGE=*) REGISTRY_IMAGE=${arg#*=} ;;
      DISTROLESS_IMAGE=*) DISTROLESS_IMAGE=${arg#*=} ;;
      *) echo "unknown override: ${arg}" >&2; return 2 ;;
    esac
  done
  source_target
  load_pins
  printf 'version=%s\nimage=%s\ndistroless=%s\n' \
    "${CROSSPLANE_CHART_VERSION}" "${CROSSPLANE_IMAGE}" "${DISTROLESS_IMAGE}"
)

expect pass "load_pins reads verified pins from hack/demo.sh and Dockerfile" "distroless=gcr.io/distroless/" \
  run_load_pins
expect fail "load_pins rejects mismatched CROSSPLANE_IMAGE tag" "not v2.4.0@sha256:" \
  run_load_pins CROSSPLANE_CHART_VERSION=2.4.0
expect fail "load_pins rejects unpinned REGISTRY_IMAGE" "REGISTRY_IMAGE must be pinned by sha256 digest" \
  run_load_pins REGISTRY_IMAGE=docker.io/library/registry:3.1.3
expect fail "load_pins rejects bad CROSSPLANE_CHART_SHA256" "invalid CROSSPLANE_CHART_SHA256" \
  run_load_pins CROSSPLANE_CHART_SHA256=not-a-sha256

# install_crossplane refuses a chart whose sha256 does not match the pin.
run_chart_check() (
  set -euo pipefail
  local payload=$1 want_sha=$2
  source_target
  STATE="${WORK}/chart-${RANDOM}"
  CROSSPLANE_CHART_VERSION=2.5.0
  CROSSPLANE_CHART_SHA256="${want_sha}"
  CROSSPLANE_IMAGE="xpkg.crossplane.io/crossplane/crossplane:v2.5.0@sha256:$(printf '%064d' 0)"
  download_crossplane_chart() { printf '%s' "${payload}" >"$1"; }
  h() { printf 'helm %s\n' "$*"; }
  install_crossplane
)

printf 'good-chart-bytes' >"${WORK}/good-chart"
if command -v sha256sum >/dev/null; then
  GOOD_SHA=$(sha256sum "${WORK}/good-chart" | cut -d' ' -f1)
else
  GOOD_SHA=$(shasum -a 256 "${WORK}/good-chart" | cut -d' ' -f1)
fi
BAD_SHA=$(printf '0%.0s' {1..64})

expect pass "install_crossplane installs when chart sha256 matches" "helm upgrade --install crossplane" \
  run_chart_check "good-chart-bytes" "${GOOD_SHA}"
expect fail "install_crossplane fails closed on chart sha256 mismatch" "nothing installed" \
  run_chart_check "tampered-chart-bytes" "${BAD_SHA}"

# package_crd_names lists all 9 CRDs from package/crds.
count_package_crds() (
  set -euo pipefail
  source_target
  local n
  n=$(package_crd_names | wc -l | tr -d ' ')
  echo "count=${n}"
)
expect pass "package_crd_names finds all 9 package CRDs" "count=9" count_package_crds

# Fake kubectl helper for verify_provider_runtime and verify_mr_lifecycle tests.
run_verify_runtime() (
  set -euo pipefail
  source_target
  EXPECTED_PROVIDER_IMAGE="provider-claude-managed-agents:xpkg-e2e-abc123"
  local fake_caps="SafeStart"
  local fake_args="--debug --poll=15s"
  local fake_image="provider-claude-managed-agents:xpkg-e2e-abc123"
  local fake_mrd_state="Active"
  local fake_cani_fail=""
  local fake_logs="starting controller manager"
  local arg
  for arg in "$@"; do
    case "${arg}" in
      FAKE_CAPS=*) fake_caps=${arg#*=} ;;
      FAKE_ARGS=*) fake_args=${arg#*=} ;;
      FAKE_IMAGE=*) fake_image=${arg#*=} ;;
      FAKE_MRD_STATE=*) fake_mrd_state=${arg#*=} ;;
      FAKE_CANI_FAIL=*) fake_cani_fail=${arg#*=} ;;
      FAKE_LOGS=*) fake_logs=${arg#*=} ;;
      *) echo "unknown override: ${arg}" >&2; return 2 ;;
    esac
  done
  k() {
    case "$*" in
      "get providers.pkg.crossplane.io/"*"-o jsonpath={.status.currentRevision}")
        echo "provider-claude-managed-agents-rev1" ;;
      "get providerrevisions.pkg.crossplane.io/"*"-o jsonpath={.status.capabilities[*]}")
        echo "${fake_caps}" ;;
      "-n crossplane-system rollout status deployment/"*)
        return 0 ;;
      "-n crossplane-system get deployment/"*"args[*]}")
        echo "${fake_args}" ;;
      "-n crossplane-system get deployment/"*"image}")
        echo "${fake_image}" ;;
      "-n crossplane-system get deployment/"*"serviceAccountName}")
        echo "provider-claude-managed-agents-rev1" ;;
      "wait managedresourcedefinitions.apiextensions.crossplane.io/"*)
        return 0 ;;
      "get managedresourcedefinitions.apiextensions.crossplane.io/"*"spec.state}")
        echo "${fake_mrd_state}" ;;
      "wait crd/"*)
        return 0 ;;
      "auth can-i "*)
        if [ -n "${fake_cani_fail}" ] && grep -qF -- "${fake_cani_fail}" <<<"$*"; then
          return 1
        fi
        echo "yes" ;;
      "-n crossplane-system logs deployment/"*" -c package-runtime")
        echo "${fake_logs}" ;;
      *)
        echo "unexpected kubectl call: $*" >&2
        return 2 ;;
    esac
  }
  verify_provider_runtime
)

expect pass "verify_provider_runtime passes when SafeStart, DRC, CRDs, and RBAC are healthy" \
  "verified SafeStart MRDs, all CRDs, DeploymentRuntimeConfig, and RBAC grants" \
  run_verify_runtime
expect fail "verify_provider_runtime fails when SafeStart capability is absent" \
  "do not include SafeStart" \
  run_verify_runtime 'FAKE_CAPS='
expect fail "verify_provider_runtime fails when DeploymentRuntimeConfig args did not apply" \
  "DeploymentRuntimeConfig args did not apply" \
  run_verify_runtime 'FAKE_ARGS=--debug'
expect fail "verify_provider_runtime fails when an MRD is Inactive" \
  "want Active" \
  run_verify_runtime 'FAKE_MRD_STATE=Inactive'
expect fail "verify_provider_runtime fails when RBAC grant is missing" \
  "RBAC-manager grant missing" \
  run_verify_runtime 'FAKE_CANI_FAIL=customresourcedefinitions'
expect fail "verify_provider_runtime checks Vault status subresource via --subresource=status" \
  "RBAC-manager grant missing" \
  run_verify_runtime 'FAKE_CANI_FAIL=--subresource=status'
expect fail "verify_provider_runtime checks cluster-wide Secret read via -A" \
  "RBAC-manager grant missing" \
  run_verify_runtime 'FAKE_CANI_FAIL=get secrets -A'
expect fail "verify_provider_runtime fails if pod logs SafeStart disabled" \
  "provider pod disabled SafeStart" \
  run_verify_runtime 'FAKE_LOGS=Provider has missing RBAC permissions for watching CRDs, controller SafeStart capability will be disabled'

# verify_mr_lifecycle against fake kubectl.
run_mr_lifecycle() (
  set -euo pipefail
  source_target
  local fake_vault_ext="vlt_01abc"
  local fake_agent_ext="agent_01xyz"
  local fake_vault_id="vlt_01abc"
  local fake_agent_id="agent_01xyz"
  local arg
  for arg in "$@"; do
    case "${arg}" in
      FAKE_VAULT_EXT=*) fake_vault_ext=${arg#*=} ;;
      FAKE_AGENT_EXT=*) fake_agent_ext=${arg#*=} ;;
      FAKE_VAULT_ID=*) fake_vault_id=${arg#*=} ;;
      FAKE_AGENT_ID=*) fake_agent_id=${arg#*=} ;;
      *) echo "unknown override: ${arg}" >&2; return 2 ;;
    esac
  done
  k() {
    case "$*" in
      *"create secret generic fakeapi-creds"*)
        cat >/dev/null
        echo "apiVersion: v1" ;;
      *"apply "*)
        cat >/dev/null ;;
      "-n xpkg-e2e wait "*)
        return 0 ;;
      *"get vaults."*"external-name}")
        echo "${fake_vault_ext}" ;;
      *"get vaults."*"atProvider.id}")
        echo "${fake_vault_id}" ;;
      *"get agents."*"external-name}")
        echo "${fake_agent_ext}" ;;
      *"get agents."*"atProvider.id}")
        echo "${fake_agent_id}" ;;
      *"delete "*)
        return 0 ;;
      "-n xpkg-e2e get "*"-o name --ignore-not-found")
        echo "" ;;
      *)
        echo "unexpected kubectl call: $*" >&2
        return 2 ;;
    esac
  }
  verify_mr_lifecycle
)

expect pass "verify_mr_lifecycle reconciles and deletes Vault and Agent" \
  "Vault and Agent deleted cleanly" \
  run_mr_lifecycle
expect fail "verify_mr_lifecycle rejects unexpected Vault external-name" \
  "want vlt_*" \
  run_mr_lifecycle 'FAKE_VAULT_EXT='
expect fail "verify_mr_lifecycle rejects unexpected Agent external-name" \
  "want agent_*" \
  run_mr_lifecycle 'FAKE_AGENT_EXT=wrong'

# Usage error on bad argument.
expect fail "bad flag prints usage" "usage:" "${TARGET}" --unknown

[ "${failures}" -eq 0 ] || { echo "${failures} case(s) failed" >&2; exit 1; }
echo "all xpkg-e2e script cases passed"
