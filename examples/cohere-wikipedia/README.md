# ChronoDB Showcase: Time-Travel Vector Search

ChronoDB is a vector engine that treats **time** as a first-class citizen. Unlike databases that only reflect “now,” ChronoDB can answer *as-of* queries: **the same embedding query returns different neighbors depending on `ValidAt`.**

This example loads the **Cohere Wikipedia** parquet shard (precomputed embeddings) into ChronoDB and runs a small **time-travel** demo: a synthetic 2026 “Starship” update is visible only when `ValidAt` is in 2026.

## Prerequisites

- Go **1.23+**
- Python **3.10+** (for client-side loader/demo)
- ~600 MB free disk for one English shard + Badger store (adjust `-n` to use less)
- `curl` (for `make download`)

## Dataset

Parquet columns (English shard): `_id`, `url`, `title`, `text`, `emb`. The `emb` column is a **LIST** in Parquet (often inner field `item` on Hugging Face / Cohere files); the Go loader mirrors that nesting (`emb` → `list` → `item float32`) and indexes the raw float32 vectors. If you change datasets, adjust `CohereRow` in `loader.go` to match the file schema.

After `go mod tidy`, download data from the **repository root**:

```bash
go mod tidy
make -C examples/cohere-wikipedia download
```

## Python Loader + Demo (recommended)

The Go server (`chronod`) remains the engine. Ingestion/query demo is done from Python
for easier Parquet handling and richer data tooling.

1) Start the server:

```bash
make server DB=./tmp/showcase-db ADDR=:50051
```

2) Install Python deps:

```bash
python -m venv examples/cohere-wikipedia/.venv
source examples/cohere-wikipedia/.venv/bin/activate
pip install -r examples/cohere-wikipedia/requirements.txt
```

3) Generate Python gRPC stubs from proto:

```bash
# Run from repository root so output lands in proto/chronodb/v1/
python -m grpc_tools.protoc \
  -I. \
  --python_out=. \
  --grpc_python_out=. \
  proto/chronodb/v1/chronodb.proto
```

Or use the example Makefile (from repo root or this directory). It automatically uses `examples/cohere-wikipedia/.venv/bin/python` when that interpreter exists; otherwise it falls back to `python3`.

```bash
make -C examples/cohere-wikipedia py-install py-proto
make -C examples/cohere-wikipedia py-loader ADDR=localhost:50051 N=50000
make -C examples/cohere-wikipedia py-demo
```

4) Load parquet into server (streaming ingest):

```bash
cd examples/cohere-wikipedia
PYTHONPATH=../.. python loader.py --data datasets/0000.parquet --addr localhost:50051 --n 50000
```

5) Run temporal demo client:

```bash
PYTHONPATH=../.. python demo_client.py --data datasets/0000.parquet --addr localhost:50051 --k 32
```

### Python loader flags

| Flag | Default | Meaning |
|------|---------|---------|
| Flag | Default | Meaning |
|------|---------|---------|
| `--data` | `datasets/0000.parquet` | Parquet path |
| `--addr` | `localhost:50051` | gRPC server address |
| `--n` | `50000` | Max rows to ingest |
| `--batch-size` | `512` | Edges per streamed ingest message |
| `--valid-from` | `1701388800` | Unix seconds |



## Python stress / QA suite (`temporal_stress_tests.py`)

Integration-style checks against a **running** `chronod` (same gRPC stack as the loader). Uses Parquet for embedding dimension and for graph/SQ8 scenarios.

```bash
# Terminal A: fresh DB recommended for stable counts
make server DB=./tmp/stress-db ADDR=:50051

# Terminal B
make -C examples/cohere-wikipedia py-stress ADDR=localhost:50051
```

Optional:

- **Throughput smoke**: `CHRONODB_STRESS_THROUGHPUT=1 make -C examples/cohere-wikipedia py-stress`
- **Latency reporter** (Search mean/stdev ms while ingesting batches — shows how query latency trends as this run adds vectors):  
  - Only reporter: `make -C examples/cohere-wikipedia py-stress-latency`  
  - After unit tests: `make -C examples/cohere-wikipedia py-stress-with-latency` or `CHRONODB_STRESS_LATENCY=1` with `py-stress`  
  - Flags: `--latency-k`, `--latency-batches`, `--latency-batch-size`, `--latency-search-reps`, `--latency-warmup` (see `python temporal_stress_tests.py -h`).  
  The `edges_ingested_this_run` column counts only vectors added during the reporter; the server may already hold more from earlier loads.
- **Cold boot** (starts/stops `chronod` twice on a temp dir): set `CHRONOD_BIN` to the `chronod` executable and optionally `CHRONODB_STRESS_ADDR=127.0.0.1:59991` if the default port is busy.

| Test | What it checks |
|------|------------------|
| Vanishing point | `valid_at = valid_from - 1` hides the edge |
| Evolution | Two non-overlapping validity windows → different payloads at different `valid_at` |
| HNSW shadow | At 2023 `valid_at`, no result has `valid_from` ≥ 2026-01-01 |
| SQ8 ranking | Random `a` + perturbed `b`; query `a` ranks self closer than twin |
| Delete | After `Delete`, id missing from `Search` |
| Throughput | Optional ingest rate printout |
| Latency report | Search timing vs. batches ingested in this session |
| Cold boot | Data survives process restart (needs `CHRONOD_BIN`) |

## What the demo does

1. Opens ChronoDB with **float32 HNSW** (`HNSW_FLAT`, cosine; tune **EfSearch** / **M** / **EfConstruction** in `main.go`).
2. **Ingests** up to `-n` rows: `emb` → `VectorFloat`, JSON metadata → `Payload`, `ValidFrom = 1701388800` (Unix seconds).
3. Picks a **query embedding** from the index: prefers a row whose `title`/`text` mentions **Starship** or **SpaceX**; if this shard / row range has no such article (common), it **falls back to the first ingested row**. The time-travel behavior does not depend on a specific topic — only on `ValidAt` vs `ValidFrom`/`ValidTo`.
4. Inserts **five** synthetic edges valid from **2026-01-01** with the **same** embedding and payload (a small “bridge cluster” so HNSW has more attachment points after bulk ingest — a single late node can behave like an isolated island). No external embedder; the label is illustrative.
5. Runs **`ExecuteSearch`** twice with the same query vector (large **k** so HNSW is more likely to return a duplicate embedding; ANN is still not exact).
   - `ValidAt` ≈ **2023** — the 2026-only edge is **excluded** by temporal rules.
   - `ValidAt` = **2026-01-01** — the synthetic edge can **appear** in top‑k.
6. Prints **direct cosine distance** query→synthetic (should be ~0) and, if needed, a **diagnostic** second search with higher k — so “missing” in top‑k is explained as approximate search, not temporal bugs.

## Expected output (shape)

- Progress lines: `ingested 10000 parquet rows`, …
- Two labeled result sections with distances and `ValidFrom`.
- Closing line explaining that the synthetic edge appears only in the 2026 `ValidAt` result when filtering behaves as expected.

## Layout

| File | Role |
|------|------|
| `main.go` | CLI (`-data`, `-db`, `-n`, `-demo`) |
| `loader.go` | `LoadParquet` → `IngestBatch` |
| `demo.go` | `RunShowcase` (insert 2026 cluster, two searches) |
| `Makefile` | `download`, `run`, `clean` |

## Troubleshooting

- **No Starship/SpaceX in your rows**: the demo still runs using the first indexed row; stdout will say so. Increase `-n` or try another shard if you want the keyword match.
- **`no embeddings ingested` / empty index**: usually a **schema mismatch** (wrong column name or LIST tags on `emb`, e.g. missing `list` / wrong `element=`). Remove the old DB (`make -C examples/cohere-wikipedia clean` or delete `-db` dir) and re-run after fixing tags.
- **Parquet schema errors**: column names or `emb` physical type may differ by dataset version; adjust `CohereRow` in `loader.go`.
- **Module / sum errors**: run `go mod tidy` from the repo root after pulling.
- **HNSW / “island” behavior**: if you re-run often, **delete** `-db` (or `make -C examples/cohere-wikipedia clean`) so Badger and graph state stay consistent with ingestion order. Tune **M**, **EfConstruction**, and **EfSearch** in `main.go` (defaults are already fairly high). The demo uses five duplicate embeddings on purpose to widen the graph target; ANN search is still not exact k-NN.
