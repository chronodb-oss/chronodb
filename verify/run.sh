#!/usr/bin/env bash
# Run production verification checks for a given tier.
# Usage: ./verify/run.sh pr|nightly|release|all
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"

TIER="${1:-pr}"
case "$TIER" in
  pr|nightly|release|all) ;;
  *)
    echo "usage: $0 pr|nightly|release|all" >&2
    exit 2
    ;;
esac

tier_ok() {
  local file="$1"
  local tag
  tag="$(grep -E '^# tier:' "$file" | head -1 | awk '{print $3}' || true)"
  [[ -z "$tag" ]] && tag="pr"
  case "$TIER" in
    all) return 0 ;;
    pr) [[ "$tag" == "pr" ]] ;;
    nightly) [[ "$tag" == "pr" || "$tag" == "nightly" ]] ;;
    release) return 0 ;;
  esac
}

PASS=0
FAIL=0
XFAIL=0
XPASS=0
SKIP=0
RESULTS=()

shopt -s nullglob
CHECKS=("$ROOT"/checks/*.sh)
if [[ ${#CHECKS[@]} -eq 0 ]]; then
  echo "no checks found in $ROOT/checks" >&2
  exit 1
fi

echo "=== chronodb verify tier=$TIER ==="

for check in "${CHECKS[@]}"; do
  name="$(basename "$check")"
  if ! tier_ok "$check"; then
    echo "SKIP $name (tier)"
    SKIP=$((SKIP + 1))
    continue
  fi
  echo "--- $name ---"
  # Each check prints GATE lines; we also capture exit code.
  set +e
  out="$("$check" 2>&1)"
  rc=$?
  set -e
  printf '%s\n' "$out"

  id="$(printf '%s\n' "$out" | awk '/^GATE (start|pass|fail)/ {print $3; exit}')"
  status="$(printf '%s\n' "$out" | awk '/^GATE (pass|fail)/ {print $2; exit}')"
  if [[ -z "$status" ]]; then
    if [[ $rc -eq 0 ]]; then
      status="pass"
    else
      status="fail"
    fi
  fi
  if [[ -z "$id" ]]; then
    id="${name%.sh}"
  fi

  known=0
  if is_known_failure "$id"; then
    known=1
  fi

  if [[ "$status" == "pass" && $rc -eq 0 ]]; then
    if [[ $known -eq 1 ]]; then
      echo "XPASS $id (remove from known-failures.txt)"
      XPASS=$((XPASS + 1))
      RESULTS+=("XPASS $id")
    else
      PASS=$((PASS + 1))
      RESULTS+=("PASS  $id")
    fi
  else
    if [[ $known -eq 1 ]]; then
      echo "XFAIL $id"
      XFAIL=$((XFAIL + 1))
      RESULTS+=("XFAIL $id")
    else
      FAIL=$((FAIL + 1))
      RESULTS+=("FAIL  $id")
    fi
  fi
done

echo
echo "=== summary tier=$TIER ==="
printf '%s\n' "${RESULTS[@]}"
echo "pass=$PASS fail=$FAIL xfail=$XFAIL xpass=$XPASS skip=$SKIP"

if [[ $FAIL -gt 0 || $XPASS -gt 0 ]]; then
  exit 1
fi
exit 0
