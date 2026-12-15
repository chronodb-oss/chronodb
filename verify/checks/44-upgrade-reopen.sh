#!/usr/bin/env bash
# tier: release
# Restart/upgrade drill: reopen a just-closed DB and confirm vector counts match.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
export CHRONODB_GATES=1
gate_start "gate-upgrade-reopen"
if ! run_go_test ./internal/server '^TestGate_UpgradeReopen$' 180s; then
  gate_fail "reopen after close lost vectors"
  exit 1
fi
gate_pass
