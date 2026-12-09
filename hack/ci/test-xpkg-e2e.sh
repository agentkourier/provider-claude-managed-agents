#!/usr/bin/env bash
# Offline tests of hack/ci/xpkg-e2e.sh: shellcheck (when installed), pin loading and validation, Crossplane chart
# checksum enforcement, runtime/SafeStart/RBAC/DRC assertions, and Vault/Agent lifecycle checks against a fake kubectl.
#
# Usage: test-xpkg-e2e.sh (make test-scripts). Needs bash.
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
expect pass "bash -n accepts xpkg-e2e.sh and test-xpkg-e2e.sh" "syntax ok" \
  bash -c 'bash -n "$1" && bash -n "$2" && echo "syntax ok"' _ "${TARGET}" "${HERE}/test-xpkg-e2e.sh"

if command -v shellcheck >/dev/null; then
  expect pass "shellcheck passes on hack/ci scripts" "shellcheck ok" \
    bash -c 'shellcheck -x "$1" "$2" "$3" && echo "shellcheck ok"' _ \
      "${TARGET}" "${HERE}/test-xpkg-e2e.sh" "${HERE}/install-kind-tools.sh"
fi

# Pin loading from hack/demo.sh and Dockerfile.
run_load_pins() {
  env -u CROSSPLANE_CHART_VERSION -u CROSSPLANE_CHART_SHA256 -u CROSSPLANE_IMAGE \
    -u KIND_NODE_IMAGE -u REGISTRY_IMAGE -u DISTROLESS_IMAGE \
    "$@" bash -c '
      set -euo pipefail
      source "$1"
      load_pins
      printf "version=%s\nimage=%s\ndistroless=%s\n" \
        "${CROSSPLANE_CHART_VERSION}" "${CROSSPLANE_IMAGE}" "${DISTROLESS_IMAGE}"
    ' _ "${TARGET}"
}

expect pass "load_pins reads verified pins from hack/demo.sh and Dockerfile" "distroless=gcr.io/distroless/" \
  run_load_pins
expect fail "load_pins rejects mismatched CROSSPLANE_IMAGE tag" "not v2.4.0@sha256:" \
  run_load_pins CROSSPLANE_CHART_VERSION=2.4.0
expect fail "load_pins rejects unpinned REGISTRY_IMAGE" "REGISTRY_IMAGE must be pinned by sha256 digest" \
  run_load_pins REGISTRY_IMAGE=docker.io/library/registry:3.1.3
expect fail "load_pins rejects bad CROSSPLANE_CHART_SHA256" "invalid CROSSPLANE_CHART_SHA256" \
  run_load_pins CROSSPLANE_CHART_SHA256=not-a-sha256

# install_crossplane refuses a chart whose sha256 does not match the pin.
run_chart_check() {
  local payload=$1 want_sha=$2
  bash -c '
    set -euo pipefail
    source "$1"
    STATE="$2"
    PAYLOAD="$3"
    CROSSPLANE_CHART_VERSION=2.5.0
    CROSSPLANE_CHART_SHA256="$4"
    CROSSPLANE_IMAGE="xpkg.crossplane.io/crossplane/crossplane:v2.5.0@sha256:$(printf "%064d" 0)"
    download_crossplane_chart() { printf "%s" "${PAYLOAD}" >"$1"; }
    h() { printf "helm %s\n" "$*"; }
    install_crossplane
  ' _ "${TARGET}" "${WORK}/chart-${RANDOM}" "${payload}" "${want_sha}"
}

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
expect pass "package_crd_names finds all 9 package CRDs" "count=9" \
  bash -c 'set -euo pipefail; source "$1"; n=$(package_crd_names | wc -l | tr -d " "); echo "count=${n}"' _ "${TARGET}"

# Fake kubectl helper for verify_provider_runtime and verify_mr_lifecycle tests.
run_verify_runtime() {
  local overrides=$1
  bash -c '
    set -euo pipefail
    source "$1"
    EXPECTED_PROVIDER_IMAGE="provider-claude-managed-agents:xpkg-e2e-abc123"
    FAKE_CAPS="SafeStart"
    FAKE_ARGS="--debug --poll=15s"
    FAKE_IMAGE="provider-claude-managed-agents:xpkg-e2e-abc123"
    FAKE_MRD_STATE="Active"
    FAKE_CANI_FAIL=""
    FAKE_LOGS="starting controller manager"
    eval "$2"
    k() {
      case "$*" in
        "get providers.pkg.crossplane.io/"*"-o jsonpath={.status.currentRevision}")
          echo "provider-claude-managed-agents-rev1" ;;
        "get providerrevisions.pkg.crossplane.io/"*"-o jsonpath={.status.capabilities[*]}")
          echo "${FAKE_CAPS}" ;;
        "-n crossplane-system rollout status deployment/"*)
          return 0 ;;
        "-n crossplane-system get deployment/"*"args[*]}")
          echo "${FAKE_ARGS}" ;;
        "-n crossplane-system get deployment/"*"image}")
          echo "${FAKE_IMAGE}" ;;
        "-n crossplane-system get deployment/"*"serviceAccountName}")
          echo "provider-claude-managed-agents-rev1" ;;
        "wait managedresourcedefinitions.apiextensions.crossplane.io/"*)
          return 0 ;;
        "get managedresourcedefinitions.apiextensions.crossplane.io/"*"spec.state}")
          echo "${FAKE_MRD_STATE}" ;;
        "wait crd/"*)
          return 0 ;;
        "auth can-i "*)
          if [ -n "${FAKE_CANI_FAIL}" ] && grep -qF -- "${FAKE_CANI_FAIL}" <<<"$*"; then
            return 1
          fi
          echo "yes" ;;
        "-n crossplane-system logs deployment/"*" -c package-runtime")
          echo "${FAKE_LOGS}" ;;
        *)
          echo "unexpected kubectl call: $*" >&2
          return 2 ;;
      esac
    }
    verify_provider_runtime
  ' _ "${TARGET}" "${overrides}"
}

expect pass "verify_provider_runtime passes when SafeStart, DRC, CRDs, and RBAC are healthy" \
  "verified SafeStart MRDs, all CRDs, DeploymentRuntimeConfig, and RBAC grants" \
  run_verify_runtime ""
expect fail "verify_provider_runtime fails when SafeStart capability is absent" \
  "do not include SafeStart" \
  run_verify_runtime 'FAKE_CAPS=""'
expect fail "verify_provider_runtime fails when DeploymentRuntimeConfig args did not apply" \
  "DeploymentRuntimeConfig args did not apply" \
  run_verify_runtime 'FAKE_ARGS="--debug"'
expect fail "verify_provider_runtime fails when an MRD is Inactive" \
  "want Active" \
  run_verify_runtime 'FAKE_MRD_STATE="Inactive"'
expect fail "verify_provider_runtime fails when RBAC grant is missing" \
  "RBAC-manager grant missing" \
  run_verify_runtime 'FAKE_CANI_FAIL="customresourcedefinitions"'
expect fail "verify_provider_runtime checks Vault status subresource via --subresource=status" \
  "RBAC-manager grant missing" \
  run_verify_runtime 'FAKE_CANI_FAIL="--subresource=status"'
expect fail "verify_provider_runtime checks cluster-wide Secret read via -A" \
  "RBAC-manager grant missing" \
  run_verify_runtime 'FAKE_CANI_FAIL="get secrets -A"'
expect fail "verify_provider_runtime fails if pod logs SafeStart disabled" \
  "provider pod disabled SafeStart" \
  run_verify_runtime 'FAKE_LOGS="Provider has missing RBAC permissions for watching CRDs, controller SafeStart capability will be disabled"'

# verify_mr_lifecycle against fake kubectl.
run_mr_lifecycle() {
  local overrides=$1
  bash -c '
    set -euo pipefail
    source "$1"
    FAKE_VAULT_EXT="vlt_01abc"
    FAKE_AGENT_EXT="agent_01xyz"
    FAKE_VAULT_ID="vlt_01abc"
    FAKE_AGENT_ID="agent_01xyz"
    eval "$2"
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
          echo "${FAKE_VAULT_EXT}" ;;
        *"get vaults."*"atProvider.id}")
          echo "${FAKE_VAULT_ID}" ;;
        *"get agents."*"external-name}")
          echo "${FAKE_AGENT_EXT}" ;;
        *"get agents."*"atProvider.id}")
          echo "${FAKE_AGENT_ID}" ;;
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
  ' _ "${TARGET}" "${overrides}"
}

expect pass "verify_mr_lifecycle reconciles and deletes Vault and Agent" \
  "Vault and Agent deleted cleanly" \
  run_mr_lifecycle ""
expect fail "verify_mr_lifecycle rejects unexpected Vault external-name" \
  "want vlt_*" \
  run_mr_lifecycle 'FAKE_VAULT_EXT=""'
expect fail "verify_mr_lifecycle rejects unexpected Agent external-name" \
  "want agent_*" \
  run_mr_lifecycle 'FAKE_AGENT_EXT="wrong"'

# Usage error on bad argument.
expect fail "bad flag prints usage" "usage:" "${TARGET}" --unknown

[ "${failures}" -eq 0 ] || { echo "${failures} case(s) failed" >&2; exit 1; }
echo "all xpkg-e2e script cases passed"
