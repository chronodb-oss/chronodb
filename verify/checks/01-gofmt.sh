#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"

gate_start "gate-gofmt"
cd "$REPO_ROOT"
bad="$(gofmt -l $(git ls-files '*.go'))"
if [[ -n "$bad" ]]; then
  gate_fail "unformatted files: $bad"
  exit 1
fi
gate_pass
