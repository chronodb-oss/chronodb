#!/usr/bin/env bash
# tier: pr
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"

gate_start "gate-unit"
cd "$REPO_ROOT"
# In GitHub Actions the workflow already runs go test -race; don't pay for it twice.
if [[ "${CI:-}" == "true" ]]; then
  echo "CI=true: skipping duplicate unit run (covered by workflow race job)"
  gate_pass
  exit 0
fi
# Local engine suites can approach 5m under load; keep headroom above CI race job.
if ! go test -count=1 -timeout=600s ./...; then
  gate_fail "go test ./... failed"
  exit 1
fi
gate_pass
