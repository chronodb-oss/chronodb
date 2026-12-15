#!/usr/bin/env bash
# Run three SIFT1M float benchmarks with ef_construction 64, 128, 200.
# Compare JSON: phase1_ingestion.edges_per_sec vs phase3_recall at your target ef_search.
# Usage (from repo root): ./bench/sift/sweep.sh [path-to-data-dir]
set -euo pipefail

DATA_DIR="${1:-./datasets/sift}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
OUT_DIR="${ROOT}/bench/sift/results/runs"
mkdir -p "${OUT_DIR}"

cd "${ROOT}"
TS="$(date +%Y%m%d-%H%M%S)"
for EFC in 64 128 200; do
  OUT="${OUT_DIR}/sift-float-efc${EFC}-${TS}.json"
  echo "=== ef_construction=${EFC} -> ${OUT}"
  go run ./bench/sift -data "${DATA_DIR}" -float true -ef-construction "${EFC}" -out "${OUT}"
done

echo ""
echo "Done. Compare fields: index_build, phase1_ingestion.edges_per_sec, phase3_recall (mean_recall_at_10 per ef_search)."
