#!/usr/bin/env bash
# tier: nightly
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-delete-cost"
if ! run_go_test ./internal/server '^TestGate_DeleteCost$' 600s; then
  gate_fail "delete cost exceeded threshold"
  exit 1
fi
gate_pass
