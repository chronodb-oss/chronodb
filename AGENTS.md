# Working on ChronoDB

Guidance for coding agents, and for people new to the code. [README.md](README.md) explains what ChronoDB does and how to use it; read "The record" and "How a query runs" there first. This file covers what the code does not make obvious.

ChronoDB is a Go database whose only stored object is an edge that carries a vector, two graph endpoints, tags, a payload and two kinds of time. The goal is a state-of-the-art memory store for facts that change. Correct answers about time come first, then recall, then speed.

## Two clocks

Most mistakes in this code come from mixing these up.

| | Valid time | Commit time |
| --- | --- | --- |
| Means | When the fact was true in the world | When ChronoDB recorded it |
| Unit | Unix **seconds** | Unix **nanoseconds** |
| Fields | `ValidFrom`, `ValidTo`: half-open, `ValidTo` is excluded | `CommitT` |
| Set by | The caller | The indexer, always. A `CommitT` set by the caller is overwritten. |
| Query | `valid_at` | `as_of` |

Zero means different things in different places:

- `valid_at = 0` is "now" in gRPC `Search` and `Traverse`, but "don't check the date" in `GetEdge` and `ListEdges`.
- In Go, `QueryOptions.ValidAt = 0` is the Unix epoch. Pass `vector.NoTemporalFilter` (-1) to skip the check. Forgetting this is the usual reason a test finds nothing.
- `as_of = 0` is the latest state everywhere.
- An open edge has `ValidTo = core.CurrentValidTo`, not 0.

## Where things are

| Path | Role |
| --- | --- |
| `cmd/chronod`, `cmd/chronicle` | The server, and an offline inspector that reads a data directory |
| `internal/server` | gRPC handlers, auth, request limits |
| `internal/engine` | Opens and closes a database, runs fused queries (`Executor`) |
| `internal/index` | `CompositeIndexer`: every write goes through it. Also the commit clock. |
| `internal/index/vector` | Time-aware vector index, history for `as_of`, choice between graph walk and scan |
| `internal/index/vector/hnsw` | The HNSW graph, distance functions, snapshot format |
| `internal/index/attribute` | Tag bitmaps, and the dictionaries of tags and relation names |
| `internal/index/graph` | Property-graph walks. Not the same thing as the HNSW graph. |
| `internal/storage/badger` | Keys, versions and transactions on disk |
| `internal/core` | The `Edge` type and its encoding |
| `pkg/memory` | Small text-in, text-out helper on top of the engine |
| `proto`, `gen` | The gRPC contract and its generated stubs |
| `verify` | Production gates, see [verify/README.md](verify/README.md) |
| `bench` | Benchmarks, each with its own README |
| `examples` | Small clients for a running `chronod`. Their tests start a server and check the answers. |

## Rules that keep data correct

1. **Badger is the only source of truth.** The vector graph and tag bitmaps live in memory and are rebuilt or corrected from it on open. `hnsw.snap` only saves time. Losing it, or finding an old one, must never change an answer.
2. **Persist first, then index.** Validate everything before the write. An edge that is on disk but cannot be indexed breaks the next open.
3. **Write through `CompositeIndexer`.** It holds the lock that orders commits and stamps `CommitT`. Writing to the store directly skips the indexes.
4. **The past does not change.** The state at a given `as_of` is final, even during writes. Call `Settle` before a new kind of `as_of` read.
5. **Replacing a fact is one transaction.** Use `Supersede`, never a close followed by an insert.
6. **Retract and delete differ.** `RetractEdge` keeps history. `DeleteEdge` erases it, and is the default for gRPC `Delete`.
7. **Filter during the search, not after.** Fetching k results and dropping the invalid ones returns too few.
8. **A database keeps one vector type**, SQ8 or float32, recorded under the `m:vector_type` key. Set vectors with `TemporalVectorIndex.SetVector`, which picks the right field. Never convert stored vectors silently: SQ8 loses detail for good.
9. **Old databases must still open.** When you change a key or an encoding, read the old form as well and add a test that opens it. A change to the snapshot format needs a new magic string, which makes old snapshots rebuild.

## Traps

- Edge IDs must fit in 32 bits, because Roaring bitmaps hold them.
- SQ8 clamps each component to [-1, 1]. Data outside that range needs scaling first, or float32.
- The vector index groups near-identical revisions on one graph node, so nodes and edges are not one to one.
- Approximate search can miss a true neighbor. Tests should compare with an exact scan and allow for recall, but allow no result that is wrong about time or tags.
- Iterators and `Lookup` return memory that is only valid until the next step or write. Copy what you keep.

## Commands

The Go version is pinned in `go.mod`.

```bash
make test-short    # quick pass while working
make test          # everything
make lint          # golangci-lint v2
make verify-pr     # the gates CI runs
make proto         # after editing the .proto; commit the regenerated stubs
make proto-check   # fails if the stubs are stale
```

Before calling a change finished, run what CI runs: `go test -race ./...`, `make lint` and `make verify-pr`. Run one test with `go test ./internal/engine -run TestName -count=1`.

## How we write code here

- Give every behavior change a test that fails without it. For storage changes, cover reopening, reopening without `hnsw.snap`, and `as_of` reads.
- For concurrency or index changes, prefer a randomized test against a simple exact model. `internal/engine/bitemporal_model_test.go` is the pattern.
- Comments say why, or state a contract. They do not repeat the code.
- Return gRPC errors with a fitting status code. Bad input is `InvalidArgument` and is rejected before anything is written.
- Cap anything a client controls: result counts, depth, bytes held in memory.
- Keep the README true. If behavior, a flag or a key prefix changes, update it in the same change.
- Use plain, short sentences in docs. Do not claim more than was measured.

## Benchmarks

- Say what was measured: hardware, dataset, dimensions, SQ8 or float32, `ef_search`, recall and latency together. Speed without recall means nothing.
- Compare engines on identical vectors, with right answers computed separately by exact search, and with each engine set up the way its own documentation recommends. Report where ChronoDB loses.
- Do not compare SQ8 with another engine's float32 without saying so.
- Count results that are wrong about time or tenant separately from recall. That count must be zero.
- Do not time anything while the machine is doing other work. Published numbers come from dedicated machines, not laptops.
- LongMemEval retrieval scores and answer-accuracy scores are different metrics. Never put them in one table.

## Repository

- Work in [chronodb-oss/chronodb](https://github.com/chronodb-oss/chronodb) and branch from its `main`. The Go module path is `github.com/chronodb-oss/chronodb`.
- `docs/paper` holds the published paper: PDF, Markdown and figures. Its build script and raw benchmark results are kept elsewhere and are not public yet, so do not edit the Markdown here without a matching PDF.
- `python3 docs/img/build.py` draws the logo and README images for light and dark pages. Edit the script, not the SVGs.
- Do not commit `datasets/`, `chronodb-data/`, `tmp/` or secrets.
- Commit, push and open pull requests only when asked.
- This repository is public. Keep account names, hosts, credentials and customer details out of it.
