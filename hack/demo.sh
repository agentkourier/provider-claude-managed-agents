#!/usr/bin/env bash
# Run the provider in a kind cluster of its own, installed by Crossplane from the package this checkout builds, against
# a real Claude Managed Agents workspace, and apply examples/demo/managed-agents.yaml (an Environment, a Vault, a
# VaultCredential and an Agent). `--down` removes what it made: first the workspace's objects, through the provider
# (the Agent is archived, the others deleted), then the cluster. It keeps the cluster, and fails, whenever it cannot
# tell the objects are gone, as the cluster is the only handle on them.
#
# Usage: hack/demo.sh [--down]   (make demo, make demo-down)
#
# Up needs ANTHROPIC_API_KEY, a workspace API key. The script reads it from the environment, stops exporting it (so
# no command it runs inherits it) and hands it to kubectl on stdin, so it never appears in its output or on a command
# line; it refuses a value with characters other than letters, digits, - and _, which it would otherwise have to escape
# into JSON. Down needs no key: the provider still holds it in the cluster. The demo always targets the default API
# address: the credentials it writes have no base_url, and it never reads ANTHROPIC_BASE_URL.
#
# Needs docker (running), kind, kubectl, helm (v3 or v4), curl and go; the crossplane CLI comes from tools/go.mod.
# It makes, and touches, only:
#   - the kind cluster provider-cma-demo, on the pinned KIND_NODE_IMAGE, whose kubeconfig is .cache/demo/kubeconfig.
#     Every kind, kubectl and helm call names that file and its context (kubectl --context, helm --kube-context), never
#     ~/.kube/config, and helm's HELM_KUBE* variables are unset, so no other cluster is read or changed;
#   - Crossplane, from the chart at CROSSPLANE_CHART_VERSION, downloaded to .cache/demo and checked against its pinned
#     sha256 before helm installs it, running the pinned CROSSPLANE_IMAGE;
#   - a registry (the pinned REGISTRY_IMAGE) in the cluster, which Crossplane pulls the package from over plain HTTP at
#     its Service's cluster IP, and which the script pushes to through 127.0.0.1:DEMO_REGISTRY_PORT (default 5077);
#   - the image provider-claude-managed-agents:dev and _output/provider-claude-managed-agents-dev.xpkg (make xpkg),
#     and a tag of that image, provider-claude-managed-agents:demo-<package sha256 prefix>, loaded into the node (down
#     removes the tag). The Provider runs that tag (a DeploymentRuntimeConfig names it), so the node never pulls it;
#   - in the workspace, the objects of the example set. They leave deletionProtection unset, which this provider sends
#     as false, so deleting the resources removes them.
#
# What a run proves that the e2e does not: Crossplane installs the provider from its own package (its CRDs, its
# ServiceAccount and RBAC, SafeStart) and runs it in a pod from its own image, and that provider creates the objects
# in a real workspace with the key from a ProviderConfig's Secret. It starts no session, so it costs API calls only.
set -euo pipefail

# helm reads these before its flags' defaults; any of them could point it at another cluster.
unset "${!HELM_KUBE@}"
# up copies the key here. Unset first, so a DEMO_API_KEY the caller exported cannot lend it the export attribute.
unset DEMO_API_KEY

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd -- "${SCRIPT_DIR}/.." && pwd)

CLUSTER=provider-cma-demo
CONTEXT=kind-${CLUSTER}
STATE=${ROOT}/.cache/demo
KUBECONFIG_FILE=${STATE}/kubeconfig
REGISTRY_PORT=${DEMO_REGISTRY_PORT:-5077}
REGISTRY_NODE_PORT=30500
NAMESPACE=managed-agents-demo
EXAMPLES=${ROOT}/examples/demo/managed-agents.yaml
PROVIDER=provider-claude-managed-agents
GROUP=managedagents.anthropic.m.agentkourier.dev
# The Crossplane chart. CI's xpkg-e2e (latest) leg reads CROSSPLANE_CHART_VERSION, CROSSPLANE_CHART_SHA256 and
# CROSSPLANE_IMAGE directly from here (while xpkg-e2e (floor) stays pinned in .github/workflows/ci.yml). A bump changes
# both lines below: the sha256 is the chart archive's, as the repository's index.yaml lists it under the version's
# digest.
# renovate: datasource=helm depName=crossplane registryUrl=https://charts.crossplane.io/stable
CROSSPLANE_CHART_VERSION=2.5.0
CROSSPLANE_CHART_SHA256=bba8762b21d33c766fb32f23a18c4af34fabeeb59e90a8e7f2a3f3c55ca1e882
# Crossplane's own image, which the chart would otherwise name by tag only. It moves with CROSSPLANE_CHART_VERSION, by
# hand: its tag must be v<chart version> (install_crossplane refuses any other), and the digest is the tag's index.
CROSSPLANE_IMAGE=xpkg.crossplane.io/crossplane/crossplane:v2.5.0@sha256:c94d330a1a9db1d407ee3d8f163d8ac3bd9ae0872a3fa3e81381575fe6e05957
# The node image kind v0.33.0 uses by default (kind builds node images for its own release): moved by hand, with the
# kind release.
KIND_NODE_IMAGE=docker.io/kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
# renovate: datasource=docker depName=registry
REGISTRY_IMAGE=docker.io/library/registry:3.1.3@sha256:29172d09b5bc18e830ee72cb587f969766f6305b479daacab52575e1bbc27469
# How long each wait may take before the script gives up.
WAIT=10m
DELETE_WAIT_SECONDS=600
# How long down waits for the cluster's API server to answer (a paused Docker VM can take a while to wake).
API_WAIT_SECONDS=120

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

# k and h are kubectl and helm, always on the demo's kubeconfig and context.
k() {
  command kubectl --kubeconfig "${KUBECONFIG_FILE}" --context "${CONTEXT}" "$@"
}

h() {
  command helm --kubeconfig "${KUBECONFIG_FILE}" --kube-context "${CONTEXT}" "$@"
}

sha256_of() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1" | cut -d' ' -f1
  else
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

cluster_exists() {
  local clusters
  clusters=$(kind get clusters 2>/dev/null) || die "kind get clusters failed; is docker running?"
  grep -qx "${CLUSTER}" <<<"${clusters}"
}

# use_cluster writes the cluster's kubeconfig to KUBECONFIG_FILE, which k and h name, and points KUBECONFIG at it for
# anything else.
use_cluster() {
  mkdir -p "${STATE}"
  (umask 077 && kind get kubeconfig --name "${CLUSTER}" >"${KUBECONFIG_FILE}") ||
    die "cannot read the kubeconfig of kind cluster ${CLUSTER} (is docker running, and its node container running and not paused?)"
  export KUBECONFIG=${KUBECONFIG_FILE}
}

create_cluster() {
  if cluster_exists; then
    say "kind cluster ${CLUSTER} exists; reusing it"
  else
    say "creating kind cluster ${CLUSTER}"
    mkdir -p "${STATE}"
    # The node port of the registry's Service is published on the host's loopback only.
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
  fi
  use_cluster
}

install_crossplane() {
  local chart=${STATE}/crossplane-${CROSSPLANE_CHART_VERSION}.tgz got
  local image_repository=${CROSSPLANE_IMAGE%%:*} image_tag=${CROSSPLANE_IMAGE#*:}
  [[ "${image_tag}" == "v${CROSSPLANE_CHART_VERSION}@sha256:"* ]] ||
    die "CROSSPLANE_IMAGE is ${image_tag}, not v${CROSSPLANE_CHART_VERSION}@sha256:...; move it with the chart"
  if [ ! -f "${chart}" ] || [ "$(sha256_of "${chart}")" != "${CROSSPLANE_CHART_SHA256}" ]; then
    say "downloading the Crossplane chart ${CROSSPLANE_CHART_VERSION}"
    curl --proto '=https' --tlsv1.2 --fail --silent --show-error --location --retry 3 \
      --output "${chart}.download" "https://charts.crossplane.io/stable/crossplane-${CROSSPLANE_CHART_VERSION}.tgz"
    got=$(sha256_of "${chart}.download")
    if [ "${got}" != "${CROSSPLANE_CHART_SHA256}" ]; then
      rm -f "${chart}.download"
      die "the Crossplane chart's sha256 is ${got}, want ${CROSSPLANE_CHART_SHA256}; nothing installed"
    fi
    mv "${chart}.download" "${chart}"
  fi
  say "installing Crossplane ${CROSSPLANE_CHART_VERSION}"
  h upgrade --install crossplane "${chart}" --namespace crossplane-system --create-namespace \
    --wait --timeout "${WAIT}" --set-string "image.repository=${image_repository}" --set-string "image.tag=${image_tag}"
}

start_registry() {
  say "starting the package registry"
  k apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: demo-registry
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: registry
  namespace: demo-registry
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
  namespace: demo-registry
spec:
  type: NodePort
  selector:
    app: registry
  ports:
    - port: 5000
      targetPort: 5000
      nodePort: ${REGISTRY_NODE_PORT}
EOF
  k -n demo-registry rollout status deployment/registry --timeout "${WAIT}"
}

install_provider() {
  local xpkg=${ROOT}/_output/${PROVIDER}-dev.xpkg tag registry_ip
  say "building the provider's image and package (make xpkg)"
  make -C "${ROOT}" xpkg VERSION=dev IMAGE="${PROVIDER}:dev"
  [ -f "${xpkg}" ] || die "make xpkg did not write ${xpkg}"
  # A tag per package, so a rebuilt provider is a new revision with a new image.
  tag=demo-$(sha256_of "${xpkg}" | cut -c1-12)
  docker tag "${PROVIDER}:dev" "${PROVIDER}:${tag}"
  say "loading ${PROVIDER}:${tag} into the node"
  kind load docker-image "${PROVIDER}:${tag}" --name "${CLUSTER}"
  say "pushing the package to the registry"
  (cd "${ROOT}" && go tool -modfile=tools/go.mod crossplane xpkg push -f "${xpkg}" \
    "localhost:${REGISTRY_PORT}/${PROVIDER}:${tag}")

  # Crossplane pulls the package by the Service's cluster IP: an RFC 1918 address, which its registry client reaches
  # over plain HTTP.
  registry_ip=$(k -n demo-registry get service registry -o jsonpath='{.spec.clusterIP}')
  [ -n "${registry_ip}" ] || die "the registry Service has no cluster IP"
  say "installing the provider from ${registry_ip}:5000/${PROVIDER}:${tag}"
  k apply -f - <<EOF
apiVersion: pkg.crossplane.io/v1beta1
kind: DeploymentRuntimeConfig
metadata:
  name: ${PROVIDER}-demo
spec:
  deploymentTemplate:
    spec:
      selector: {}
      template:
        spec:
          containers:
            - name: package-runtime
              image: ${PROVIDER}:${tag}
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
    name: ${PROVIDER}-demo
EOF
  k wait "providers.pkg.crossplane.io/${PROVIDER}" --for condition=Installed --timeout "${WAIT}"
  k wait "providers.pkg.crossplane.io/${PROVIDER}" --for condition=Healthy --timeout "${WAIT}"
}

apply_examples() {
  say "creating namespace ${NAMESPACE} and the ProviderConfig's Secret"
  k create namespace "${NAMESPACE}" --dry-run=client -o yaml | k apply -f -
  # printf is a shell builtin: the key is in no process's arguments. Server-side apply keeps no copy of the data in a
  # last-applied annotation.
  printf '{"api_key":"%s"}' "${DEMO_API_KEY}" |
    k -n "${NAMESPACE}" create secret generic anthropic-creds --from-file=credentials=/dev/stdin \
      --dry-run=client -o yaml |
    k apply --server-side --field-manager=provider-demo -f - >/dev/null
  say "applying ${EXAMPLES#"${ROOT}"/}"
  k apply -f "${EXAMPLES}"
  local kind
  for kind in environments vaults vaultcredentials agents; do
    if ! k -n "${NAMESPACE}" wait "${kind}.${GROUP}" --all --for condition=Ready --timeout "${WAIT}"; then
      k -n "${NAMESPACE}" get "${kind}.${GROUP}" -o yaml >&2 || true
      die "${kind} did not become Ready (conditions above)"
    fi
  done
  say "the objects, by their IDs in the workspace (EXTERNAL-NAME):"
  k -n "${NAMESPACE}" get "environments.${GROUP},vaults.${GROUP},vaultcredentials.${GROUP},agents.${GROUP}"
}

# delete_managed deletes every managed resource of the given kinds in the demo namespace and waits until the provider
# has removed their objects and they are gone.
delete_managed() {
  local kinds=() kind crd
  for kind in "$@"; do
    # A kind whose CRD is not installed (up failed before the provider was) has no resources to delete; naming it
    # would make kubectl fail.
    crd=$(k get crd "${kind}.${GROUP}" -o name --ignore-not-found) ||
      die "cannot read the CRD ${kind}.${GROUP}; the cluster is kept, so its resources can still remove their objects from the workspace: run make demo-down again"
    [ -z "${crd}" ] || kinds+=("${kind}.${GROUP}")
  done
  [ "${#kinds[@]}" -gt 0 ] || return 0
  local list
  list=$(
    IFS=,
    echo "${kinds[*]}"
  )
  k -n "${NAMESPACE}" delete "${list}" --all --wait=false
  # Polled rather than kubectl wait --all, which fails once nothing matches.
  local deadline=$((SECONDS + DELETE_WAIT_SECONDS)) left
  while :; do
    left=$(k -n "${NAMESPACE}" get "${list}" -o name)
    [ -n "${left}" ] || return 0
    if [ "${SECONDS}" -ge "${deadline}" ]; then
      k -n "${NAMESPACE}" get "${list}" >&2 || true
      die "some resources are still there after ${DELETE_WAIT_SECONDS}s, so their objects may still be in the workspace (Synced=False says why); the cluster is kept: fix it and run make demo-down again, or remove the objects in the Console and then run kind delete cluster --name ${CLUSTER}"
    fi
    sleep 5
  done
}

down() {
  if ! cluster_exists; then
    say "no kind cluster ${CLUSTER}; nothing to remove"
    return
  fi
  use_cluster
  # Every check below fails closed: deleting the cluster first would drop the only handle on the workspace's objects.
  local deadline=$((SECONDS + API_WAIT_SECONDS))
  until k get --raw /readyz >/dev/null 2>&1; do
    [ "${SECONDS}" -lt "${deadline}" ] ||
      die "the cluster's API server did not answer for ${API_WAIT_SECONDS}s; the cluster is kept, so its resources can still remove their objects from the workspace: make sure docker is running, then run make demo-down again"
    sleep 5
  done
  local ns
  ns=$(k get namespace "${NAMESPACE}" -o name --ignore-not-found) ||
    die "cannot read the namespace ${NAMESPACE}; the cluster is kept, so its resources can still remove their objects from the workspace: run make demo-down again"
  if [ -n "${ns}" ]; then
    say "deleting the workspace's objects through the provider"
    # Credentials, agents, and memories first, then the vaults, environments, and memory stores they may refer to.
    delete_managed agents vaultcredentials skills memories
    delete_managed vaults environments memorystores
  fi
  say "deleting kind cluster ${CLUSTER}"
  kind delete cluster --name "${CLUSTER}" --kubeconfig "${KUBECONFIG_FILE}"
  rm -f "${KUBECONFIG_FILE}"
  # The tags up made; the images stay as long as another tag (:dev) names them.
  local tag
  for tag in $(docker image ls --format '{{.Repository}}:{{.Tag}}' "${PROVIDER}"); do
    case "${tag}" in
      "${PROVIDER}:demo-"*) docker image rm "${tag}" >/dev/null ;;
    esac
  done
}

# on_up_exit, run when up exits, says how to remove what a failed run made.
on_up_exit() {
  local status=$?
  if [ "${status}" -ne 0 ]; then
    printf 'error: make demo failed (exit %s); make demo-down removes whatever it made, %s\n' "${status}" \
      "the workspace's objects first" >&2
  fi
}

up() {
  [ -n "${ANTHROPIC_API_KEY:-}" ] || die "set ANTHROPIC_API_KEY to the workspace's API key"
  [[ "${ANTHROPIC_API_KEY}" =~ ^[A-Za-z0-9_-]+$ ]] ||
    die "ANTHROPIC_API_KEY holds characters other than letters, digits, - and _; refusing to write it into JSON"
  # A shell variable, not exported: make, docker, go, kind and kubectl do not inherit it. export -n rather than
  # declare +x, which inside a function would make a local copy instead.
  DEMO_API_KEY=${ANTHROPIC_API_KEY}
  export -n DEMO_API_KEY ANTHROPIC_API_KEY
  trap on_up_exit EXIT
  need curl go
  create_cluster
  install_crossplane
  start_registry
  install_provider
  apply_examples
  say "done. make demo-down removes the objects from the workspace, then the cluster."
}

main() {
  need docker kind kubectl helm
  case "${1:-}" in
    "") up ;;
    --down) down ;;
    *) die "usage: $0 [--down]" ;;
  esac
}

main "$@"
