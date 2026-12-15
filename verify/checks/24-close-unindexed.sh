#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-close-unindexed"
if ! run_go_test ./internal/server '^TestGate_CloseUnindexed$' 120s; then
  gate_fail "CloseEdge failed on stored-but-unindexed edge"
  exit 1
fi
gate_pass
