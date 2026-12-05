#!/usr/bin/env bash
# Install the exact zizmor release used by CI into a directory this user owns and print the executable's path.
#
#   install-zizmor.sh [TOOL_DIR]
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
# renovate: datasource=github-releases depName=zizmorcore/zizmor
ZIZMOR_VERSION=v1.30.1
TOOL_DIR=$(default_tool_dir "${ROOT}" "${1:-}")

case "$(uname -s)/$(uname -m)" in
  Linux/x86_64)
    ASSET="zizmor-x86_64-unknown-linux-gnu.tar.gz"
    ARCHIVE_SHA256=e65324f4430c2717591937edcec90ccbefaf14c174f8ec9415e03ca875b46e1a
    BINARY_SHA256=d39db5594fd89d57fdadd744079e1b3a405f24ff312714904f8bd708c69f322f ;;
  Linux/aarch64 | Linux/arm64)
    ASSET="zizmor-aarch64-unknown-linux-gnu.tar.gz"
    ARCHIVE_SHA256=7ff1dce33bdd18fd2a4affe63bdd47efcccca97b2cec1c1863ec26e9e2647540
    BINARY_SHA256=72715e768ed9eda0fb7ace42ce50168c99c9146246710858fd2daf9b31ab14b1 ;;
  Darwin/arm64)
    ASSET="zizmor-aarch64-apple-darwin.tar.gz"
    ARCHIVE_SHA256=e28d22b087f9ebb8d99da6e740d348c930f559961c7c3f12badda54f882195a2
    BINARY_SHA256=0cd1e69b329cdbc2ded5cd3b5161f21ffd89652eab6563153e4af5a69344c64d ;;
  Darwin/x86_64)
    ASSET="zizmor-x86_64-apple-darwin.tar.gz"
    ARCHIVE_SHA256=10e6b18b11ea07e515a16f0f0518c7b07527bc9977c1fd5698181ce7f3554202
    BINARY_SHA256=ca04f59e9ccdc58eed3641abcd304a4cd37e7f416f1bfacf019da77b66d62dcb ;;
  *) die "unsupported zizmor host: $(uname -s)/$(uname -m)" ;;
esac

install_pinned "${TOOL_DIR}" zizmor "https://github.com/zizmorcore/zizmor/releases/download/${ZIZMOR_VERSION}/${ASSET}" "${ARCHIVE_SHA256}" "${BINARY_SHA256}"
