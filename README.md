<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/wordmark-dark.svg">
    <img src="docs/img/wordmark-light.svg" alt="ChronoDB" width="320">
  </picture>
</h1>

<p align="center">
  Vector search, graph links, and valid time on a single edge.
</p>

<p align="center">
  <a href="https://github.com/chronodb-oss/chronodb/actions/workflows/ci.yml"><img src="https://github.com/chronodb-oss/chronodb/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white" alt="Go 1.26+"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache_2.0-blue.svg" alt="Apache 2.0"></a>
</p>

ChronoDB is a single-node database for facts that are semantic, connected, and time-bounded. Each fact is a **versioned vector edge**: an embedding, a source and a target, a payload, and the interval of time it was true. Search names the moment it cares about. Edges outside that window are skipped while the index is walked.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/hero-dark.svg">
    <img src="docs/img/hero-light.svg" alt="Facts about Ada change over the years. A search at October 2023 finds Acme, Lisbon and Ines. The same search now finds Globex, Oslo and Theo." width="880">
  </picture>
</p>

ChronoDB is pre-1.0 and runs as a single process. The gRPC API and storage format may still change. New versions are meant to open databases written by older ones, and breaking changes will be listed in the release notes.

## Use cases

ChronoDB fits when the thing you store is a fact with three parts at once: what it means, what it connects, and when it was true. A plain vector index answers "what is similar now." An edge here can answer "what was similar then," and a new version does not erase the old one.

**Agent memory.** A memory is an edge. The payload is the text, the vector is its embedding, and the endpoints are the user, session, or other memory it belongs to. Recall uses the same query at `valid_at = now` or at a timestamp from earlier in the conversation. When a fact changes, `SupersedeEdge` closes the edge and writes its successor. The old memory stays searchable for the window it was true.

**Documents that get revised.** Each chunk of a page is an edge with the embedding of that revision. A later edit is a new edge whose validity starts where the previous one ends. One query vector returns the 2023 article or the 2026 update, depending on `valid_at`.

**Relationships that expire.** "Device 14 is assigned to Ada" or "this service depends on that one" is an edge with a validity window, not a row you overwrite. Search can fuzzy-match the relationship by embedding. `Traverse` lists what a node was connected to at a chosen time, and what that led to. `chronicle graph` prints the adjacency that is valid now.

**A semantic hit, then its neighborhood.** Find the incident, ticket, or note closest to a query, then walk out from its source and target through edges that were valid at the same time. The vector search and the graph walk share one clock, so the neighborhood is the one that existed then, not the one that exists today.

One `Search` call can do both: set `expand_depth`. Tags (role, tenant, source system) restrict which facts the search may find.

## Quick start

Requires Go 1.26 or newer.

```bash
git clone https://github.com/chronodb-oss/chronodb.git
cd chronodb
go run ./cmd/chronod --db ./data
```

`chronod` listens on `127.0.0.1:50051`. Stop it with Ctrl-C. Shutdown flushes a vector snapshot to `data/hnsw.snap` and closes the store.

### With Docker, and a web UI

This starts ChronoDB together with [Meridian](https://github.com/chronodb-oss/meridian), a web UI for looking around in it. You only need the Compose file:

```bash
curl -O https://raw.githubusercontent.com/chronodb-oss/chronodb/main/compose.yaml
docker compose up --wait
```

Open http://localhost:3000/ui/. ChronoDB listens on `localhost:50051` for your own code. Both accept connections from your computer only. The data stays in a Docker volume after `docker compose down`; adding `--volumes` deletes it.

Set `CHRONODB_PASSWORD` to use a password, and `MERIDIAN_PORT` or `CHRONODB_PORT` if a port is taken. Meridian has no sign-in of its own: anyone who can open it can read the database.

To run only ChronoDB:

```bash
docker run --rm -p 127.0.0.1:50051:50051 -e CHRONODB_ALLOW_INSECURE=1 -v chronodb-data:/data chronodboss/chronodb:0.1
```

The images are [chronodboss/chronodb](https://hub.docker.com/r/chronodboss/chronodb) and [chronodboss/meridian](https://hub.docker.com/r/chronodboss/meridian), for Intel and ARM.

### Authentication

Set `CHRONODB_PASSWORD` to require a session token on every RPC except `Health` and `Login`:

```bash
export CHRONODB_PASSWORD='your-secret'
go run ./cmd/chronod --db ./data
```

Clients call `Login` with that password, then send the returned token as gRPC metadata `session-token` or `Authorization: Bearer <token>`.

Binding a non-loopback address (for example `0.0.0.0:50051` in Docker) **requires** `CHRONODB_PASSWORD`. For lab-only open access, pass `--allow-insecure` or set `CHRONODB_ALLOW_INSECURE=1`. Optional TLS: `-tls-cert` and `-tls-key`.

Existing data volumes created as root need `chown` to the `chronodb` user after upgrading the image.

To install the binaries without cloning:

```bash
go install github.com/chronodb-oss/chronodb/cmd/chronod@latest
go install github.com/chronodb-oss/chronodb/cmd/chronicle@latest
```

A health check from the repo, using the checked-in proto:

```bash
grpcurl -plaintext \
  -proto proto/chronodb/v1/chronodb.proto \
  127.0.0.1:50051 chronodb.v1.ChronoDBService/Health
```

### Write an edge, then search it

Vectors in one database share a dimension, fixed by the first insert, and are compared by cosine distance. `--vector-type` sets how a new database stores them:

| `--vector-type` | Stores | Choose it when |
| --- | --- | --- |
| `sq8` (default) | One byte per number | Memory and disk matter. Components should sit in **[-1, 1]**, the range L2-normalized embedding models already use; anything outside is clamped. |
| `float32` | The exact values, four bytes per number | Recall matters more, or vectors are not in that range. |

The database remembers its type, so later starts do not need the flag. The type cannot change once the database holds vectors: `chronod` refuses to start if you name the other one. To switch, load the original vectors into a new database.

```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	chronodbv1 "github.com/chronodb-oss/chronodb/gen/go/chronodb/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	conn, err := grpc.NewClient("127.0.0.1:50051", grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	client := chronodbv1.NewChronoDBServiceClient(conn)
	ctx := context.Background()
	now := time.Now().Unix()

	stream, err := client.Ingest(ctx)
	if err != nil {
		log.Fatal(err)
	}
	if err := stream.Send(&chronodbv1.IngestRequest{
		Edges: []*chronodbv1.Edge{{
			Vector:    []float32{0.9, 0.1, 0, 0},
			ValidFrom: now,
			Payload:   []byte("starship rolled out"),
			Relation:  "mentions",
			FromNode:  1,
			ToNode:    2,
			Tags:      []*chronodbv1.Tag{{Key: "team", Value: "infra"}},
		}},
	}); err != nil {
		log.Fatal(err)
	}
	ingested, err := stream.CloseAndRecv()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("ids", ingested.Ids)

	res, err := client.Search(ctx, &chronodbv1.SearchRequest{
		QueryVector: []float32{0.9, 0.1, 0, 0},
		K:           5,
		ValidAt:     now,
		Tags:        []*chronodbv1.Tag{{Key: "team", Value: "infra"}},
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, hit := range res.Results {
		fmt.Printf("id=%d distance=%.4f payload=%s\n", hit.Id, hit.Distance, hit.Payload)
	}
}
```

`valid_to = 0` on ingest means the edge is still open. Replace it with `SupersedeEdge`, which closes the old edge and opens the new one at the same timestamp in one atomic write, or end it without a successor with `CloseEdge`. The two edges share a boundary and never overlap. Search at the earlier time returns the old payload. Search after the boundary returns the new one.

## Example

[`examples/time-travel`](examples/time-travel/main.go) replaces a fact, then asks about it at different times. It needs no download and no embedding model. With `chronod` running as in the quick start, without a password, run this in a second terminal:

```bash
go run ./examples/time-travel
```

```text
Recorded: Ada works at Acme, from January 2022.
Replaced: Ada works at Globex, from April 2024.

Where does Ada work now?
  Globex

Where did Ada work in October 2023?
  Acme

Before we recorded the move, where did we think Ada works now?
  Acme
```

The second question sets `valid_at` to October 2023. The third keeps `valid_at` at now, and sets `as_of` to the commit time of the first write. Each run adds two edges with a tag of its own, so you can run it again on the same database.

## The record

A versioned vector edge is the only stored object.

| Field | What it holds |
| --- | --- |
| `id` | Monotonic edge id. Indexed ids fit in 32 bits. |
| `vector` | Embedding. Stored as int8 by default, or as float32 (see `--vector-type`). |
| `from_node`, `to_node`, `relation` | The graph edge. `relation` is a name such as `works_at`. A database holds up to 65,535 distinct names. |
| `valid_from`, `valid_to` | When the fact was true. Unix **seconds**. Half-open interval `[valid_from, valid_to)`. |
| `commit_t` | When ChronoDB recorded it. Unix **nanoseconds**. The server assigns it. `as_of` reads filter on this clock. |
| `payload` | Opaque bytes. Returned with search hits. |
| `tags` | Key and value pairs for exact filtering. A search returns only edges that carry every tag it asks for. A key must not be empty or contain `:`. |

Valid time is when the fact held in the world. Commit time is when the row was written. Search filters on valid time, and on commit time when you pass `as_of`. Closing an edge writes a new version of that same id with `valid_to` set. The successor is a new edge, opened at the same timestamp, so the two windows meet and do not overlap.

### What did we know, and when?

Nothing is overwritten. When an edge is closed, re-ingested, or retracted, its earlier version stays in the store. The two clocks then answer different questions:

| Query | Answers |
| --- | --- |
| `valid_at = T` | What was true at T, according to everything known today. |
| `valid_at = T, as_of = S` | What we believed at S about T, before any later correction. |

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/two-clocks-dark.svg">
    <img src="docs/img/two-clocks-light.svg" alt="In April we record that Ada moved from Acme to Globex in March. Asked about mid March, the database answers Globex today, and Acme as of late February." width="820">
  </picture>
</p>

`as_of` is Unix nanoseconds on `Search`, `GetEdge`, `ListEdges` and `Traverse`; 0 means the latest state. The state at a given `as_of` never changes, even while writes are running. (Search is still approximate: the index may rank a near-tie differently once it has grown.) A time in the future is rejected, because its answer could still change. `GetHistory` lists every version of an id.

`Delete` is the exception: by default it erases an edge and its history, so `as_of` no longer finds it. Pass `keep_history = true` to withdraw the edge from current results and keep its past.

Databases from earlier releases open as they are. Those releases did not keep old versions, so history starts with the first write after the upgrade.

They also stored a relation as a number: a small number as itself, any other name as a 16-bit hash. The name was not kept, so such an edge returns the number until an edge with the same name is written. Filtering by the name finds it either way. If two old names shared a hash, their old edges cannot be told apart, and go to whichever name is written first. New names never share a number.

In gRPC, `valid_at = 0` means now for `Search` and `Traverse`, and "do not check the date" for `GetEdge` and `ListEdges`. Inside the process, `ValidAt: -1` skips the time check, and `ValidAt: 0` means the Unix epoch.

## How a query runs

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/img/architecture-dark.svg">
    <img src="docs/img/architecture-light.svg" alt="Architecture: chronod and the in-process engine share one executor. A query filters by tags, finds vectors by graph walk or scan, loads rows and optionally walks the graph, at the same valid_at and as_of. The indexes in memory are rebuilt or corrected from BadgerDB, which chronicle reads directly." width="880">
  </picture>
</p>

`chronod` is the server. The same executor is what in-process callers use. `chronicle` opens the store directly when you want to read a key or an adjacency list.

A fused search does four things, in order:

1. Intersect Roaring bitmaps when the query includes tags.
2. Find the nearest vectors that pass the validity window, the bitmap, and `as_of`. When many rows pass, this is a walk of an in-memory HNSW graph that skips the others on the way. When few pass, it compares the query with each of them, which is faster there and exact. The engine estimates both costs per query and picks the cheaper.
3. Load the surviving edge rows from Badger.
4. With `expand_depth`, walk the property graph breadth first from the source and target of every hit, up to 3 hops, at the same `valid_at` and `as_of`.

Revisions of one fact usually have nearly the same embedding. The index keeps such near-duplicates together on one graph node, so a long revision chain does not crowd other facts out of a search.

The default HNSW settings are SQ8, cosine, `M=16`, `efConstruction=200`, `efSearch=64`. `chronod --vector-type float32` stores and searches exact vectors instead. L2 distance and the other settings can be changed when the engine is opened in-process.

On close, the HNSW graph is written to `hnsw.snap` next to the Badger directory. The next open loads that snapshot and corrects it against the edge rows, so a crash or an old snapshot cannot bring back a closed or deleted edge. If the snapshot is unreadable, or was written by a version with an older format, startup rebuilds the index from the edge rows. Attribute bitmaps are always rebuilt from them.

Badger key families:

| Prefix | Contents |
| --- | --- |
| `e:` | Current version of each edge |
| `v:` | Earlier versions. A close stores only the changed header, not a second copy of the vector and payload. |
| `g:` `r:` | Forward and reverse adjacency |
| `G:` `R:` | Adjacency that only earlier versions had, for `as_of` graph reads |
| `t:` `c:` | Valid time and commit time |
| `a:` `k:` `n:` | Dictionaries of tags, tag keys and relation names |
| `m:` | Settings of the whole database, such as its vector type |

## gRPC

The contract is [`proto/chronodb/v1/chronodb.proto`](proto/chronodb/v1/chronodb.proto). Generated Go stubs live at `github.com/chronodb-oss/chronodb/gen/go/chronodb/v1`.

| RPC | Use it to |
| --- | --- |
| `Ingest` | Stream batches of edges. Client streaming. |
| `Search` | k nearest neighbors at a `valid_at`, optionally `as_of` an earlier commit time. |
| `GetEdge` `ListEdges` | Read one edge, or a page of them. |
| `CloseEdge` | End a validity window. |
| `SupersedeEdge` | Close an edge and open its successor in one atomic write. |
| `Delete` | Erase edges and their history, or retract them with `keep_history`. |
| `GetHistory` | Every version of an id, oldest commit first. |
| `Traverse` | Walk the property graph from given nodes, up to 10 hops. Filters by relation and direction, and takes `valid_at` and `as_of`. Returns at most 10,000 edges or about 3 MiB, and says so when it stopped early. |
| `GetNeighbors` | Neighborhood in the HNSW index, out to a depth. This is the vector graph, separate from the property-graph BFS. |
| `GetStats` `Health` | Node counts, disk usage, uptime. |
| `ExportSnapshot` `RestoreSnapshot` | Copy the vector snapshot out and back. |

`Ingest` and `Search` messages are capped at 8 MiB.

## In-process

`internal/engine` is usable from this module. Programs outside the module talk to `chronod`.

```go
// engine "github.com/chronodb-oss/chronodb/internal/engine"
// core   "github.com/chronodb-oss/chronodb/internal/core"
// vector "github.com/chronodb-oss/chronodb/internal/index/vector"

db, err := engine.Open(dir)
if err != nil {
	log.Fatal(err)
}
defer db.Close()

id := db.NextEdgeID()
err = db.Executor().AddEdge(&core.Edge{
	ID:        id,
	Source:    1,
	Target:    2,
	Vector:    vector.QuantizeSQ8([]float32{0.9, 0.1, 0, 0}), // float32 databases use VectorFloat
	CommitT:   core.NowCommitTime(),
	ValidFrom: core.NowValidTime(),
	ValidTo:   core.CurrentValidTo,
	Payload:   []byte("starship rolled out"),
})

res, err := db.Executor().ExecuteSearch([]float32{0.9, 0.1, 0, 0}, engine.QueryOptions{
	K:       10,
	ValidAt: time.Now().Unix(),
})
```

`pkg/memory` is a thin helper for that path: an `Embedder` turns text into a vector, `Store` writes an edge, `Recall` searches. Tests use `MockEmbedder`, which is deterministic and keyword-aware. Bring your own embedder for real models.

## chronicle

`chronicle` reads a data directory without starting the server.

```bash
go run ./cmd/chronicle --db ./data inspect 1
go run ./cmd/chronicle --db ./data keys -limit 20 e:
go run ./cmd/chronicle --db ./data graph 42
```

`inspect` prints one edge, including its validity window and payload. `keys` lists a prefix. `graph` prints the adjacency list of a node.

## Benchmark

All numbers here were measured in December 2026 on an AWS c7i.4xlarge (Intel Xeon Platinum 8488C, 16 hardware threads), with `efConstruction=200`.

### Facts that keep changing

One million rows in every run, as more and more revisions of fewer facts. Each search asks for the 10 facts nearest to a query as they are now. SIFT vectors with 128 dimensions, cosine, `efSearch=64`, in-process, one query at a time.

| Revisions per fact | SQ8 recall@10 | p50 | float32 recall@10 | p50 | float32 recall@10 when filtering afterwards |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 0.901 | 0.34 ms | 0.961 | 0.49 ms |  |
| 5 | 0.932 | 0.77 ms | 0.994 | 0.89 ms | 0.974 |
| 20 | 0.940 | 2.76 ms | 1.000 | 2.53 ms | 0.199 |
| 50 | 0.940 | 4.18 ms | 1.000 | 3.62 ms | 0.017 |

The last column fetches 100 rows from the same index with no time filter and drops the outdated ones, as an application has to do when its vector store does not know about time. Searching the past with `as_of` took 1.1, 1.9 and 4.1 ms at 5, 20 and 50 revisions with float32. No search returned a fact from the wrong time or tenant.

Compared with other engines on identical vectors:

- **[hnswlib](https://github.com/nmslib/hnswlib)** is 1.5 to 2.9 times faster for current facts at equal recall (at least 0.99), and also faster for searches of the past. With `ef_search` 64 for both, ChronoDB is faster at 50 revisions, but hnswlib does not need so wide a search there. ChronoDB is faster for one tenant once facts have been revised. An hnswlib index that holds only current facts, and so no history, answers in 0.04 to 0.15 ms.
- **[Qdrant](https://qdrant.tech)** is 1.4 to 3 times faster for one tenant, and 3.6 times faster for current facts at 50 revisions. At equal recall it leads for every query at 20 and 50 revisions. ChronoDB leads for the past at 5 revisions, where Qdrant reached a recall of 0.99 only by exact search (28 ms against 2 ms). Its recall depends more on its settings and on the number of revisions. Its int8 mode re-ranks with the original vectors and finds more than ChronoDB's SQ8.

[bench/revisions](bench/revisions/README.md) has the tables and explains the setup. `make bench-revisions` runs a small version.

### SIFT1M

[SIFT1M](http://corpus-texmex.irisa.fr/) with float32 vectors: 1,000,000 vectors, 128 dimensions, 10,000 queries, L2, in-process, one query at a time. This is the float32 index, not the default SQ8 server.

| efSearch | Recall@10 | p50 | p99 | QPS |
| ---: | ---: | ---: | ---: | ---: |
| 64 | 0.965 | 0.37 ms | 0.48 ms | 2,810 |
| 128 | 0.990 | 0.65 ms | 0.84 ms | 1,593 |
| 256 | 0.997 | 1.17 ms | 1.53 ms | 894 |
| 512 | 0.999 | 2.07 ms | 2.79 ms | 502 |

Loading took 13 minutes (1,265 edges/s, stored and indexed, without syncing each write). Reopening from the snapshot takes 5 seconds.

Reproduce it when `datasets/sift` is present (see [bench/sift/README.md](bench/sift/README.md)):

```bash
go run ./bench/sift -data ./datasets/sift -float -ef-construction 200
```

## Paper

*ChronoDB: A Unified Engine for Temporal Graph–Vector Retrieval* describes the design and the measurements in full, including the cases where other engines are faster. It is a preprint and has not been peer reviewed. Read the [PDF](docs/paper/chronodb.pdf) or the [Markdown](docs/paper/chronodb.md).

## Development

```bash
make build             # go build ./...
make test              # go test ./...
make lint              # golangci-lint run ./...
make bench-revisions   # search quality while facts keep changing
make proto             # regenerate Go and Python stubs from the proto
make proto-check       # fail if the checked-in stubs are out of date
make verify-pr         # production gates (PR tier)
```

CI runs `go test -race`, `./verify/run.sh pr`, golangci-lint, and govulncheck on pushes and pull requests to `main`.

## License

Apache 2.0. See [LICENSE](LICENSE).
