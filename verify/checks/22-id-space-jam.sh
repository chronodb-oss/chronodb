#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-id-space-jam"
if ! run_go_test ./internal/server '^TestGate_IDSpaceJam$' 60s; then
  gate_fail "MaxUint32 ingest jammed auto-id space"
  exit 1
fi
gate_pass
