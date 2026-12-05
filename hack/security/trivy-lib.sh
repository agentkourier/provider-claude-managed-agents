# shellcheck shell=bash
# Shared by hack/security/scan-image.sh and hack/release/sbom.sh, the two scripts that run Trivy on what a release
# ships; sourced, not run. The caller defines die.

# refuse_trivy_env: die naming the first TRIVY_* variable in the environment other than TRIVY_BIN. Trivy reads
# TRIVY_<FLAG> as that flag, so such a variable could hide findings from a scan (TRIVY_IGNORE_STATUS, TRIVY_VEX) or
# drop packages from an SBOM (TRIVY_SKIP_FILES, TRIVY_SKIP_DIRS, TRIVY_PKG_TYPES). TRIVY_BIN names the binary and is
# not a Trivy setting; no script or workflow in this repository sets any other TRIVY_ variable. Callers also pass
# Trivy an empty --config, so it loads no trivy.yaml from its working directory.
refuse_trivy_env() {
  local name
  for name in $(compgen -e); do
    case "${name}" in
      TRIVY_BIN) ;;
      TRIVY_*) die "${name} is set; Trivy runs here with no TRIVY_* variable but TRIVY_BIN" ;;
    esac
  done
}
