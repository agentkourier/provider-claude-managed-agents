#!/usr/bin/env bash
# Prove that the multi-platform controller image the release pushes (or, in a dry run, writes to an OCI archive) holds,
# for each platform, exactly the layers of the image that platform's checks built and scanned.
#
#   compare-image.sh SOURCE INDEX_DIGEST OUT PLATFORM...
#
#   SOURCE        the image's repository (read with crane, $CRANE, by digest only) or an OCI archive (*.tar) holding it
#   INDEX_DIGEST  the multi-platform image's index digest (sha256:...)
#   OUT           holds diff-ids-<arch>.json for each PLATFORM: the scanned image's RootFS.Layers, as JSON
#   PLATFORM      linux/amd64 and the like: the platforms the index must hold, no more and no fewer
#
# It walks the index (BuildKit's attestation manifests, platform unknown/unknown, left out), and for each platform
# reads the image's config and compares its rootfs.diff_ids, the uncompressed layer digests, with the scanned image's:
# any difference fails. It writes OUT/image-manifests, one "<os>/<arch> <digest>" line per platform image.
set -euo pipefail

die() {
  echo "error: $*" >&2
  exit 1
}

[ $# -ge 4 ] || die "usage: compare-image.sh SOURCE INDEX_DIGEST OUT PLATFORM..."
SOURCE=$1
INDEX=$2
OUT=$3
shift 3
[[ "${INDEX}" =~ ^sha256:[0-9a-f]{64}$ ]] || die "INDEX_DIGEST must be sha256:<64 hex> (got '${INDEX}')"
[ -d "${OUT}" ] || die "OUT is not a directory: ${OUT}"
command -v jq >/dev/null || die "jq is required"
# An archive's blobs are its members blobs/sha256/<hex>, or ./blobs/sha256/<hex> when the archive was written from
# a directory as `.`; either is read. The script tests use archives they write in both forms; the layout of BuildKit's
# own type=oci archive is confirmed by the next `make release-dry-run`, which compares one.
PREFIX=
if [[ "${SOURCE}" == *.tar ]]; then
  [ -f "${SOURCE}" ] || die "no OCI archive ${SOURCE}"
  members=$(tar -tf "${SOURCE}") || die "could not list the OCI archive ${SOURCE}"
  if grep -qE '^blobs/sha256/' <<<"${members}"; then
    PREFIX=
  elif grep -qE '^\./blobs/sha256/' <<<"${members}"; then
    PREFIX=./
  else
    die "${SOURCE} has no blobs/sha256/ members; is it an OCI archive?"
  fi
else
  [ -x "${CRANE:-}" ] || die "CRANE must name crane to read ${SOURCE}"
fi

# manifest DIGEST, blob DIGEST: a manifest or a blob of the image, by digest.
manifest() {
  if [[ "${SOURCE}" == *.tar ]]; then tar -xOf "${SOURCE}" "${PREFIX}blobs/sha256/${1#sha256:}"; else "${CRANE}" manifest "${SOURCE}@$1"; fi
}
blob() {
  if [[ "${SOURCE}" == *.tar ]]; then tar -xOf "${SOURCE}" "${PREFIX}blobs/sha256/${1#sha256:}"; else "${CRANE}" blob "${SOURCE}@$1"; fi
}

index=$(manifest "${INDEX}") || die "could not read the image index ${INDEX} from ${SOURCE}"
jq -e '.manifests | type == "array"' <<<"${index}" >/dev/null || die "${INDEX} is not an image index"
jq -r '.manifests[] | select(.platform.os != "unknown") | "\(.platform.os)/\(.platform.architecture) \(.digest)"' \
  <<<"${index}" >"${OUT}/image-manifests"
[ "$(cut -d' ' -f1 "${OUT}/image-manifests" | sort)" = "$(printf '%s\n' "$@" | sort)" ] ||
  die "the image index holds $(cut -d' ' -f1 "${OUT}/image-manifests" | xargs), not $*"

while read -r platform digest; do
  arch=${platform#*/}
  scanned="${OUT}/diff-ids-${arch}.json"
  [ -f "${scanned}" ] || die "${platform}: no scanned layers in ${scanned}"
  config=$(manifest "${digest}" | jq -er '.config.digest') || die "${platform}: could not read the manifest ${digest}"
  pushed=$(blob "${config}" | jq -ec '.rootfs.diff_ids') || die "${platform}: could not read the config ${config}"
  [ "${pushed}" = "$(jq -c . "${scanned}")" ] ||
    die "${platform}: the image ${digest} has layers ${pushed}, not the scanned image's $(jq -c . "${scanned}")"
  echo "    ok: ${platform} ${digest} has the scanned image's $(jq length <<<"${pushed}") layers"
done <"${OUT}/image-manifests"
