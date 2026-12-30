#!/usr/bin/env bash
# Offline tests of hack/ci/xpkg-e2e.sh: shellcheck (when installed), pin loading and validation, Crossplane chart
# checksum enforcement, runtime/SafeStart/RBAC/DRC assertions, Vault/Agent lifecycle checks, and ProviderRevision
# upgrade rollover checks against a fake kubectl.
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
  shellcheck -x -S style "${TARGET}" "${HERE}/test-xpkg-e2e.sh" "${HERE}/install-kind-tools.sh" && echo "shellcheck ok"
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

DEMO_CROSSPLANE_VERSION=$(sed -n 's/^CROSSPLANE_CHART_VERSION=//p' "${HERE}/../demo.sh" | head -n 1)
[ -n "${DEMO_CROSSPLANE_VERSION}" ] || { echo "FAIL: could not read CROSSPLANE_CHART_VERSION from hack/demo.sh" >&2; exit 1; }

expect pass "load_pins reads verified pins from hack/demo.sh and Dockerfile" "distroless=gcr.io/distroless/" \
  run_load_pins
expect pass "load_pins accepts pinned Crossplane 2.0.8 override" "version=2.0.8" \
  run_load_pins \
  CROSSPLANE_CHART_VERSION=2.0.8 \
  CROSSPLANE_CHART_SHA256=cc5a7d852d05e51501111b680ff999faead974e237ba5fd37eed7c457e065790 \
  CROSSPLANE_IMAGE=xpkg.crossplane.io/crossplane/crossplane:v2.0.8@sha256:9ada05a4a8a6e0886ca5c4aa758a972ff3bae55a07d3ec54ccbe79067f56c214
expect pass "load_pins falls back to hack/demo.sh when all CROSSPLANE_* overrides are empty" "version=${DEMO_CROSSPLANE_VERSION}" \
  run_load_pins \
  CROSSPLANE_CHART_VERSION= \
  CROSSPLANE_CHART_SHA256= \
  CROSSPLANE_IMAGE=
expect pass "load_pins falls back to hack/demo.sh when sha256 and image overrides are empty" "version=${DEMO_CROSSPLANE_VERSION}" \
  run_load_pins \
  "CROSSPLANE_CHART_VERSION=${DEMO_CROSSPLANE_VERSION}" \
  CROSSPLANE_CHART_SHA256= \
  CROSSPLANE_IMAGE=
expect fail "load_pins rejects Crossplane override without matching chart sha256" "matches hack/demo.sh" \
  run_load_pins \
  CROSSPLANE_CHART_VERSION=2.0.8 \
  CROSSPLANE_IMAGE=xpkg.crossplane.io/crossplane/crossplane:v2.0.8@sha256:9ada05a4a8a6e0886ca5c4aa758a972ff3bae55a07d3ec54ccbe79067f56c214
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

# package_crd_names lists all 10 CRDs from package/crds.
count_package_crds() (
  set -euo pipefail
  source_target
  local n
  n=$(package_crd_names | wc -l | tr -d ' ')
  echo "count=${n}"
)
expect pass "package_crd_names finds all 10 package CRDs" "count=10" count_package_crds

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
expect fail "verify_provider_runtime checks Lease update RBAC in crossplane-system" \
  "RBAC-manager grant missing" \
  run_verify_runtime 'FAKE_CANI_FAIL=leases.coordination.k8s.io'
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

# JSON helpers used by verify_revision_upgrade.
run_json_int_field() (
  set -euo pipefail
  source_target
  local val
  val=$(json_int_field "$1" "$2")
  echo "val=${val}"
)

expect pass "json_int_field parses integer values from compact JSON" "val=2" \
  run_json_int_field '{"agents":1,"vaults":2}' vaults
expect fail "json_int_field fails closed when key is absent" "cannot parse integer field 'missing'" \
  run_json_int_field '{"agents":1,"vaults":2}' missing

run_count_json_ids() (
  set -euo pipefail
  source_target
  local n
  n=$(count_json_ids "$1" "$2")
  echo "count=${n}"
)

expect pass "count_json_ids ignores nested model.id and counts only matching prefix" "count=1" \
  run_count_json_ids '{"data":[{"id":"agent_01xyz","model":{"id":"claude-opus-5-5"}}],"next_page":null}' agent
expect pass "count_json_ids detects duplicate objects" "count=2" \
  run_count_json_ids '{"data":[{"id":"vlt_01abc"},{"id":"vlt_02dup"}],"next_page":null}' vlt
expect pass "count_json_ids returns 0 when list is empty" "count=0" \
  run_count_json_ids '{"data":[],"next_page":null}' vlt

run_prepare_upgrade_pkg() (
  set -euo pipefail
  source_target
  local dst="${WORK}/pkg-upgrade-${RANDOM}" orig_sha new_sha
  mkdir -p "${dst}"
  prepare_upgrade_package_dir "${ROOT}/package" "${dst}" "v0.0.0-e2e-2"
  orig_sha=$(sha256_of "${ROOT}/package/crossplane.yaml")
  new_sha=$(sha256_of "${dst}/crossplane.yaml")
  [ "${orig_sha}" != "${new_sha}" ] || { echo "upgrade crossplane.yaml digest did not change" >&2; return 1; }
  grep -qF -- 'e2e.agentkourier.dev/upgrade-rollover: "v0.0.0-e2e-2"' "${dst}/crossplane.yaml" || {
    echo "missing upgrade-rollover annotation" >&2
    return 1
  }
  echo "upgrade package stamped"
)
expect pass "prepare_upgrade_package_dir stamps crossplane.yaml for a distinct digest" \
  "upgrade package stamped" \
  run_prepare_upgrade_pkg

# revision_health_conditions maps reported ProviderRevision condition types across Crossplane v2.x releases.
run_revision_health_conditions() (
  set -euo pipefail
  source_target
  local out
  out=$(revision_health_conditions "$1" | tr '\n' ',' | sed 's/,$//')
  echo "conds=${out}"
)

expect pass "revision_health_conditions requires RevisionHealthy, RuntimeHealthy, RuntimeActive on v2.4+" \
  "conds=RevisionHealthy,RuntimeHealthy,RuntimeActive" \
  run_revision_health_conditions "RevisionHealthy RuntimeHealthy RuntimeActive"
expect pass "revision_health_conditions requires RevisionHealthy, RuntimeHealthy on v2.0-v2.3 without RuntimeActive" \
  "conds=RevisionHealthy,RuntimeHealthy" \
  run_revision_health_conditions "RevisionHealthy RuntimeHealthy"
expect pass "revision_health_conditions supports single-condition Healthy ProviderRevision" \
  "conds=Healthy" \
  run_revision_health_conditions "Healthy"
expect fail "revision_health_conditions fails closed on unrecognized condition types" \
  "no recognized health condition types" \
  run_revision_health_conditions "Installed"
expect fail "revision_health_conditions fails closed on empty condition types" \
  "no recognized health condition types" \
  run_revision_health_conditions ""

# verify_revision_upgrade against fake kubectl and mocked package build/push.
run_revision_upgrade() (
  set -euo pipefail
  source_target
  CURRENT_REVISION="provider-claude-managed-agents-rev1"
  REGISTRY_IP="10.96.0.50"
  EXPECTED_PROVIDER_IMAGE="provider-claude-managed-agents:xpkg-e2e-abc123"
  UPGRADE_WAIT_SECONDS=0
  POLL_INTERVAL_SECONDS=0

  local fake_new_rev="provider-claude-managed-agents-rev2"
  local fake_old_conditions="RevisionHealthy RuntimeHealthy RuntimeActive"
  local fake_expect_waits="RevisionHealthy RuntimeHealthy RuntimeActive"
  local fake_rev_wait_fail=""
  local fake_new_state="Active"
  local fake_old_state="Inactive"
  local fake_lease_holder="provider-claude-managed-agents-rev2-7c9f-abcde_1111"
  local fake_display_name="xpkg-e2e-vault-upgraded"
  local fake_vault_ext_after="vlt_01abc"
  local fake_agent_ext_after="agent_01xyz"
  local fake_writes_before='{"agents":1,"credentials":0,"environments":0,"memory_stores":0,"skills":0,"vaults":1}'
  local fake_writes_after='{"agents":1,"credentials":0,"environments":0,"memory_stores":0,"skills":0,"vaults":2}'
  local fake_vaults_list='{"data":[{"display_name":"xpkg-e2e-vault-upgraded","id":"vlt_01abc"}],"next_page":null}'
  local fake_agents_list='{"data":[{"id":"agent_01xyz","model":{"id":"claude-opus-5-5"}}],"next_page":null}'

  local arg
  for arg in "$@"; do
    case "${arg}" in
      FAKE_NEW_REV=*) fake_new_rev=${arg#*=} ;;
      FAKE_OLD_CONDITIONS=*) fake_old_conditions=${arg#*=} ;;
      FAKE_EXPECT_WAITS=*) fake_expect_waits=${arg#*=} ;;
      FAKE_REV_WAIT_FAIL=*) fake_rev_wait_fail=${arg#*=} ;;
      FAKE_NEW_STATE=*) fake_new_state=${arg#*=} ;;
      FAKE_OLD_STATE=*) fake_old_state=${arg#*=} ;;
      FAKE_LEASE_HOLDER=*) fake_lease_holder=${arg#*=} ;;
      FAKE_DISPLAY_NAME=*) fake_display_name=${arg#*=} ;;
      FAKE_VAULT_EXT_AFTER=*) fake_vault_ext_after=${arg#*=} ;;
      FAKE_AGENT_EXT_AFTER=*) fake_agent_ext_after=${arg#*=} ;;
      FAKE_WRITES_BEFORE=*) fake_writes_before=${arg#*=} ;;
      FAKE_WRITES_AFTER=*) fake_writes_after=${arg#*=} ;;
      FAKE_VAULTS_LIST=*) fake_vaults_list=${arg#*=} ;;
      FAKE_AGENTS_LIST=*) fake_agents_list=${arg#*=} ;;
      *) echo "unknown override: ${arg}" >&2; return 2 ;;
    esac
  done

  local state_dir="${WORK}/upgrade-${RANDOM}"
  mkdir -p "${state_dir}"

  build_and_push_upgrade_xpkg() {
    printf '%s\n' "$1" >"${state_dir}/pushed_tag"
  }

  k() {
    case "$*" in
      "patch providers.pkg.crossplane.io/"*"--type=merge -p "*"v0.0.0-e2e-2"*)
        touch "${state_dir}/provider_patched"
        return 0 ;;
      "get providers.pkg.crossplane.io/"*"-o jsonpath={.status.currentRevision}")
        if [ -f "${state_dir}/provider_patched" ]; then
          echo "${fake_new_rev}"
        else
          echo "provider-claude-managed-agents-rev1"
        fi ;;
      "get providerrevisions.pkg.crossplane.io/provider-claude-managed-agents-rev1 -o jsonpath={.status.conditions[*].type}")
        echo "${fake_old_conditions}" ;;
      "wait providers.pkg.crossplane.io/"*)
        return 0 ;;
      "wait providerrevisions.pkg.crossplane.io/${fake_new_rev} --for condition=RevisionHealthy --timeout "* | \
      "wait providerrevisions.pkg.crossplane.io/${fake_new_rev} --for condition=RuntimeHealthy --timeout "* | \
      "wait providerrevisions.pkg.crossplane.io/${fake_new_rev} --for condition=RuntimeActive --timeout "* | \
      "wait providerrevisions.pkg.crossplane.io/${fake_new_rev} --for condition=Healthy --timeout "*)
        local cond=${4#condition=}
        if [ -n "${fake_rev_wait_fail}" ] && [ "${cond}" = "${fake_rev_wait_fail}" ]; then
          echo "error: timed out waiting for the condition on providerrevisions/${fake_new_rev} (${cond})" >&2
          return 1
        fi
        printf '%s\n' "${cond}" >>"${state_dir}/rev_waits"
        return 0 ;;
      "get providerrevisions.pkg.crossplane.io/provider-claude-managed-agents-rev1 -o jsonpath={.spec.desiredState}")
        echo "${fake_old_state}" ;;
      "get providerrevisions.pkg.crossplane.io/${fake_new_rev} -o jsonpath={.spec.desiredState}")
        echo "${fake_new_state}" ;;
      "get providerrevisions.pkg.crossplane.io/"*"-o jsonpath={.status.capabilities[*]}")
        echo "SafeStart" ;;
      "-n crossplane-system rollout status deployment/"*)
        return 0 ;;
      "-n crossplane-system get deployment/"*"args[*]}")
        echo "--debug --poll=15s" ;;
      "-n crossplane-system get deployment/"*"image}")
        echo "${EXPECTED_PROVIDER_IMAGE}" ;;
      "-n crossplane-system get deployment/"*"serviceAccountName}")
        echo "${fake_new_rev}" ;;
      "wait managedresourcedefinitions.apiextensions.crossplane.io/"*)
        return 0 ;;
      "get managedresourcedefinitions.apiextensions.crossplane.io/"*"spec.state}")
        echo "Active" ;;
      "wait crd/"*)
        return 0 ;;
      "auth can-i "*)
        echo "yes" ;;
      "-n crossplane-system logs deployment/"*" -c package-runtime")
        echo "starting controller manager" ;;
      "-n crossplane-system get leases.coordination.k8s.io/crossplane-leader-election-provider-claude-managed-agents -o jsonpath={.spec.holderIdentity}")
        echo "${fake_lease_holder}" ;;
      "-n xpkg-e2e patch vaults."*"xpkg-e2e-vault-upgraded"*)
        touch "${state_dir}/vault_patched"
        return 0 ;;
      "-n xpkg-e2e get vaults."*"displayName}")
        echo "${fake_display_name}" ;;
      "-n xpkg-e2e wait "*)
        return 0 ;;
      "-n xpkg-e2e get vaults."*"external-name}")
        if [ -f "${state_dir}/vault_patched" ]; then
          echo "${fake_vault_ext_after}"
        else
          echo "vlt_01abc"
        fi ;;
      "-n xpkg-e2e get agents."*"external-name}")
        if [ -f "${state_dir}/vault_patched" ]; then
          echo "${fake_agent_ext_after}"
        else
          echo "agent_01xyz"
        fi ;;
      "get --raw /api/v1/namespaces/xpkg-e2e/services/http:fakeapi:18080/proxy/_fake/writes")
        if [ -f "${state_dir}/vault_patched" ]; then
          echo "${fake_writes_after}"
        else
          echo "${fake_writes_before}"
        fi ;;
      "get --raw /api/v1/namespaces/xpkg-e2e/services/http:fakeapi:18080/proxy/v1/vaults")
        echo "${fake_vaults_list}" ;;
      "get --raw /api/v1/namespaces/xpkg-e2e/services/http:fakeapi:18080/proxy/v1/agents")
        echo "${fake_agents_list}" ;;
      *)
        echo "unexpected kubectl call: $*" >&2
        return 2 ;;
    esac
  }

  : >"${state_dir}/rev_waits"
  verify_revision_upgrade
  local got_waits
  got_waits=$(tr '\n' ' ' <"${state_dir}/rev_waits" | sed 's/ $//')
  [ "${got_waits}" = "${fake_expect_waits}" ] || {
    echo "expected ProviderRevision waits '${fake_expect_waits}', got '${got_waits}'" >&2
    return 1
  }
  [ "$(cat "${state_dir}/pushed_tag")" = "v0.0.0-e2e-2" ] || {
    echo "expected pushed tag v0.0.0-e2e-2" >&2
    return 1
  }
)

expect pass "verify_revision_upgrade rolls over revision, verifies lease and reconciles with zero duplicates" \
  "verified ProviderRevision upgrade rollover (provider-claude-managed-agents-rev1 -> provider-claude-managed-agents-rev2)" \
  run_revision_upgrade
expect pass "verify_revision_upgrade works on Crossplane v2.0-v2.3 without RuntimeActive condition" \
  "verified ProviderRevision upgrade rollover (provider-claude-managed-agents-rev1 -> provider-claude-managed-agents-rev2)" \
  run_revision_upgrade \
  'FAKE_OLD_CONDITIONS=RevisionHealthy RuntimeHealthy' \
  'FAKE_EXPECT_WAITS=RevisionHealthy RuntimeHealthy'
expect pass "verify_revision_upgrade works on single-condition Healthy ProviderRevision" \
  "verified ProviderRevision upgrade rollover (provider-claude-managed-agents-rev1 -> provider-claude-managed-agents-rev2)" \
  run_revision_upgrade \
  'FAKE_OLD_CONDITIONS=Healthy' \
  'FAKE_EXPECT_WAITS=Healthy'
expect fail "verify_revision_upgrade fails closed when pre-upgrade ProviderRevision has no recognized health conditions" \
  "no recognized health condition types" \
  run_revision_upgrade 'FAKE_OLD_CONDITIONS='
expect fail "verify_revision_upgrade fails when Provider stays on the old revision" \
  "did not roll over from revision" \
  run_revision_upgrade 'FAKE_NEW_REV=provider-claude-managed-agents-rev1'
expect fail "verify_revision_upgrade fails when ProviderRevision RevisionHealthy wait times out" \
  "timed out waiting for the condition on providerrevisions/provider-claude-managed-agents-rev2 (RevisionHealthy)" \
  run_revision_upgrade 'FAKE_REV_WAIT_FAIL=RevisionHealthy'
expect fail "verify_revision_upgrade fails when ProviderRevision RuntimeHealthy wait times out" \
  "timed out waiting for the condition on providerrevisions/provider-claude-managed-agents-rev2 (RuntimeHealthy)" \
  run_revision_upgrade 'FAKE_REV_WAIT_FAIL=RuntimeHealthy'
expect fail "verify_revision_upgrade fails when ProviderRevision RuntimeActive wait times out" \
  "timed out waiting for the condition on providerrevisions/provider-claude-managed-agents-rev2 (RuntimeActive)" \
  run_revision_upgrade 'FAKE_REV_WAIT_FAIL=RuntimeActive'
expect fail "verify_revision_upgrade fails when new ProviderRevision is not Active" \
  "want 'Active'" \
  run_revision_upgrade 'FAKE_NEW_STATE=Inactive'
expect fail "verify_revision_upgrade fails when old ProviderRevision stays Active" \
  "want 'Inactive'" \
  run_revision_upgrade 'FAKE_OLD_STATE=Active'
expect fail "verify_revision_upgrade fails when leader lease stays on old revision pod" \
  "want prefix 'provider-claude-managed-agents-rev2-'" \
  run_revision_upgrade 'FAKE_LEASE_HOLDER=provider-claude-managed-agents-rev1-pod_0000'
expect fail "verify_revision_upgrade fails when post-upgrade Vault update does not reconcile" \
  "want 'xpkg-e2e-vault-upgraded'" \
  run_revision_upgrade 'FAKE_DISPLAY_NAME=xpkg-e2e-vault'
expect fail "verify_revision_upgrade fails when Vault external-name changes across upgrade" \
  "Vault external-name changed across upgrade" \
  run_revision_upgrade 'FAKE_VAULT_EXT_AFTER=vlt_02dup'
expect fail "verify_revision_upgrade fails when Agent external-name changes across upgrade" \
  "Agent external-name changed across upgrade" \
  run_revision_upgrade 'FAKE_AGENT_EXT_AFTER=agent_02dup'
expect fail "verify_revision_upgrade fails on spurious Agent writes during rollover" \
  "unexpected Agent writes during upgrade rollover" \
  run_revision_upgrade 'FAKE_WRITES_AFTER={"agents":2,"credentials":0,"environments":0,"memory_stores":0,"skills":0,"vaults":2}'
expect fail "verify_revision_upgrade fails on extra Vault writes (duplicate create) during rollover" \
  "unexpected Vault writes during upgrade rollover" \
  run_revision_upgrade 'FAKE_WRITES_AFTER={"agents":1,"credentials":0,"environments":0,"memory_stores":0,"skills":0,"vaults":3}'
expect fail "verify_revision_upgrade fails when fakeapi holds duplicate Vaults" \
  "fakeapi holds 2 vaults" \
  run_revision_upgrade 'FAKE_VAULTS_LIST={"data":[{"id":"vlt_01abc"},{"id":"vlt_02dup"}],"next_page":null}'
expect fail "verify_revision_upgrade fails when fakeapi holds duplicate Agents" \
  "fakeapi holds 2 agents" \
  run_revision_upgrade 'FAKE_AGENTS_LIST={"data":[{"id":"agent_01xyz","model":{"id":"claude-opus-5-5"}},{"id":"agent_02dup","model":{"id":"claude-opus-5-5"}}],"next_page":null}'

# Usage error on bad argument.
expect fail "bad flag prints usage" "usage:" "${TARGET}" --unknown

[ "${failures}" -eq 0 ] || { echo "${failures} case(s) failed" >&2; exit 1; }
echo "all xpkg-e2e script cases passed"
