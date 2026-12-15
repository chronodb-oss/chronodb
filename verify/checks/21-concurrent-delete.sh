#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-concurrent-delete"
if ! run_go_test ./internal/server '^TestGate_ConcurrentDelete$' 180s; then
  gate_fail "concurrent deletes conflicted"
  exit 1
fi
gate_pass
