#!/usr/bin/env bash
# tier: nightly
# GracefulStop + DB close under concurrent search must finish within 30s.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-shutdown-under-load"
if ! run_go_test ./internal/server '^TestGate_ShutdownUnderLoad$' 120s; then
  gate_fail "shutdown under load exceeded budget"
  exit 1
fi
gate_pass
