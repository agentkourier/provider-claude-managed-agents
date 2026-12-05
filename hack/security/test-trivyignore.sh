#!/usr/bin/env bash
# Tests of the Trivy ignore policy: the check (hack/security/trivyignore, which check-trivyignore.sh runs) against
# ignore files this script writes, as of a fixed date, then scan-image.sh against a fake Trivy, to show it hands Trivy
# only a file the check passed. Each case states what must happen: pass, or fail with a message that names the reason.
#
# Usage: test-trivyignore.sh (make test-scripts). Needs bash and Go.
set -euo pipefail

HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROOT=$(cd "${HERE}/../.." && pwd)
command -v go >/dev/null || { echo "error: go is required" >&2; exit 1; }

WORK=$(mktemp -d)
trap 'rm -rf "${WORK}"' EXIT

# The checker, built once; every case checks as of TODAY.
go -C "${ROOT}" build -o "${WORK}/trivyignore" ./hack/security/trivyignore
TODAY=2026-12-05

failures=0
# expect pass|fail NAME PATTERN COMMAND...: run COMMAND; it must exit 0 (pass) or non-zero with PATTERN in its output.
expect() {
  local want=$1 name=$2 pattern=$3 out status
  shift 3
  set +e
  out=$("$@" 2>&1)
  status=$?
  set -e
  if [ "${want}" = pass ] && [ "${status}" -eq 0 ] && grep -qF -- "${pattern}" <<<"${out}"; then
    echo "ok: ${name}"
  elif [ "${want}" = fail ] && [ "${status}" -ne 0 ] && grep -qF -- "${pattern}" <<<"${out}"; then
    echo "ok: ${name}"
  else
    echo "FAIL: ${name}: wanted ${want} with '${pattern}', got exit ${status}:" >&2
    printf '%s\n' "${out}" >&2
    failures=$((failures + 1))
  fi
}

# file NAME CONTENT: an ignore file named NAME holding CONTENT; prints its path.
file() {
  printf '%s\n' "$2" >"${WORK}/$1"
  echo "${WORK}/$1"
}
check() { "${WORK}/trivyignore" -today "${TODAY}" "$1"; }

# entry [KEY=VALUE]...: a valid entry, checked on 2026-12-01 and expiring 2027-02-28, with KEY's value replaced, or
# its line dropped when VALUE is "-". KEY is id, statement, evidence (the whole govulncheck block), gid (its id),
# result, checked or expired_at. A value is written into the YAML as it is.
entry() {
  local id=CVE-2026-12345 statement='The provider never decodes untrusted archives.' evidence=yes gid=GO-2026-4321
  local result='not called' checked=2026-12-01 expired_at=2027-02-28 kv
  for kv in "$@"; do local "${kv}"; done
  echo "vulnerabilities:"
  line "  - id" "${id}"
  line "    statement" "${statement}"
  if [ "${evidence}" != - ]; then
    echo "    govulncheck:"
    line "      id" "${gid}"
    line "      result" "${result}"
    line "      checked" "${checked}"
  fi
  line "    expired_at" "${expired_at}"
}
# line KEY VALUE: KEY: VALUE, or nothing when VALUE is "-". A dropped id leaves its list item a bare "-".
line() {
  if [ "$2" != - ]; then
    echo "$1: $2"
  elif [ "$1" = "  - id" ]; then
    echo "  -"
  fi
}

expect pass "the repository's ignore file" "ignored finding(s)" "${HERE}/check-trivyignore.sh"
# The example in the repository's file: its comment lines after "For example:", less their "#   ".
expect pass "the example in the repository's file" "1 ignored finding(s)" \
  check "$(file example.yaml "$(sed -n '/For example:/,$ s/^#   //p' "${ROOT}/.trivyignore.yaml")")"
expect pass "an absent file" "does not exist; Trivy ignores no finding" check "${WORK}/absent.yaml"
expect pass "an empty file" "0 ignored finding(s)" check "$(file empty.yaml '')"
expect pass "a file of comments" "0 ignored finding(s)" check "$(file comments.yaml '# nothing is ignored')"
expect pass "an empty list" "0 ignored finding(s)" check "$(file empty-list.yaml 'vulnerabilities: []')"
expect pass "a valid entry" "1 ignored finding(s)" check "$(file valid.yaml "$(entry)")"
expect pass "a valid entry narrowed to a package, as .yml" "1 ignored finding(s)" \
  check "$(file narrowed.yml "$(entry)
    purls:
      - pkg:golang/stdlib")"
expect pass "a GHSA ID, not imported" "1 ignored finding(s)" \
  check "$(file ghsa.yaml "$(entry 'id=GHSA-abcd-2345-wxyz' 'result=not imported')")"
expect pass "an expiry exactly 90 days after the check" "1 ignored finding(s)" \
  check "$(file ninety.yaml "$(entry 'expired_at=2027-03-01')")"
expect pass "a check today, expiring tomorrow" "1 ignored finding(s)" \
  check "$(file tomorrow.yaml "$(entry 'checked=2026-12-05' 'expired_at=2026-12-06')")"

expect fail "a missing reason" "vulnerabilities[0] (CVE-2026-12345): statement (the reason) is missing" \
  check "$(file no-reason.yaml "$(entry 'statement=-')")"
expect fail "a blank reason" "statement (the reason) is missing" \
  check "$(file blank-reason.yaml "$(entry "statement=' '")")"
expect fail "missing govulncheck evidence" "govulncheck evidence is missing" \
  check "$(file no-evidence.yaml "$(entry 'evidence=-')")"
expect fail "evidence without a check date" "govulncheck.checked (the date govulncheck ran) is missing" \
  check "$(file no-checked.yaml "$(entry 'checked=-')")"
expect fail "evidence without a Go vulnerability ID" 'govulncheck.id "" is not a Go vulnerability ID' \
  check "$(file no-go-id.yaml "$(entry 'gid=-')")"
expect fail "evidence that the code calls the symbol" \
  'govulncheck.result "called" is not "not called" or "not imported"' \
  check "$(file called.yaml "$(entry 'result=called')")"
expect fail "a check date in the future" "govulncheck.checked 2026-12-06 is in the future" \
  check "$(file future-check.yaml "$(entry 'checked=2026-12-06' 'expired_at=2027-01-05')")"
expect fail "a missing expiry" "expired_at is missing" check "$(file no-expiry.yaml "$(entry 'expired_at=-')")"
expect fail "an expired entry" "expired on 2026-12-04" check "$(file expired.yaml "$(entry 'expired_at=2026-12-04')")"
expect fail "an entry expiring today, which Trivy no longer applies" "expired on 2026-12-05" \
  check "$(file expires-today.yaml "$(entry 'expired_at=2026-12-05')")"
expect fail "an expiry 91 days after the check" \
  "expired_at 2027-03-02 is more than 90 days after the govulncheck check on 2026-12-01" \
  check "$(file too-far.yaml "$(entry 'expired_at=2027-03-02')")"
expect fail "an expiry with a time of day" "expired_at must be a date (YYYY-MM-DD)" \
  check "$(file timestamp.yaml "$(entry 'expired_at=2027-01-05T12:00:00Z')")"
expect fail "a missing ID" "vulnerabilities[0]: id is missing" check "$(file no-id.yaml "$(entry 'id=-')")"
expect fail "an ID Trivy does not report for Go" 'id "AVD-DS-0002" is not a CVE, GHSA or GO vulnerability ID' \
  check "$(file bad-id.yaml "$(entry 'id=AVD-DS-0002')")"
expect fail "every problem of an entry is reported" "expired_at is missing" \
  check "$(file many.yaml "$(entry 'statement=-' 'evidence=-' 'expired_at=-')")"

expect fail "malformed YAML" "malformed: yaml:" check "$(file malformed.yaml 'vulnerabilities: [')"
expect fail "a misspelt key Trivy would skip" "malformed: yaml: unmarshal errors" \
  check "$(file misspelt.yaml "$(entry 'expired_at=-')
    expires_at: 2027-02-28")"
expect fail "an expiry that is not a date" "malformed: parsing time \"soon\"" \
  check "$(file not-a-date.yaml "$(entry 'expired_at=soon')")"
expect fail "an ignore list for another scanner" "field misconfigurations not found" \
  check "$(file other-scanner.yaml "misconfigurations:
  - id: AVD-DS-0002")"
expect fail "a list that is not a list" "malformed: yaml: unmarshal errors" \
  check "$(file not-a-list.yaml 'vulnerabilities: CVE-2026-12345')"
expect fail "a second YAML document" "malformed: more than one YAML document" \
  check "$(file two-docs.yaml "vulnerabilities: []
---
$(entry 'statement=-')")"
expect fail "a file Trivy would not read as YAML" "not a .yaml or .yml file" \
  check "$(file .trivyignore "$(entry)")"

# scan-image.sh against a fake Trivy that logs its arguments to FAKE_TRIVY_LOG, one per line, and writes the report.
cat >"${WORK}/trivy" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"${FAKE_TRIVY_LOG}"
while [ "$#" -gt 0 ]; do
  [ "$1" = --output ] && echo '{}' >"$2"
  shift
done
EOF
chmod +x "${WORK}/trivy"
# scan IGNOREFILE: scan-image.sh with that ignore file and the fake Trivy; then prints Trivy's --ignorefile argument.
scan() {
  rm -f "${WORK}/trivy.log"
  TRIVYIGNORE=$1 TRIVY_BIN="${WORK}/trivy" FAKE_TRIVY_LOG="${WORK}/trivy.log" \
    "${HERE}/scan-image.sh" image:test linux/amd64 "${WORK}/report.sarif" || return
  [ -f "${WORK}/trivy.log" ] || { echo "Trivy did not run" >&2; return 1; }
  echo "--ignorefile '$(grep -A1 -x -- --ignorefile "${WORK}/trivy.log" | tail -1)'"
}

expect pass "the scan hands Trivy the repository's ignore file" "--ignorefile '${ROOT}/.trivyignore.yaml'" \
  scan "${ROOT}/.trivyignore.yaml"
expect pass "with no ignore file, the scan turns Trivy's off" "--ignorefile ''" scan "${WORK}/absent.yaml"
expect fail "the scan stops before Trivy on a file the check fails" "statement (the reason) is missing" \
  scan "${WORK}/no-reason.yaml"
[ ! -f "${WORK}/trivy.log" ] || { echo "FAIL: Trivy ran after the check failed" >&2; failures=$((failures + 1)); }

[ "${failures}" -eq 0 ] || { echo "${failures} case(s) failed" >&2; exit 1; }
echo "all Trivy ignore policy cases passed"
