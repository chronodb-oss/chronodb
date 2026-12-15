#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"

gate_start "gate-close-loop"
if ! run_go_test ./internal/server '^TestProd_CloseEdgeLoop$' 180s; then
  gate_fail "CloseEdge loop failed"
  exit 1
fi
gate_pass
