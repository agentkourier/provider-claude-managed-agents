#!/usr/bin/env bash
# Install the exact zizmor release used by CI into a directory this user owns and print the executable's path.
#
#   install-zizmor.sh [TOOL_DIR]
#
# TOOL_DIR defaults to $RUNNER_TEMP, or .cache/security-tools in the repository outside CI. An installed binary that
# already reports the pinned version is kept; otherwise install-lib.sh downloads, checks and installs the release.
set -euo pipefail

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

# When this version changes, refresh every asset checksum below from the same release. zizmor's asset names
# carry no version, so a version-only edit downloads the new release and fails its checksum here.
ZIZMOR_VERSION=v1.30.1
ROOT=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
TOOL_DIR=${1:-${RUNNER_TEMP:-${ROOT}/.cache/security-tools}}
OS=$(uname -s)
ARCH=$(uname -m)

case "${OS}/${ARCH}" in
  Linux/x86_64) ASSET="zizmor-x86_64-unknown-linux-gnu.tar.gz"; CHECKSUM=e65324f4430c2717591937edcec90ccbefaf14c174f8ec9415e03ca875b46e1a ;;
  Linux/aarch64 | Linux/arm64) ASSET="zizmor-aarch64-unknown-linux-gnu.tar.gz"; CHECKSUM=7ff1dce33bdd18fd2a4affe63bdd47efcccca97b2cec1c1863ec26e9e2647540 ;;
  Darwin/arm64) ASSET="zizmor-aarch64-apple-darwin.tar.gz"; CHECKSUM=e28d22b087f9ebb8d99da6e740d348c930f559961c7c3f12badda54f882195a2 ;;
  Darwin/x86_64) ASSET="zizmor-x86_64-apple-darwin.tar.gz"; CHECKSUM=10e6b18b11ea07e515a16f0f0518c7b07527bc9977c1fd5698181ce7f3554202 ;;
  *) die "unsupported zizmor host: ${OS}/${ARCH}" ;;
esac

# shellcheck source=hack/security/install-lib.sh
source "${ROOT}/hack/security/install-lib.sh"
install_pinned "${TOOL_DIR}" zizmor "zizmor ${ZIZMOR_VERSION#v}" \
  "https://github.com/zizmorcore/zizmor/releases/download/${ZIZMOR_VERSION}/${ASSET}" \
  "${CHECKSUM}" --version
