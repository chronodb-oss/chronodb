#!/usr/bin/env bash
# tier: nightly
# SIFT1M recall@10 must meet SIFT_RECALL_AT_10_MIN at the checked ef_search.
# Float32 SIFT hits ≥0.95 by ef_search=128 (not at 64); override with CHRONODB_SIFT_EF_SEARCH.
# Set CHRONODB_SIFT_RESULTS to a prior results.json to skip a multi-hour rebuild.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# shellcheck disable=SC1091
source "$ROOT/lib.sh"
gate_start "gate-sift-recall"

DATA="${CHRONODB_SIFT_DATA:-$REPO_ROOT/datasets/sift}"
OUT="${CHRONODB_SIFT_RESULTS:-}"
EF_CHECK="${CHRONODB_SIFT_EF_SEARCH:-128}"
MIN_RECALL="${SIFT_RECALL_AT_10_MIN:-0.95}"
EF_C="${CHRONODB_SIFT_EF_CONSTRUCTION:-200}"

need=(
  "$DATA/sift_base.fvecs"
  "$DATA/sift_query.fvecs"
  "$DATA/sift_groundtruth.ivecs"
)
for f in "${need[@]}"; do
  if [[ ! -f "$f" ]]; then
    gate_fail "missing SIFT dataset file: $f"
    exit 1
  fi
done

if [[ -z "$OUT" ]]; then
  OUT="$(mktemp -t chronodb-sift-XXXXXX.json)"
  WORK="$(mktemp -d -t chronodb-sift-work-XXXXXX)"
  cleanup() { rm -rf "$WORK" "$OUT"; }
  trap cleanup EXIT
  echo "running SIFT1M float bench (ef_construction=$EF_C) → $OUT"
  if ! (cd "$REPO_ROOT" && go run ./bench/sift \
      -data "$DATA" \
      -float true \
      -ef-construction "$EF_C" \
      -workdir "$WORK" \
      -keep-workdir \
      -out "$OUT"); then
    gate_fail "SIFT bench failed"
    exit 1
  fi
else
  if [[ ! -f "$OUT" ]]; then
    gate_fail "CHRONODB_SIFT_RESULTS not found: $OUT"
    exit 1
  fi
  echo "using existing results: $OUT"
fi

python3 - "$OUT" "$EF_CHECK" "$MIN_RECALL" <<'PY'
import json, sys
path, ef_s, min_s = sys.argv[1], int(sys.argv[2]), float(sys.argv[3])
with open(path) as f:
    data = json.load(f)
phase3 = data.get("phase3_recall") or []
row = next((r for r in phase3 if int(r.get("ef_search", -1)) == ef_s), None)
if row is None:
    print(f"no phase3_recall entry for ef_search={ef_s}", file=sys.stderr)
    sys.exit(2)
recall = float(row["mean_recall_at_10"])
print(f"ef_search={ef_s} mean_recall_at_10={recall:.6f} min={min_s}")
if recall < min_s:
    sys.exit(1)
PY
rc=$?
if [[ $rc -ne 0 ]]; then
  gate_fail "SIFT recall@10 below ${MIN_RECALL} at ef_search=${EF_CHECK}"
  exit 1
fi
gate_pass
