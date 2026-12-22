# Revision benchmark

Most vector benchmarks load a dataset once and search it. This one keeps changing the facts, then asks about the present and the past.

Every run holds the same number of rows. What grows is the number of revisions per fact: 1, 5, 20, 50. Each revision goes through `Supersede`, so it closes the old row and adds a new one with a slightly moved vector. Facts change in a new random order each round.

```bash
make bench-revisions
```

It needs no dataset: by default it generates clustered vectors. It creates its databases in a temporary directory and deletes them at the end.

## What it measures

| Query | Asks |
| --- | --- |
| `now` | Nearest facts as they are now |
| `now, index only` | The same, without loading the result rows from the store |
| `now, one tenant` | The same, limited to one of 100 tenant tags |
| `valid_at the past` | Nearest facts as they were halfway through the revisions |
| `as_of the past` | The same, using only what had been written by then |
| `now, post-filter x10` | A baseline: fetch 100 rows from the same index with no time filter, then drop the outdated ones. This is what an application has to do when its vector store does not know about time. |

- **recall@10** is measured against an exact scan of the facts valid at the time asked about, on float32 vectors. With the default SQ8 index it includes the loss from quantization.
- **wrong** counts results that were not valid then, or lacked the tag. Anything but 0 is a bug.
- **short** counts queries that returned fewer than 10 results although more existed.
- **p50, p99** are for one query at a time, over three passes after one to warm up. **QPS** is with one client per logical CPU.

Searches run in-process and load the result rows, but do not go through gRPC.

## Running it on another machine

It is one static binary, so a server needs neither Go nor the repository:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o revisions ./bench/revisions
./revisions -rows 1000000 -out results.json
```

The output records the CPU, core count, Go version and commit. It does not record the host name. Only compare numbers from the same machine.

Useful flags: `-float` (float32 instead of SQ8), `-ef 16,64,256` (measure several beam widths on one index), `-sync` (fsync every write, as `chronod` does), `-revisions 1,50`, and `-vectors` with `-queries` to use fvecs files such as SIFT. Vectors are scaled to length 1. `-h` lists the rest.

## Comparing with hnswlib and Qdrant

`-export DIR` writes each run's vectors and right answers to files. [compare/compare.py](compare/compare.py) feeds the same data to [hnswlib](https://github.com/nmslib/hnswlib) 0.8.0, [Qdrant](https://qdrant.tech) 1.20.4 and a ChronoDB server, and grades them the same way. It first recomputes the right answers itself, so a mistake in the Go benchmark cannot hide.

None of the three gets a handicap that its users could avoid:

| Engine | How it handles revisions | Setup |
| --- | --- | --- |
| hnswlib | Every revision is an element. A C++ filter function checks validity and tenant during the search. `now, current only` searches a second index that holds only current facts: the best case for the present, with no past. | In-process C++, `-O3 -march=native`, M 16, ef_construction 200, float32 |
| Qdrant | Every revision is a point with `valid_from`, `valid_to` and `tenant`. Closing one sets its `valid_to`. | Docker, M 16, ef_construct 200, `default_segment_number` 1, payload indexes on all three fields (`tenant` as tenant key) created before loading, search after indexing finished. Once with float32, once with int8 plus rescoring and 2x oversampling, and each of those with and without ACORN, its option for strict filters. Without it, approximate searches of the past miss most answers on SIFT, so judge Qdrant by the ACORN rows there. |
| ChronoDB | `SupersedeEdge` | `chronod` in Docker, once with `--vector-type float32` and once with the default `sq8`. ef_search is 64 and every write is synced. |

Compare hnswlib with the `now, index only` rows of the Go benchmark: both run in-process and return only IDs. Compare Qdrant with the ChronoDB server: both answer gRPC requests from the same Python client, using raw stubs, and return payloads. `round_trip_ms` is the part of those times that an empty request needs as well.

```bash
python3 -m venv tmp/compare && tmp/compare/bin/pip install qdrant-client==1.20.1 numpy
tmp/compare/bin/pip download --no-deps --no-binary hnswlib -d tmp hnswlib==0.8.0 && tar xzf tmp/hnswlib-0.8.0.tar.gz -C tmp
go build -o tmp/revisions ./bench/revisions
CGO_ENABLED=0 GOOS=linux go build -o tmp/chronod ./cmd/chronod
tmp/revisions -ef 16,32,64,128,256 -export tmp/data -out tmp/revisions.json
tmp/compare/bin/python bench/revisions/compare/compare.py --data tmp/data --hnswlib tmp/hnswlib-0.8.0 \
    --chronod tmp/chronod --work tmp --out tmp/compare.json
```

It needs Docker, a C++ compiler and Python 3.10 or newer, and starts and removes its own containers. Load times are in the output but are not comparable: ChronoDB syncs each write to disk, and Qdrant is loaded in batches of 500.

The random changes come from one stream, so the vectors of a run depend on the revision counts that ran before it in the same launch. Compare engines on one export, not on two launches.

## Results

Measured on 2026-12-16 and 2026-12-22 on AWS c7i.4xlarge machines (Intel Xeon Platinum 8488C, 16 hardware threads, gp3 volumes): 1,000,000 rows of SIFT vectors, 1,000 queries, ef_search 64 unless stated. Cells give recall@10 / p50 in ms. No engine returned a wrong result. Raw files are in [chronodb-docs](https://github.com/chrono-database/chronodb-docs) under `archive/benchmarks/revisions/`.

**ChronoDB in-process**, result rows loaded from the store:

| Query | Vectors | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | float32 | 0.961 / 0.49 | 0.994 / 0.89 | 0.9999 / 2.53 | 1.000 / 3.62 |
| Now | SQ8 | 0.901 / 0.34 | 0.932 / 0.77 | 0.940 / 2.76 | 0.940 / 4.18 |
| Now, one tenant | float32 | 1.000 / 5.36 | 1.000 / 2.67 | 1.000 / 1.19 | 1.000 / 1.60 |
| Now, one tenant | SQ8 | 0.949 / 4.98 | 0.962 / 2.22 | 0.972 / 1.83 | 0.975 / 0.81 |
| Past, `valid_at` | float32 | – | 0.991 / 0.93 | 0.999 / 1.64 | 1.000 / 4.06 |
| Past, `valid_at` | SQ8 | – | 0.930 / 0.90 | 0.940 / 1.81 | 0.945 / 3.98 |
| Past, `valid_at` and `as_of` | float32 | – | 0.991 / 1.06 | 0.999 / 1.88 | 1.000 / 4.10 |
| Past, `valid_at` and `as_of` | SQ8 | – | 0.930 / 0.99 | 0.940 / 2.13 | 0.944 / 3.91 |
| Now, filtered afterwards | float32 | – | 0.974 / 1.30 | 0.199 / 1.20 | 0.017 / 1.11 |
| Now, filtered afterwards | SQ8 | – | 0.916 / 0.99 | 0.204 / 1.09 | 0.017 / 1.12 |

**In-process, float32**, IDs only unless marked. hnswlib uses SIMD instructions, ChronoDB is plain Go:

| Query | Engine | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | ChronoDB index | 0.961 / 0.41 | 0.994 / 0.78 | 0.9999 / 2.38 | 1.000 / 3.60 |
| Now | hnswlib | 0.954 / 0.14 | 0.998 / 0.43 | 0.9999 / 1.63 | 1.000 / 5.59 |
| Now | hnswlib, current facts only | – | 0.982 / 0.07 | 0.991 / 0.04 | 0.993 / 0.04 |
| Now, one tenant | ChronoDB, rows loaded | 1.000 / 5.36 | 1.000 / 2.67 | 1.000 / 1.19 | 1.000 / 1.60 |
| Now, one tenant | hnswlib | 1.000 / 6.92 | 1.000 / 23.96 | 1.000 / 74.98 | 1.000 / 149.78 |
| Now, one tenant | hnswlib, `efSearch` 16 | 0.996 / 2.02 | 0.9998 / 6.89 | 1.000 / 23.18 | 1.000 / 57.06 |
| Past | ChronoDB, rows loaded | – | 0.991 / 0.93 | 0.999 / 1.64 | 1.000 / 4.06 |
| Past | hnswlib | – | 0.997 / 0.40 | 0.9999 / 1.07 | 1.000 / 2.63 |

**Servers over gRPC, float32:**

| Query | Engine | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | ChronoDB | 0.961 / 1.36 | 0.994 / 2.02 | 1.000 / 3.66 | 1.000 / 4.45 |
| Now | Qdrant | 0.961 / 1.57 | 0.983 / 1.68 | 0.877 / 1.21 | 0.996 / 1.23 |
| Now | Qdrant, ACORN | 0.964 / 1.39 | 0.982 / 2.18 | 0.998 / 2.93 | 0.991 / 2.09 |
| Now, one tenant | ChronoDB | 1.000 / 6.88 | 1.000 / 3.85 | 1.000 / 2.86 | 1.000 / 2.06 |
| Now, one tenant | Qdrant | 1.000 / 2.26 | 1.000 / 1.68 | 1.000 / 1.43 | 1.000 / 1.43 |
| Now, one tenant | Qdrant, ACORN | 1.000 / 2.44 | 1.000 / 1.67 | 1.000 / 1.49 | 1.000 / 1.48 |
| Past | ChronoDB | – | 0.991 / 2.03 | 0.9995 / 2.83 | 1.000 / 4.45 |
| Past | Qdrant | – | 0.087 / 1.11 | 0.978 / 1.34 | 0.962 / 1.33 |
| Past | Qdrant, ACORN | – | 0.836 / 2.24 | 0.999 / 3.62 | 0.9999 / 3.82 |

**Servers over gRPC, one byte per number.** Qdrant re-ranks with the original vectors, ChronoDB does not. The ChronoDB numbers for 1, 5 and 20 revisions come from a machine that was about 15% faster than the others on our calibration. Qdrant with ACORN was not measured at 50 revisions on these vectors:

| Query | Engine | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | ChronoDB, SQ8 | 0.901 / 1.03 | 0.932 / 1.66 | 0.941 / 3.23 | 0.940 / 4.96 |
| Now | Qdrant | 0.957 / 1.37 | 0.970 / 1.47 | 0.954 / 1.19 | 0.996 / 1.60 |
| Now | Qdrant, ACORN | 0.955 / 1.32 | 0.981 / 1.81 | 0.999 / 2.78 | – |
| Now, one tenant | ChronoDB, SQ8 | 0.949 / 5.35 | 0.962 / 2.78 | 0.972 / 2.09 | 0.975 / 1.96 |
| Now, one tenant | Qdrant | 1.000 / 1.55 | 1.000 / 1.61 | 1.000 / 1.29 | 1.000 / 1.67 |
| Now, one tenant | Qdrant, ACORN | 1.000 / 1.81 | 1.000 / 1.53 | 1.000 / 1.52 | – |
| Past | ChronoDB, SQ8 | – | 0.930 / 1.51 | 0.940 / 2.49 | 0.945 / 4.95 |
| Past | Qdrant | – | 0.085 / 1.22 | 0.992 / 1.84 | 1.000 / 10.12 |
| Past | Qdrant, ACORN | – | 0.878 / 2.73 | 0.9996 / 3.37 | – |

In the server tables, the column for 50 revisions was measured on 2026-12-22 and the others on 2026-12-16. Within a column, all engines got identical vectors.

Where ChronoDB loses:

- At equal recall (at least 0.99), hnswlib is 1.5 to 2.9 times faster for current facts and 1.6 to 2.0 times faster for the past, at every number of revisions. The table above uses `efSearch` 64 for both, which is wider than hnswlib needs at 50 revisions: with 16 it reaches 0.999 in 2.02 ms.
- At equal recall, Qdrant is faster for every query at 20 and 50 revisions.
- Searching current facts slows down as revisions pile up. An index of current facts alone is much faster.
- Qdrant is faster for one tenant.
- SQ8 recall stays between 0.90 and 0.94 for current facts, because results are not re-ranked with exact vectors.
- At 50 revisions, searches of the past with `valid_at` scan instead of walking the graph. One at a time that is about as fast, but with 16 clients it answers about a third fewer queries per second with float32, and almost half fewer with SQ8.
