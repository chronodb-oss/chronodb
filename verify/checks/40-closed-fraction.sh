#!/usr/bin/env bash
# tier: nightly
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-closed-fraction-recall"
if ! run_go_test ./internal/server '^TestGate_ClosedFractionRecall$' 300s; then
  gate_fail "search short results with mostly-closed edges"
  exit 1
fi
gate_pass
