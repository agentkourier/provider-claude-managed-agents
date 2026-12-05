# shellcheck shell=bash
# Shared by install-gitleaks.sh, install-trivy.sh and install-zizmor.sh; sourced, not run. Each of those scripts pins
# one release (version, and per host the asset's sha256 and the extracted binary's sha256) and calls install_pinned.

# default_tool_dir ROOT [DIR]: DIR if given, else $RUNNER_TEMP/security-tools in CI, else ROOT/.cache/security-tools.
default_tool_dir() {
  if [ -n "${2:-}" ]; then
    printf '%s\n' "$2"
  elif [ -n "${RUNNER_TEMP:-}" ]; then
    printf '%s\n' "${RUNNER_TEMP}/security-tools"
  else
    printf '%s\n' "$1/.cache/security-tools"
  fi
}

# sha256_of FILE: FILE's sha256 in hex.
sha256_of() {
  if command -v sha256sum >/dev/null; then
    sha256sum "$1" | cut -d' ' -f1
  else
    command -v shasum >/dev/null || die "sha256sum or shasum is required"
    shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

# install_pinned TOOL_DIR NAME URL ARCHIVE_SHA256 BINARY_SHA256: put the release archive's NAME binary at TOOL_DIR/NAME
# and print that path on stdout.
#
# TOOL_DIR is created if missing and must belong to this user. A TOOL_DIR/NAME whose sha256 is BINARY_SHA256 is kept,
# and nothing is downloaded or run. Otherwise the archive at URL is fetched over HTTPS only (redirects included, up to
# 3 retries) into a fresh mktemp -d directory inside TOOL_DIR, and NAME is installed only if the archive's sha256 is
# ARCHIVE_SHA256 and the extracted binary's is BINARY_SHA256; any failure leaves TOOL_DIR as it was.
install_pinned() {
  local dir=$1 name=$2 url=$3 archive_sum=$4 binary_sum=$5 bin stage archive got
  command -v curl >/dev/null || die "curl is required"
  command -v tar >/dev/null || die "tar is required"
  mkdir -p "${dir}" || die "cannot create ${dir}"
  [ -O "${dir}" ] || die "${dir} is not owned by this user; choose a directory this user owns"
  dir=$(cd "${dir}" && pwd)
  bin="${dir}/${name}"

  if [ -f "${bin}" ] && [ "$(sha256_of "${bin}")" = "${binary_sum}" ]; then
    chmod 0755 "${bin}"
    printf '%s\n' "${bin}"
    return 0
  fi

  stage=$(mktemp -d "${dir}/.install-${name}.XXXXXX")
  # The installers are separate processes, so this trap is the script's only one.
  # shellcheck disable=SC2064
  trap "rm -rf '${stage}'" EXIT
  archive="${stage}/${url##*/}"
  curl --proto '=https' --proto-redir '=https' --tlsv1.2 --fail --silent --show-error --location --retry 3 \
    --output "${archive}" "${url}" || die "downloading ${name} from ${url} failed"
  got=$(sha256_of "${archive}")
  [ "${got}" = "${archive_sum}" ] ||
    die "${name}: ${url} has sha256 ${got}, not the pinned ${archive_sum}; nothing installed"
  tar -xzf "${archive}" -C "${stage}" "${name}"
  got=$(sha256_of "${stage}/${name}")
  [ "${got}" = "${binary_sum}" ] ||
    die "${name}: the binary in ${url} has sha256 ${got}, not the pinned ${binary_sum}; nothing installed"
  chmod 0755 "${stage}/${name}"
  mv -f "${stage}/${name}" "${bin}"
  rm -rf "${stage}"
  printf '%s\n' "${bin}"
}
