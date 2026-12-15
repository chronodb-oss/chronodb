#!/usr/bin/env bash
# Shared helpers for verify/checks/*.sh. Sourced by each check and by run.sh.

set -euo pipefail

VERIFY_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$VERIFY_ROOT/.." && pwd)"
# shellcheck disable=SC1091
set -a
source "$VERIFY_ROOT/thresholds.env"
set +a

# Prefer the toolchain required by go.mod (patch releases for stdlib CVEs).
export GOTOOLCHAIN="${GOTOOLCHAIN:-auto}"

GATE_ID=""
GATE_STATUS="" # pass|fail
GATE_REASON=""

gate_start() {
  GATE_ID="$1"
  GATE_STATUS=""
  GATE_REASON=""
  echo "GATE start $GATE_ID"
}

gate_pass() {
  GATE_STATUS="pass"
  echo "GATE pass $GATE_ID"
}

gate_fail() {
  GATE_STATUS="fail"
  GATE_REASON="${1:-failed}"
  echo "GATE fail $GATE_ID: $GATE_REASON"
}

# Run a Go test matching -run. Exit status is captured; use with gate_pass/gate_fail.
run_go_test() {
  local pkg="$1"
  local run="$2"
  local timeout="${3:-120s}"
  (cd "$REPO_ROOT" && go test "$pkg" -count=1 -timeout="$timeout" -run "$run")
}

is_known_failure() {
  local id="$1"
  [[ -f "$VERIFY_ROOT/known-failures.txt" ]] || return 1
  grep -E "^${id}$" "$VERIFY_ROOT/known-failures.txt" >/dev/null 2>&1
}
