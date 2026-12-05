#!/usr/bin/env bash
# Install the exact Gitleaks release used by CI into a directory this user owns and print the executable's path.
#
#   install-gitleaks.sh [TOOL_DIR]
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
# renovate: datasource=github-releases depName=gitleaks/gitleaks
GITLEAKS_VERSION=v8.30.1
TOOL_DIR=$(default_tool_dir "${ROOT}" "${1:-}")

case "$(uname -s)/$(uname -m)" in
  Linux/x86_64)
    ASSET="gitleaks_${GITLEAKS_VERSION#v}_linux_x64.tar.gz"
    ARCHIVE_SHA256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
    BINARY_SHA256=88f91962aa2f93ac6ab281d553b9e125f5197bbbce38f9f2437f7299c32e5509 ;;
  Linux/aarch64 | Linux/arm64)
    ASSET="gitleaks_${GITLEAKS_VERSION#v}_linux_arm64.tar.gz"
    ARCHIVE_SHA256=e4a487ee7ccd7d3a7f7ec08657610aa3606637dab924210b3aee62570fb4b080
    BINARY_SHA256=00e91bbe655bd7c47753e8cfe61cb76ea1a5d7e7702fe161ee40102b46b3823b ;;
  Darwin/arm64)
    ASSET="gitleaks_${GITLEAKS_VERSION#v}_darwin_arm64.tar.gz"
    ARCHIVE_SHA256=b40ab0ae55c505963e365f271a8d3846efbc170aa17f2607f13df610a9aeb6a5
    BINARY_SHA256=ba52fb1bfabbcde42f032afad3d6e0b19dff8ed105229a16e7caa338bbc0e84f ;;
  Darwin/x86_64)
    ASSET="gitleaks_${GITLEAKS_VERSION#v}_darwin_x64.tar.gz"
    ARCHIVE_SHA256=dfe101a4db2255fc85120ac7f3d25e4342c3c20cf749f2c20a18081af1952709
    BINARY_SHA256=cee01fea7173f1b779dff188e1c26ecbcb4027d394acc573b23aaf0be260e291 ;;
  *) die "unsupported Gitleaks host: $(uname -s)/$(uname -m)" ;;
esac

install_pinned "${TOOL_DIR}" gitleaks "https://github.com/gitleaks/gitleaks/releases/download/${GITLEAKS_VERSION}/${ASSET}" "${ARCHIVE_SHA256}" "${BINARY_SHA256}"
