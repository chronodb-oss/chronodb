# SIFT1M benchmark

Downloads the [Texmex SIFT1M](http://corpus-texmex.irisa.fr/) dataset and place files under `./data/sift1m/`:

- `sift_base.fvecs` — 1M base vectors  
- `sift_query.fvecs` — 10K queries  
- `sift_groundtruth.ivecs` — ground-truth neighbors per query  

Run from the repository root:

```bash
make sift
# or
go run ./bench/sift -data ./data/sift1m -out bench/sift/results.json
```

**Raw float32 + L2 (closer to standard SIFT recall):**

```bash
go run ./bench/sift -data ./datasets/sift -float
```

Flags: `-workdir` (Badger dir; default is a temp dir removed on exit), `-keep-workdir`, `-out` (JSON results; default `bench/sift/results.json`), `-float` (no SQ8; stores `VectorFloat`, uses `EuclideanFloat32` in HNSW), `-ef-construction` (default `64`; higher improves recall but slows bulk ingest).

Default mode uses **L2 on SQ8** via `QuantizeSQ8Range` with global min/max from the base file and `SearchWithRange` for queries.

**Phase 0** runs before recall: for query #0 it prints raw float L2 to the ground-truth top-1 base vector, index-consistent L2, and whether that edge ID appears in the top-100 at `ef=512` (validates ID mapping and quantization vs graph).

## Production profiles (recommended defaults)

Choose based on whether you optimize for **bulk load time** or **recall at a fixed query `ef_search`**.

| Profile | `-ef-construction` | When to use |
|--------|---------------------|-------------|
| **Bulk (default)** | `64` (flag default) | Fastest full rebuilds; may need a higher runtime `ef_search` to hit the same recall as a “quality” build. |
| **Balanced** | `128` | Middle ground for ingest vs graph quality. |
| **Quality** | `200` | Closest to classic high-recall SIFT runs; slowest ingest. |

The Makefile `sift` target uses float mode with benchmark defaults. Override build quality explicitly, e.g.:

```bash
go run ./bench/sift -data ./datasets/sift -float true -ef-construction 200 -out bench/sift/results-quality.json
```

## JSON output and comparing runs

Each run writes `index_build` with **`ef_construction`**, **`m`**, and **`ingest_batch_size`** so results files are self-describing. Use these together with `phase1_ingestion.edges_per_sec` and `phase3_recall` (per-`ef_search` `mean_recall_at_10`) when comparing machines or code versions.

## EfConstruction sweep (64 / 128 / 200)

To compare ingest throughput vs recall at several build settings on the **same machine and dataset**, run the scripted sweep (three full 1M-vector runs; plan ~1–2+ hours total depending on CPU):

```bash
make sift-sweep
# or
./bench/sift/sweep.sh ./datasets/sift
```

Artifacts land under `bench/sift/results/runs/` with timestamps. Compare `index_build.ef_construction`, `phase1_ingestion`, and `phase3_recall` for the `ef_search` tier you care about (e.g. 128 or 256 in production).

To run a single configuration manually:

```bash
go run ./bench/sift -data ./datasets/sift -float true -ef-construction 128 -out bench/sift/results-efc128.json
```

## Future performance work (not required for correctness)

If CPU-bound after tuning `ef_construction` / `ef_search`:

- **SIMD L2**: hand-written AVX2 / NEON for `EuclideanFloat32` in the HNSW hot path (`internal/index/vector/hnsw`).
- **Parallel HNSW insert**: safe multi-writer graph updates (per-node or sharded locking), larger than the current batched single-writer path.
- **Badger tuning**: only worth profiling once HNSW distance and graph work are clearly not the bottleneck.
