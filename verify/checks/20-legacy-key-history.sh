#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-legacy-key-history"
if ! run_go_test ./internal/server '^TestGate_LegacyKeyHistory$' 120s; then
  gate_fail "legacy key history not preserved"
  exit 1
fi
gate_pass
