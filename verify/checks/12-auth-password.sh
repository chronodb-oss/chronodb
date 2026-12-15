#!/usr/bin/env bash
# tier: pr
# Password mode rejects unauthenticated data RPCs (Phase 0 baseline).
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"

gate_start "gate-auth-password"
if ! run_go_test ./internal/server '^TestProd_AuthRequired$' 60s; then
  gate_fail "password-mode auth gate failed"
  exit 1
fi
gate_pass
