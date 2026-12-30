#!/usr/bin/env bash
# End-to-end package-install test: build the provider's Crossplane package (.xpkg), push it to an in-cluster OCI
# registry in a dedicated kind cluster (provider-cma-xpkg-e2e), install Crossplane and the Provider package with a
# DeploymentRuntimeConfig, and verify SafeStart MRD/CRD activation, RBAC-manager grants, and Vault + Agent
# reconciliation and deletion against an in-cluster test/fakeapi via a ClusterProviderConfig (base_url).
#
# What this proves that make e2e does not:
#   - Crossplane's package manager pulls and unpacks the built .xpkg (meta.pkg.crossplane.io/v1 Provider, CRDs,
#     SafeStart capability);
#   - SafeStart converts managed resources into ManagedResourceDefinitions, activates them, and establishes all CRDs;
#   - Crossplane's RBAC manager grants the provider's ServiceAccount CRD watch permissions (enabling SetupGated) and
#     managed resource / Secret permissions;
#   - DeploymentRuntimeConfig overrides (image, controller flags) apply to the provider's Deployment;
#   - the containerized controller reconciles and deletes Vault and Agent MRs cleanly against test/fakeapi;
#   - a ProviderRevision upgrade rollover (patching Provider.spec.package to a second tag) activates a new
#     ProviderRevision, hands off the leader-election Lease cleanly, and reconciles against fakeapi with zero
#     duplicate resources created.
#
# Tested Crossplane version: by default (and when CROSSPLANE_* overrides are empty) this reads the pinned Crossplane
# chart version, chart sha256, Crossplane image digest, kind node image digest, and registry image digest from
# hack/demo.sh and the distroless base image digest from Dockerfile, so pins cannot drift. Set
# CROSSPLANE_CHART_VERSION, CROSSPLANE_CHART_SHA256, and CROSSPLANE_IMAGE together to test another pinned release (CI
# runs a matrix over the 2.0.x floor leg at 2.0.8 and the latest leg from hack/demo.sh).
#
# Usage: hack/ci/xpkg-e2e.sh [--down]   (make xpkg-e2e, make xpkg-e2e-down)
# Needs docker (running), kind, kubectl, helm (v3 or v4), curl, and go; the crossplane CLI comes from tools/go.mod.
#
# main runs only when executed directly, so hack/ci/test-xpkg-e2e.sh can source this file and test its functions
# against fakes.
set -euo pipefail

# helm reads these before its flags' defaults; any of them could point it at another cluster.
unset "${!HELM_KUBE@}"

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd -- "${SCRIPT_DIR}/../.." && pwd)

CLUSTER=provider-cma-xpkg-e2e
CONTEXT=kind-${CLUSTER}
STATE=${XPKG_E2E_ARTIFACTS:-${ROOT}/.cache/xpkg-e2e}
KUBECONFIG_FILE=${STATE}/kubeconfig
REGISTRY_PORT=${XPKG_E2E_REGISTRY_PORT:-5078}
REGISTRY_NODE_PORT=30500
REGISTRY_NAMESPACE='xpkg-e2e-registry'
NAMESPACE='xpkg-e2e'
PROVIDER=provider-claude-managed-agents
GROUP=managedagents.anthropic.m.agentkourier.dev
FAKEAPI_IMAGE=${PROVIDER}-fakeapi:xpkg-e2e
MANAGED_KINDS=(agents deployments environments memorystores skills vaultcredentials vaults)
WAIT=${XPKG_E2E_WAIT:-5m}
DELETE_WAIT_SECONDS=${XPKG_E2E_DELETE_WAIT_SECONDS:-180}
UPGRADE_TAG=${XPKG_E2E_UPGRADE_TAG:-v0.0.0-e2e-2}
UPGRADE_WAIT_SECONDS=${XPKG_E2E_UPGRADE_WAIT_SECONDS:-180}
POLL_INTERVAL_SECONDS=${XPKG_E2E_POLL_INTERVAL_SECONDS:-2}
LEADER_ELECTION_LEASE="crossplane-leader-election-${PROVIDER}"
# Set during install_provider / verify_provider_runtime / verify_revision_upgrade.
CURRENT_REVISION=
REGISTRY_IP=

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

say() {
  printf '==> %s\n' "$*" >&2
}

need() {
  local tool
  for tool in "$@"; do
    command -v "${tool}" >/dev/null || die "${tool} is required"
  done
}

# k and h always target the dedicated xpkg-e2e kubeconfig and context, never ~/.kube/config.
k() {
  command kubectl --kubeconfig "${KUBECONFIG_FILE}" --context "${CONTEXT}" "$@"
}

h() {
  HELM_CACHE_HOME="${STATE}/helm/cache" \
    HELM_CONFIG_HOME="${STATE}/helm/config" \
    HELM_DATA_HOME="${STATE}/helm/data" \
    command helm --kubeconfig "${KUBECONFIG_FILE}" --kube-context "${CONTEXT}" "$@"
}

sha256_of() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

# read_demo_pin KEY: read a single top-level KEY=VALUE assignment from hack/demo.sh.
read_demo_pin() {
  local key=$1 demo="${ROOT}/hack/demo.sh" val
  [ -f "${demo}" ] || die "cannot read ${demo}"
  val=$(sed -n "s/^${key}=//p" "${demo}" | head -n 1)
  [ -n "${val}" ] || die "no ${key} pin found in ${demo}"
  printf '%s\n' "${val}"
}

# read_distroless_image: read the digest-pinned distroless runtime base image from Dockerfile.
read_distroless_image() {
  local dockerfile="${ROOT}/Dockerfile" img
  [ -f "${dockerfile}" ] || die "cannot read ${dockerfile}"
  img=$(sed -n 's/^FROM \(gcr\.io\/distroless\/[^[:space:]]*\)$/\1/p' "${dockerfile}" | head -n 1)
  [ -n "${img}" ] || die "no distroless FROM image found in ${dockerfile}"
  printf '%s\n' "${img}"
}

# load_pins populates and validates all chart and image pins (reading defaults from hack/demo.sh and Dockerfile).
load_pins() {
  local demo_chart_version demo_chart_sha256
  demo_chart_version=$(read_demo_pin CROSSPLANE_CHART_VERSION)
  demo_chart_sha256=$(read_demo_pin CROSSPLANE_CHART_SHA256)
  CROSSPLANE_CHART_VERSION=${CROSSPLANE_CHART_VERSION:-${demo_chart_version}}
  CROSSPLANE_CHART_SHA256=${CROSSPLANE_CHART_SHA256:-${demo_chart_sha256}}
  CROSSPLANE_IMAGE=${CROSSPLANE_IMAGE:-$(read_demo_pin CROSSPLANE_IMAGE)}
  KIND_NODE_IMAGE=${KIND_NODE_IMAGE:-$(read_demo_pin KIND_NODE_IMAGE)}
  REGISTRY_IMAGE=${REGISTRY_IMAGE:-$(read_demo_pin REGISTRY_IMAGE)}
  DISTROLESS_IMAGE=${DISTROLESS_IMAGE:-$(read_distroless_image)}

  [[ "${CROSSPLANE_CHART_VERSION}" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$ ]] ||
    die "invalid CROSSPLANE_CHART_VERSION: ${CROSSPLANE_CHART_VERSION}"
  [[ "${CROSSPLANE_CHART_SHA256}" =~ ^[0-9a-f]{64}$ ]] ||
    die "invalid CROSSPLANE_CHART_SHA256: ${CROSSPLANE_CHART_SHA256}"
  local image_tag=${CROSSPLANE_IMAGE#*:}
  [[ "${image_tag}" == "v${CROSSPLANE_CHART_VERSION}@sha256:"* ]] ||
    die "CROSSPLANE_IMAGE is ${image_tag}, not v${CROSSPLANE_CHART_VERSION}@sha256:...; move it with CROSSPLANE_CHART_VERSION"
  if [ "${CROSSPLANE_CHART_VERSION}" != "${demo_chart_version}" ] &&
    [ "${CROSSPLANE_CHART_SHA256}" = "${demo_chart_sha256}" ]; then
    die "CROSSPLANE_CHART_SHA256 matches hack/demo.sh (${demo_chart_version}) while CROSSPLANE_CHART_VERSION is ${CROSSPLANE_CHART_VERSION}; set CROSSPLANE_CHART_SHA256 for ${CROSSPLANE_CHART_VERSION}"
  fi
  local var ref
  for var in CROSSPLANE_IMAGE KIND_NODE_IMAGE REGISTRY_IMAGE DISTROLESS_IMAGE; do
    ref=${!var}
    [[ "${ref}" =~ @sha256:[0-9a-f]{64}$ ]] || die "${var} must be pinned by sha256 digest (got ${ref})"
  done
}

cluster_exists() {
  local clusters
  clusters=$(kind get clusters 2>/dev/null) || die "kind get clusters failed; is docker running?"
  grep -qx "${CLUSTER}" <<<"${clusters}"
}

use_cluster() {
  mkdir -p "${STATE}"
  (umask 077 && kind get kubeconfig --name "${CLUSTER}" >"${KUBECONFIG_FILE}") ||
    die "cannot read kubeconfig of kind cluster ${CLUSTER}"
  export KUBECONFIG=${KUBECONFIG_FILE}
}

docker_arch() {
  local arch
  arch=$(docker info --format '{{.Architecture}}') || die "docker info failed; is docker running?"
  case "${arch}" in
    x86_64 | amd64) echo amd64 ;;
    aarch64 | arm64) echo arm64 ;;
    *) die "unsupported docker architecture: ${arch}" ;;
  esac
}

create_cluster() {
  if cluster_exists; then
    say "deleting existing kind cluster ${CLUSTER} for a clean run"
    kind delete cluster --name "${CLUSTER}" --kubeconfig "${KUBECONFIG_FILE}" >/dev/null 2>&1 || true
  fi
  say "creating kind cluster ${CLUSTER}"
  mkdir -p "${STATE}"
  kind create cluster --name "${CLUSTER}" --image "${KIND_NODE_IMAGE}" --kubeconfig "${KUBECONFIG_FILE}" --wait 120s \
    --config - <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - containerPort: ${REGISTRY_NODE_PORT}
        hostPort: ${REGISTRY_PORT}
        listenAddress: 127.0.0.1
        protocol: TCP
EOF
  use_cluster
}

download_crossplane_chart() {
  local out=$1
  curl --proto '=https' --proto-redir '=https' --tlsv1.2 --fail --silent --show-error --location --retry 3 \
    --output "${out}" "https://charts.crossplane.io/stable/crossplane-${CROSSPLANE_CHART_VERSION}.tgz"
}

install_crossplane() {
  local chart=${STATE}/crossplane-${CROSSPLANE_CHART_VERSION}.tgz got
  local image_repository=${CROSSPLANE_IMAGE%%:*} image_tag=${CROSSPLANE_IMAGE#*:}
  mkdir -p "${STATE}"
  if [ ! -f "${chart}" ] || [ "$(sha256_of "${chart}")" != "${CROSSPLANE_CHART_SHA256}" ]; then
    say "downloading Crossplane chart ${CROSSPLANE_CHART_VERSION}"
    download_crossplane_chart "${chart}.download"
    got=$(sha256_of "${chart}.download")
    if [ "${got}" != "${CROSSPLANE_CHART_SHA256}" ]; then
      rm -f "${chart}.download"
      die "Crossplane chart sha256 is ${got}, want ${CROSSPLANE_CHART_SHA256}; nothing installed"
    fi
    mv "${chart}.download" "${chart}"
  fi
  say "installing Crossplane ${CROSSPLANE_CHART_VERSION}"
  h upgrade --install crossplane "${chart}" --namespace crossplane-system --create-namespace \
    --wait --timeout "${WAIT}" \
    --set-string "image.repository=${image_repository}" \
    --set-string "image.tag=${image_tag}"
}

start_registry() {
  say "starting in-cluster OCI registry"
  k apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: ${REGISTRY_NAMESPACE}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: registry
  namespace: ${REGISTRY_NAMESPACE}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: registry
  template:
    metadata:
      labels:
        app: registry
    spec:
      containers:
        - name: registry
          image: ${REGISTRY_IMAGE}
          ports:
            - containerPort: 5000
---
apiVersion: v1
kind: Service
metadata:
  name: registry
  namespace: ${REGISTRY_NAMESPACE}
spec:
  type: NodePort
  selector:
    app: registry
  ports:
    - port: 5000
      targetPort: 5000
      nodePort: ${REGISTRY_NODE_PORT}
EOF
  k -n "${REGISTRY_NAMESPACE}" rollout status deployment/registry --timeout "${WAIT}"
}

start_fakeapi() {
  local arch build_dir
  arch=$(docker_arch)
  build_dir=$(mktemp -d "${STATE}/fakeapi.XXXXXX")
  say "building in-cluster fakeapi image (linux/${arch})"
  (cd "${ROOT}" && GOFLAGS='' GOENV=off CGO_ENABLED=0 GOOS=linux GOARCH="${arch}" \
    go build -trimpath -o "${build_dir}/fakeapi" ./test/fakeapi/cmd/fakeapi)
  cat >"${build_dir}/Dockerfile" <<EOF
FROM ${DISTROLESS_IMAGE}
COPY fakeapi /usr/local/bin/fakeapi
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/fakeapi", "-addr", ":18080"]
EOF
  docker build -t "${FAKEAPI_IMAGE}" "${build_dir}"
  rm -rf "${build_dir}"
  kind load docker-image "${FAKEAPI_IMAGE}" --name "${CLUSTER}"

  say "deploying fakeapi in namespace ${NAMESPACE}"
  k apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: ${NAMESPACE}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: fakeapi
  namespace: ${NAMESPACE}
spec:
  replicas: 1
  selector:
    matchLabels:
      app: fakeapi
  template:
    metadata:
      labels:
        app: fakeapi
    spec:
      containers:
        - name: fakeapi
          image: ${FAKEAPI_IMAGE}
          imagePullPolicy: IfNotPresent
          ports:
            - containerPort: 18080
          readinessProbe:
            httpGet:
              path: /_fake/writes
              port: 18080
            initialDelaySeconds: 1
            periodSeconds: 2
---
apiVersion: v1
kind: Service
metadata:
  name: fakeapi
  namespace: ${NAMESPACE}
spec:
  selector:
    app: fakeapi
  ports:
    - port: 18080
      targetPort: 18080
EOF
  k -n "${NAMESPACE}" rollout status deployment/fakeapi --timeout "${WAIT}"
}

install_provider() {
  local xpkg=${ROOT}/_output/${PROVIDER}-xpkg-e2e.xpkg tag registry_ip
  say "building controller image and Crossplane package (make xpkg)"
  make -C "${ROOT}" xpkg VERSION=xpkg-e2e IMAGE="${PROVIDER}:xpkg-e2e"
  [ -f "${xpkg}" ] || die "make xpkg did not write ${xpkg}"
  tag=xpkg-e2e-$(sha256_of "${xpkg}" | cut -c1-12)
  docker tag "${PROVIDER}:xpkg-e2e" "${PROVIDER}:${tag}"
  say "loading ${PROVIDER}:${tag} into kind node"
  kind load docker-image "${PROVIDER}:${tag}" --name "${CLUSTER}"
  say "pushing package to local registry localhost:${REGISTRY_PORT}/${PROVIDER}:${tag}"
  (cd "${ROOT}" && go tool -modfile=tools/go.mod crossplane xpkg push -f "${xpkg}" \
    "localhost:${REGISTRY_PORT}/${PROVIDER}:${tag}")

  registry_ip=$(k -n "${REGISTRY_NAMESPACE}" get service registry -o jsonpath='{.spec.clusterIP}')
  [ -n "${registry_ip}" ] || die "registry Service has no cluster IP"
  REGISTRY_IP=${registry_ip}

  say "applying DeploymentRuntimeConfig and Provider (${registry_ip}:5000/${PROVIDER}:${tag})"
  k apply -f - <<EOF
apiVersion: pkg.crossplane.io/v1beta1
kind: DeploymentRuntimeConfig
metadata:
  name: ${PROVIDER}-xpkg-e2e
spec:
  deploymentTemplate:
    spec:
      selector: {}
      template:
        spec:
          containers:
            - name: package-runtime
              image: ${PROVIDER}:${tag}
              imagePullPolicy: IfNotPresent
              args:
                - --debug
                - --poll=15s
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: ${PROVIDER}
spec:
  package: ${registry_ip}:5000/${PROVIDER}:${tag}
  packagePullPolicy: IfNotPresent
  runtimeConfigRef:
    apiVersion: pkg.crossplane.io/v1beta1
    kind: DeploymentRuntimeConfig
    name: ${PROVIDER}-xpkg-e2e
EOF
  k wait "providers.pkg.crossplane.io/${PROVIDER}" --for condition=Installed --timeout "${WAIT}"
  k wait "providers.pkg.crossplane.io/${PROVIDER}" --for condition=Healthy --timeout "${WAIT}"
  EXPECTED_PROVIDER_IMAGE="${PROVIDER}:${tag}"
}

# package_crd_names prints metadata.name of every CRD committed under package/crds, sorted.
package_crd_names() {
  local f
  for f in "${ROOT}"/package/crds/*.yaml; do
    [ -f "${f}" ] || continue
    awk '
      /^metadata:/ { meta = 1; next }
      /^[^ ]/ { meta = 0 }
      meta && /^  name: / { print $2; exit }
    ' "${f}"
  done | sort
}

check_rbac_grant() {
  local sa=$1
  shift
  if ! k auth can-i --as="system:serviceaccount:crossplane-system:${sa}" "$@" >/dev/null; then
    die "RBAC-manager grant missing for crossplane-system/${sa}: $*"
  fi
}

verify_provider_runtime() {
  local revision caps args image sa kind mrd state crd logs
  revision=$(k get "providers.pkg.crossplane.io/${PROVIDER}" -o jsonpath='{.status.currentRevision}')
  [ -n "${revision}" ] || die "Provider ${PROVIDER} has empty status.currentRevision"
  CURRENT_REVISION=${revision}
  say "verifying ProviderRevision ${revision} (SafeStart, DeploymentRuntimeConfig, RBAC)"

  caps=$(k get "providerrevisions.pkg.crossplane.io/${revision}" -o jsonpath='{.status.capabilities[*]}')
  if ! grep -qiE '(^|[[:space:]])(safe-?start)($|[[:space:]])' <<<"${caps}"; then
    die "ProviderRevision ${revision} capabilities '${caps}' do not include SafeStart"
  fi

  k -n crossplane-system rollout status "deployment/${revision}" --timeout "${WAIT}"
  args=$(k -n crossplane-system get "deployment/${revision}" \
    -o jsonpath='{.spec.template.spec.containers[?(@.name=="package-runtime")].args[*]}')
  grep -qF -- '--poll=15s' <<<"${args}" ||
    die "DeploymentRuntimeConfig args did not apply to deployment/${revision} (args: ${args})"
  grep -qF -- '--debug' <<<"${args}" ||
    die "DeploymentRuntimeConfig --debug did not apply to deployment/${revision} (args: ${args})"
  if [ -n "${EXPECTED_PROVIDER_IMAGE:-}" ]; then
    image=$(k -n crossplane-system get "deployment/${revision}" \
      -o jsonpath='{.spec.template.spec.containers[?(@.name=="package-runtime")].image}')
    [ "${image}" = "${EXPECTED_PROVIDER_IMAGE}" ] ||
      die "deployment/${revision} image is '${image}', want '${EXPECTED_PROVIDER_IMAGE}'"
  fi

  for kind in "${MANAGED_KINDS[@]}"; do
    mrd="${kind}.${GROUP}"
    k wait "managedresourcedefinitions.apiextensions.crossplane.io/${mrd}" \
      --for condition=Established --timeout "${WAIT}"
    state=$(k get "managedresourcedefinitions.apiextensions.crossplane.io/${mrd}" -o jsonpath='{.spec.state}')
    [ "${state}" = Active ] || die "ManagedResourceDefinition ${mrd} spec.state is '${state}', want Active"
  done

  while IFS= read -r crd; do
    [ -n "${crd}" ] || continue
    k wait "crd/${crd}" --for condition=Established --timeout "${WAIT}"
  done < <(package_crd_names)

  sa=$(k -n crossplane-system get "deployment/${revision}" -o jsonpath='{.spec.template.spec.serviceAccountName}')
  [ -n "${sa}" ] || die "deployment/${revision} has no serviceAccountName"
  check_rbac_grant "${sa}" list customresourcedefinitions.apiextensions.k8s.io
  check_rbac_grant "${sa}" get "vaults.${GROUP}"
  check_rbac_grant "${sa}" update "vaults.${GROUP}" --subresource=status
  check_rbac_grant "${sa}" get secrets -A
  check_rbac_grant "${sa}" update leases.coordination.k8s.io -n crossplane-system

  logs=$(k -n crossplane-system logs "deployment/${revision}" -c package-runtime 2>&1) ||
    die "cannot read logs from deployment/${revision}"
  if grep -qF "SafeStart capability will be disabled" <<<"${logs}"; then
    die "provider pod disabled SafeStart due to missing CRD watch RBAC"
  fi
  say "verified SafeStart MRDs, all CRDs, DeploymentRuntimeConfig, and RBAC grants"
}

wait_deleted() {
  local resource=$1 deadline=$((SECONDS + DELETE_WAIT_SECONDS)) out
  while :; do
    out=$(k -n "${NAMESPACE}" get "${resource}" -o name --ignore-not-found)
    [ -n "${out}" ] || return 0
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      k -n "${NAMESPACE}" get "${resource}" -o yaml >&2 || true
      die "${resource} was not deleted within ${DELETE_WAIT_SECONDS}s"
    fi
    sleep "${POLL_INTERVAL_SECONDS}"
  done
}

# json_int_field JSON KEY prints the non-negative integer value for "KEY":<int> in JSON.
json_int_field() {
  local json=$1 key=$2 val
  val=$(printf '%s\n' "${json}" | sed -n "s/.*\"${key}\"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p" | head -n 1)
  [ -n "${val}" ] || die "cannot parse integer field '${key}' from JSON: ${json}"
  printf '%s\n' "${val}"
}

# count_json_ids JSON PREFIX counts occurrences of "id":"<PREFIX>_..." in JSON.
count_json_ids() {
  local json=$1 prefix=$2
  printf '%s\n' "${json}" | awk -v pat="\"id\":\"${prefix}_[^\"]*\"" '
    {
      s = $0
      while (match(s, pat)) {
        n++
        s = substr(s, RSTART + RLENGTH)
      }
    }
    END { print n + 0 }
  '
}

fakeapi_get() {
  local path=$1
  k get --raw "/api/v1/namespaces/${NAMESPACE}/services/http:fakeapi:18080/proxy${path}"
}

prepare_upgrade_package_dir() {
  local src_dir=$1 dst_dir=$2 upgrade_tag=$3
  cp -R "${src_dir}/." "${dst_dir}/"
  # Add a distinct annotation so the upgraded .xpkg gets a new OCI manifest digest and
  # Crossplane creates a genuinely new ProviderRevision rather than reusing the old one.
  awk -v tag="${upgrade_tag}" '
    /^  annotations:/ {
      print
      printf "    e2e.agentkourier.dev/upgrade-rollover: \"%s\"\n", tag
      added = 1
      next
    }
    { print }
    END { if (!added) exit 1 }
  ' "${dst_dir}/crossplane.yaml" >"${dst_dir}/crossplane.yaml.tmp"
  mv "${dst_dir}/crossplane.yaml.tmp" "${dst_dir}/crossplane.yaml"
}

build_and_push_upgrade_xpkg() {
  local upgrade_tag=$1 pkg_dir xpkg_v2
  mkdir -p "${STATE}"
  pkg_dir=$(mktemp -d "${STATE}/package-upgrade.XXXXXX")
  xpkg_v2="${STATE}/${PROVIDER}-${upgrade_tag}.xpkg"
  prepare_upgrade_package_dir "${ROOT}/package" "${pkg_dir}" "${upgrade_tag}"

  say "building upgrade package (${upgrade_tag}) reusing ${PROVIDER}:xpkg-e2e"
  (cd "${ROOT}" && go tool -modfile=tools/go.mod crossplane xpkg build \
    --package-root="${pkg_dir}" \
    --examples-root="${ROOT}/examples" \
    --embed-runtime-image="${PROVIDER}:xpkg-e2e" \
    --package-file="${xpkg_v2}")
  rm -rf "${pkg_dir}"
  [ -f "${xpkg_v2}" ] || die "crossplane xpkg build did not write ${xpkg_v2}"

  say "pushing upgrade package to local registry localhost:${REGISTRY_PORT}/${PROVIDER}:${upgrade_tag}"
  (cd "${ROOT}" && go tool -modfile=tools/go.mod crossplane xpkg push -f "${xpkg_v2}" \
    "localhost:${REGISTRY_PORT}/${PROVIDER}:${upgrade_tag}")
}

wait_provider_revision_rollover() {
  local old_revision=$1 deadline=$((SECONDS + UPGRADE_WAIT_SECONDS)) cur
  while :; do
    cur=$(k get "providers.pkg.crossplane.io/${PROVIDER}" -o jsonpath='{.status.currentRevision}')
    if [ -n "${cur}" ] && [ "${cur}" != "${old_revision}" ]; then
      printf '%s\n' "${cur}"
      return 0
    fi
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      die "Provider ${PROVIDER} did not roll over from revision '${old_revision}' within ${UPGRADE_WAIT_SECONDS}s (currentRevision='${cur}')"
    fi
    sleep "${POLL_INTERVAL_SECONDS}"
  done
}

wait_revision_desired_state() {
  local revision=$1 want=$2 deadline=$((SECONDS + UPGRADE_WAIT_SECONDS)) state
  while :; do
    state=$(k get "providerrevisions.pkg.crossplane.io/${revision}" -o jsonpath='{.spec.desiredState}')
    if [ "${state}" = "${want}" ]; then
      return 0
    fi
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      die "ProviderRevision ${revision} spec.desiredState is '${state}', want '${want}' after ${UPGRADE_WAIT_SECONDS}s"
    fi
    sleep "${POLL_INTERVAL_SECONDS}"
  done
}

wait_leader_lease() {
  local revision=$1 deadline=$((SECONDS + UPGRADE_WAIT_SECONDS)) holder
  while :; do
    holder=$(k -n crossplane-system get "leases.coordination.k8s.io/${LEADER_ELECTION_LEASE}" \
      -o jsonpath='{.spec.holderIdentity}' 2>/dev/null || true)
    if [[ "${holder}" == "${revision}-"* ]]; then
      say "leader election Lease ${LEADER_ELECTION_LEASE} held by ${holder}"
      return 0
    fi
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      die "leader election Lease ${LEADER_ELECTION_LEASE} holderIdentity is '${holder}', want prefix '${revision}-' within ${UPGRADE_WAIT_SECONDS}s"
    fi
    sleep "${POLL_INTERVAL_SECONDS}"
  done
}

wait_vault_display_name() {
  local want=$1 deadline=$((SECONDS + UPGRADE_WAIT_SECONDS)) got
  while :; do
    got=$(k -n "${NAMESPACE}" get "vaults.${GROUP}/xpkg-e2e-vault" -o jsonpath='{.status.atProvider.displayName}')
    if [ "${got}" = "${want}" ]; then
      return 0
    fi
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      die "Vault xpkg-e2e-vault status.atProvider.displayName is '${got}', want '${want}' within ${UPGRADE_WAIT_SECONDS}s"
    fi
    sleep "${POLL_INTERVAL_SECONDS}"
  done
}

apply_test_mrs() {
  local base_url="http://fakeapi.${NAMESPACE}.svc.cluster.local:18080/"
  local vault_ext agent_ext vault_id agent_id
  say "configuring ClusterProviderConfig pointing at ${base_url}"
  printf '{"api_key":"fake-xpkg-e2e-key","base_url":"%s"}' "${base_url}" |
    k -n crossplane-system create secret generic fakeapi-creds --from-file=credentials=/dev/stdin \
      --dry-run=client -o yaml |
    k apply --server-side --field-manager=xpkg-e2e -f - >/dev/null

  k apply -f - <<EOF
apiVersion: anthropic.m.agentkourier.dev/v1beta1
kind: ClusterProviderConfig
metadata:
  name: xpkg-e2e
spec:
  credentials:
    source: Secret
    secretRef:
      name: fakeapi-creds
      namespace: crossplane-system
      key: credentials
---
apiVersion: managedagents.anthropic.m.agentkourier.dev/v1alpha1
kind: Vault
metadata:
  name: xpkg-e2e-vault
  namespace: ${NAMESPACE}
spec:
  providerConfigRef:
    kind: ClusterProviderConfig
    name: xpkg-e2e
  forProvider:
    displayName: xpkg-e2e-vault
---
apiVersion: managedagents.anthropic.m.agentkourier.dev/v1alpha1
kind: Agent
metadata:
  name: xpkg-e2e-agent
  namespace: ${NAMESPACE}
spec:
  providerConfigRef:
    kind: ClusterProviderConfig
    name: xpkg-e2e
  forProvider:
    name: xpkg-e2e-agent
    description: Created by xpkg-e2e against fakeapi.
    model:
      id: claude-opus-5-5
    system: You are a test agent.
EOF

  say "waiting for Vault and Agent to reach Synced=True and Ready=True"
  local obj
  for obj in "vaults.${GROUP}/xpkg-e2e-vault" "agents.${GROUP}/xpkg-e2e-agent"; do
    k -n "${NAMESPACE}" wait "${obj}" --for condition=Synced --timeout "${WAIT}"
    k -n "${NAMESPACE}" wait "${obj}" --for condition=Ready --timeout "${WAIT}"
  done

  vault_ext=$(k -n "${NAMESPACE}" get "vaults.${GROUP}/xpkg-e2e-vault" \
    -o jsonpath='{.metadata.annotations.crossplane\.io/external-name}')
  vault_id=$(k -n "${NAMESPACE}" get "vaults.${GROUP}/xpkg-e2e-vault" -o jsonpath='{.status.atProvider.id}')
  [[ "${vault_ext}" == vlt_* ]] || die "Vault external-name is '${vault_ext}', want vlt_*"
  [ "${vault_id}" = "${vault_ext}" ] || die "Vault status.atProvider.id '${vault_id}' != external-name '${vault_ext}'"

  agent_ext=$(k -n "${NAMESPACE}" get "agents.${GROUP}/xpkg-e2e-agent" \
    -o jsonpath='{.metadata.annotations.crossplane\.io/external-name}')
  agent_id=$(k -n "${NAMESPACE}" get "agents.${GROUP}/xpkg-e2e-agent" -o jsonpath='{.status.atProvider.id}')
  [[ "${agent_ext}" == agent_* ]] || die "Agent external-name is '${agent_ext}', want agent_*"
  [ "${agent_id}" = "${agent_ext}" ] || die "Agent status.atProvider.id '${agent_id}' != external-name '${agent_ext}'"

  say "reconciled Vault (${vault_ext}) and Agent (${agent_ext})"
}

delete_test_mrs() {
  say "deleting Vault and Agent"
  k -n "${NAMESPACE}" delete "agents.${GROUP}/xpkg-e2e-agent" "vaults.${GROUP}/xpkg-e2e-vault" --wait=false
  wait_deleted "agents.${GROUP}/xpkg-e2e-agent"
  wait_deleted "vaults.${GROUP}/xpkg-e2e-vault"
  k delete "clusterproviderconfigs.anthropic.m.agentkourier.dev/xpkg-e2e" --ignore-not-found
  k -n crossplane-system delete secret fakeapi-creds --ignore-not-found
  say "Vault and Agent deleted cleanly"
}

verify_mr_lifecycle() {
  apply_test_mrs
  delete_test_mrs
}

# revision_health_conditions CONDITION_TYPES prints the ProviderRevision health condition types to wait on, one per
# line, matching what the running Crossplane release reports on ProviderRevision:
#   - Crossplane v2.4+: RevisionHealthy, RuntimeHealthy, RuntimeActive
#   - Crossplane v2.0-v2.3 (split revision/runtime health, no RuntimeActive): RevisionHealthy, RuntimeHealthy
#   - Single-condition ProviderRevision: Healthy (plus RuntimeHealthy/RuntimeActive if reported)
# Fails closed if neither RevisionHealthy nor Healthy is reported.
revision_health_conditions() {
  local reported=$1
  local -a conds=()
  if grep -qwF -- RevisionHealthy <<<"${reported}"; then
    conds+=(RevisionHealthy RuntimeHealthy)
  elif grep -qwF -- Healthy <<<"${reported}"; then
    conds+=(Healthy)
    if grep -qwF -- RuntimeHealthy <<<"${reported}"; then
      conds+=(RuntimeHealthy)
    fi
  else
    die "ProviderRevision reported no recognized health condition types: '${reported}'"
  fi
  if grep -qwF -- RuntimeActive <<<"${reported}"; then
    conds+=(RuntimeActive)
  fi
  printf '%s\n' "${conds[@]}"
}

verify_revision_upgrade() {
  local old_revision old_conditions rev_conditions cond registry_ip upgrade_pkg new_revision
  local vault_ext_before agent_ext_before vault_ext_after agent_ext_after
  local writes_before writes_after vault_writes_before agent_writes_before vault_writes_after agent_writes_after
  local vaults_list agents_list vault_count agent_count obj

  old_revision=${CURRENT_REVISION:-$(k get "providers.pkg.crossplane.io/${PROVIDER}" -o jsonpath='{.status.currentRevision}')}
  [ -n "${old_revision}" ] || die "cannot determine pre-upgrade ProviderRevision for ${PROVIDER}"
  old_conditions=$(k get "providerrevisions.pkg.crossplane.io/${old_revision}" -o jsonpath='{.status.conditions[*].type}')
  rev_conditions=$(revision_health_conditions "${old_conditions}")

  registry_ip=${REGISTRY_IP:-$(k -n "${REGISTRY_NAMESPACE}" get service registry -o jsonpath='{.spec.clusterIP}')}
  [ -n "${registry_ip}" ] || die "registry Service has no cluster IP"

  vault_ext_before=$(k -n "${NAMESPACE}" get "vaults.${GROUP}/xpkg-e2e-vault" \
    -o jsonpath='{.metadata.annotations.crossplane\.io/external-name}')
  agent_ext_before=$(k -n "${NAMESPACE}" get "agents.${GROUP}/xpkg-e2e-agent" \
    -o jsonpath='{.metadata.annotations.crossplane\.io/external-name}')
  [[ "${vault_ext_before}" == vlt_* ]] || die "pre-upgrade Vault external-name is '${vault_ext_before}', want vlt_*"
  [[ "${agent_ext_before}" == agent_* ]] || die "pre-upgrade Agent external-name is '${agent_ext_before}', want agent_*"

  writes_before=$(fakeapi_get /_fake/writes)
  vault_writes_before=$(json_int_field "${writes_before}" vaults)
  agent_writes_before=$(json_int_field "${writes_before}" agents)

  build_and_push_upgrade_xpkg "${UPGRADE_TAG}"

  upgrade_pkg="${registry_ip}:5000/${PROVIDER}:${UPGRADE_TAG}"
  say "patching Provider/${PROVIDER} spec.package to ${upgrade_pkg} (rolling over from ${old_revision})"
  k patch "providers.pkg.crossplane.io/${PROVIDER}" --type=merge \
    -p "{\"spec\":{\"package\":\"${upgrade_pkg}\"}}"

  new_revision=$(wait_provider_revision_rollover "${old_revision}")
  CURRENT_REVISION=${new_revision}
  say "Provider/${PROVIDER} rolled over to revision ${new_revision}"

  k wait "providers.pkg.crossplane.io/${PROVIDER}" --for condition=Installed --timeout "${WAIT}"
  k wait "providers.pkg.crossplane.io/${PROVIDER}" --for condition=Healthy --timeout "${WAIT}"
  while IFS= read -r cond; do
    [ -n "${cond}" ] || continue
    k wait "providerrevisions.pkg.crossplane.io/${new_revision}" --for "condition=${cond}" --timeout "${WAIT}"
  done <<<"${rev_conditions}"
  wait_revision_desired_state "${new_revision}" Active
  wait_revision_desired_state "${old_revision}" Inactive

  verify_provider_runtime
  wait_leader_lease "${new_revision}"

  say "verifying post-upgrade reconciliation against fakeapi (patching Vault displayName)"
  k -n "${NAMESPACE}" patch "vaults.${GROUP}/xpkg-e2e-vault" --type=merge \
    -p '{"spec":{"forProvider":{"displayName":"xpkg-e2e-vault-upgraded"}}}'
  wait_vault_display_name "xpkg-e2e-vault-upgraded"

  for obj in "vaults.${GROUP}/xpkg-e2e-vault" "agents.${GROUP}/xpkg-e2e-agent"; do
    k -n "${NAMESPACE}" wait "${obj}" --for condition=Synced --timeout "${WAIT}"
    k -n "${NAMESPACE}" wait "${obj}" --for condition=Ready --timeout "${WAIT}"
  done

  vault_ext_after=$(k -n "${NAMESPACE}" get "vaults.${GROUP}/xpkg-e2e-vault" \
    -o jsonpath='{.metadata.annotations.crossplane\.io/external-name}')
  agent_ext_after=$(k -n "${NAMESPACE}" get "agents.${GROUP}/xpkg-e2e-agent" \
    -o jsonpath='{.metadata.annotations.crossplane\.io/external-name}')
  [ "${vault_ext_after}" = "${vault_ext_before}" ] ||
    die "Vault external-name changed across upgrade: '${vault_ext_before}' -> '${vault_ext_after}'"
  [ "${agent_ext_after}" = "${agent_ext_before}" ] ||
    die "Agent external-name changed across upgrade: '${agent_ext_before}' -> '${agent_ext_after}'"

  writes_after=$(fakeapi_get /_fake/writes)
  vault_writes_after=$(json_int_field "${writes_after}" vaults)
  agent_writes_after=$(json_int_field "${writes_after}" agents)
  [ "${agent_writes_after}" -eq "${agent_writes_before}" ] ||
    die "unexpected Agent writes during upgrade rollover: before=${agent_writes_before}, after=${agent_writes_after}"
  [ "${vault_writes_after}" -eq $((vault_writes_before + 1)) ] ||
    die "unexpected Vault writes during upgrade rollover: before=${vault_writes_before}, after=${vault_writes_after} (want $((vault_writes_before + 1)))"

  vaults_list=$(fakeapi_get /v1/vaults)
  vault_count=$(count_json_ids "${vaults_list}" vlt)
  [ "${vault_count}" -eq 1 ] ||
    die "fakeapi holds ${vault_count} vaults after upgrade rollover, want 1 (${vaults_list})"
  grep -qF -- "\"id\":\"${vault_ext_before}\"" <<<"${vaults_list}" ||
    die "fakeapi vault list missing ${vault_ext_before} after upgrade rollover (${vaults_list})"

  agents_list=$(fakeapi_get /v1/agents)
  agent_count=$(count_json_ids "${agents_list}" agent)
  [ "${agent_count}" -eq 1 ] ||
    die "fakeapi holds ${agent_count} agents after upgrade rollover, want 1 (${agents_list})"
  grep -qF -- "\"id\":\"${agent_ext_before}\"" <<<"${agents_list}" ||
    die "fakeapi agent list missing ${agent_ext_before} after upgrade rollover (${agents_list})"

  say "verified ProviderRevision upgrade rollover (${old_revision} -> ${new_revision}) with leader election and zero duplicate resources"
}

collect_diagnostics() {
  mkdir -p "${STATE}"
  [ -f "${KUBECONFIG_FILE}" ] || return 0
  if [ -n "${CURRENT_REVISION}" ]; then
    k -n crossplane-system logs "deployment/${CURRENT_REVISION}" --all-containers >"${STATE}/provider.log" 2>&1 || true
  fi
  k -n crossplane-system logs deployment/crossplane --all-containers >"${STATE}/crossplane.log" 2>&1 || true
  k -n "${NAMESPACE}" logs deployment/fakeapi >"${STATE}/fakeapi.log" 2>&1 || true
  {
    echo "=== providers ==="
    k get providers.pkg.crossplane.io -o yaml || true
    echo "=== providerrevisions ==="
    k get providerrevisions.pkg.crossplane.io -o yaml || true
    echo "=== mrds ==="
    k get managedresourcedefinitions.apiextensions.crossplane.io || true
    echo "=== pods (all namespaces) ==="
    k get pods -A || true
    echo "=== leases (crossplane-system) ==="
    k -n crossplane-system get leases.coordination.k8s.io -o yaml || true
    echo "=== managed resources (${NAMESPACE}) ==="
    k -n "${NAMESPACE}" get "vaults.${GROUP},agents.${GROUP}" -o yaml || true
  } >"${STATE}/cluster-state.log" 2>&1 || true
}

cleanup_images() {
  local tag
  for tag in $(docker image ls --format '{{.Repository}}:{{.Tag}}' "${PROVIDER}" 2>/dev/null || true); do
    case "${tag}" in
      "${PROVIDER}:xpkg-e2e" | "${PROVIDER}:xpkg-e2e-"*) docker image rm "${tag}" >/dev/null 2>&1 || true ;;
    esac
  done
  docker image rm "${FAKEAPI_IMAGE}" >/dev/null 2>&1 || true
}

down() {
  if cluster_exists; then
    say "deleting kind cluster ${CLUSTER}"
    kind delete cluster --name "${CLUSTER}" --kubeconfig "${KUBECONFIG_FILE}"
  else
    say "no kind cluster ${CLUSTER}; nothing to delete"
  fi
  rm -f "${KUBECONFIG_FILE}"
  cleanup_images
}

on_up_exit() {
  local status=$?
  if [ "${status}" -ne 0 ]; then
    collect_diagnostics
    printf 'error: xpkg-e2e failed (exit %s); logs written under %s\n' "${status}" "${STATE}" >&2
  fi
  if [ "${XPKG_E2E_KEEP_CLUSTER:-0}" != 1 ]; then
    down >/dev/null 2>&1 || true
  fi
}

up() {
  need docker kind kubectl helm curl go
  load_pins
  trap on_up_exit EXIT
  create_cluster
  install_crossplane
  start_registry
  start_fakeapi
  install_provider
  verify_provider_runtime
  apply_test_mrs
  verify_revision_upgrade
  delete_test_mrs
  say "xpkg-e2e passed on Crossplane ${CROSSPLANE_CHART_VERSION}"
}

main() {
  case "${1:-}" in
    "") up ;;
    --down) need docker kind; down ;;
    *) die "usage: $0 [--down]" ;;
  esac
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  main "$@"
fi
