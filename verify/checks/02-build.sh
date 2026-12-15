#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"

gate_start "gate-build"
cd "$REPO_ROOT"
if ! go build ./...; then
  gate_fail "go build ./... failed"
  exit 1
fi
gate_pass
