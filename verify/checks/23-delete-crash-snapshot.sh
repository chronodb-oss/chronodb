#!/usr/bin/env bash
# tier: nightly
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-delete-crash-snapshot"
if ! run_go_test ./internal/server '^TestGate_DeleteCrashSnapshot$' 180s; then
  gate_fail "ghost vectors after unclean stop"
  exit 1
fi
gate_pass
