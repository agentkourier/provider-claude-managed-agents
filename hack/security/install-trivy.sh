#!/usr/bin/env bash
# Install the exact Trivy release used by CI into a directory this user owns and print the executable's path.
#
#   install-trivy.sh [TOOL_DIR]
#
# TOOL_DIR defaults to $RUNNER_TEMP/security-tools in CI and to .cache/security-tools in the repository elsewhere. A
# binary already there with the pinned sha256 is kept; otherwise install-lib.sh downloads the release asset and installs
# its binary only if both the asset's and the binary's sha256 are the pins below.
set -euo pipefail

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
# shellcheck source=hack/security/install-lib.sh
source "${ROOT}/hack/security/install-lib.sh"

# Renovate bumps the version; the sha256 pins below do not move with it. Replace every one of them from the same
# release (the asset's from its published checksums, the binary's by extracting the verified asset), or the install
# fails its checksum.
# renovate: datasource=github-releases depName=aquasecurity/trivy
TRIVY_VERSION=v0.75.0
TOOL_DIR=$(default_tool_dir "${ROOT}" "${1:-}")

case "$(uname -s)/$(uname -m)" in
  Linux/x86_64)
    ASSET="trivy_${TRIVY_VERSION#v}_Linux-64bit.tar.gz"
    ARCHIVE_SHA256=c6e65abddb348e25f10549df887045629cf28cc72453cd1c63acb717316b3f3f
    BINARY_SHA256=93f9da8e4ba5e0c1c76d8234ed2494cf9afb0a96fd21953e424bb795f3299b8e ;;
  Linux/aarch64 | Linux/arm64)
    ASSET="trivy_${TRIVY_VERSION#v}_Linux-ARM64.tar.gz"
    ARCHIVE_SHA256=a1ee9f6ffb7d112b64ff726a2a0717c21175c1114361391f4a132956751a13b3
    BINARY_SHA256=869e310e208f0f2e3e90e4f842cc6adaa2b2c046fecbaade481e6b23fcc8f2a9 ;;
  Darwin/arm64)
    ASSET="trivy_${TRIVY_VERSION#v}_macOS-ARM64.tar.gz"
    ARCHIVE_SHA256=4a77108cccf8e55c8d6823e1e759939a622277e66cd0daa3c1fc621ed69e4568
    BINARY_SHA256=32b84c068e11e5381fc85d3fe2e8ac238659ab22524ce1b2b9dfcbd0b1f7331a ;;
  Darwin/x86_64)
    ASSET="trivy_${TRIVY_VERSION#v}_macOS-64bit.tar.gz"
    ARCHIVE_SHA256=291edaa9778acbe4693d067b5ad60ee11570e5ac68296e85595417528ca641e4
    BINARY_SHA256=484287e06ab2e4038c42ba396da8637aaaca0967e3e65840563706a0284169b4 ;;
  *) die "unsupported Trivy host: $(uname -s)/$(uname -m)" ;;
esac

install_pinned "${TOOL_DIR}" trivy "https://github.com/aquasecurity/trivy/releases/download/${TRIVY_VERSION}/${ASSET}" "${ARCHIVE_SHA256}" "${BINARY_SHA256}"
