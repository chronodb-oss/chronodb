#!/usr/bin/env bash
# tier: pr
# chronod must refuse non-loopback binds without CHRONODB_PASSWORD unless insecure is set.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
gate_start "gate-auth-fail-closed"
if ! run_go_test ./internal/server '^TestCheckBindAuth$' 60s; then
  gate_fail "CheckBindAuth unit test failed"
  exit 1
fi
gate_pass
