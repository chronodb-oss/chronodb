#!/usr/bin/env bash
# tier: pr
# Confirms delete-then-search no longer panics (Phase 0 baseline).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"

gate_start "gate-delete-churn"
if ! run_go_test ./internal/server '^TestProd_DeleteThenSearchAtScale$' 180s; then
  gate_fail "delete-then-search churn failed"
  exit 1
fi
gate_pass
