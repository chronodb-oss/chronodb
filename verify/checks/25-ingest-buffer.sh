#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-ingest-buffer"
if ! run_go_test ./internal/server '^TestGate_IngestBuffer$' 120s; then
  gate_fail "oversized ingest stream was accepted"
  exit 1
fi
gate_pass
