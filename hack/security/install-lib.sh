# shellcheck shell=bash
# Shared by install-gitleaks.sh, install-trivy.sh and install-zizmor.sh; sourced, not run. Each of those scripts pins
# one release (version, asset and sha256 per host) and calls install_pinned.

# install_pinned TOOL_DIR NAME VERSION_LINE URL SHA256 VERSION_COMMAND...: put the release archive's NAME binary at
# TOOL_DIR/NAME and print that path on stdout.
#
# TOOL_DIR is created if missing and must belong to this user, since a binary already there is run to read its
# version. When TOOL_DIR/NAME is executable and the first line of `TOOL_DIR/NAME VERSION_COMMAND...` is exactly
# VERSION_LINE, nothing is downloaded. Otherwise the archive at URL is fetched over HTTPS only (redirects included,
# up to 3 retries) into a fresh mktemp -d directory inside TOOL_DIR, checked against SHA256, and only then is NAME
# extracted and moved into place; a failed download or checksum leaves TOOL_DIR as it was.
install_pinned() {
  local dir=$1 name=$2 version_line=$3 url=$4 checksum=$5
  shift 5
  local bin stage archive
  command -v curl >/dev/null || die "curl is required"
  command -v tar >/dev/null || die "tar is required"
  mkdir -p "${dir}" || die "cannot create ${dir}"
  [ -O "${dir}" ] || die "${dir} is not owned by this user; choose a directory this user owns"
  dir=$(cd "${dir}" && pwd)
  bin="${dir}/${name}"

  if [ -x "${bin}" ] && [ "$("${bin}" "$@" 2>/dev/null | head -n 1)" = "${version_line}" ]; then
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

  if command -v sha256sum >/dev/null; then
    printf '%s  %s\n' "${checksum}" "${archive}" | sha256sum --check --strict - >/dev/null
  else
    command -v shasum >/dev/null || die "sha256sum or shasum is required"
    printf '%s  %s\n' "${checksum}" "${archive}" | shasum -a 256 --check --strict - >/dev/null
  fi || die "${name}: ${url} does not match the pinned sha256 ${checksum}; nothing installed"

  tar -xzf "${archive}" -C "${stage}" "${name}"
  chmod 0755 "${stage}/${name}"
  mv -f "${stage}/${name}" "${bin}"
  rm -rf "${stage}"
  printf '%s\n' "${bin}"
}
