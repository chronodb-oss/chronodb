# ChronoDB: A Unified Engine for Temporal Graph–Vector Retrieval

**Kranthi Davuluri**

*Technical Report, version 1, December 22, 2026. Preprint, not peer reviewed.*

## Abstract

Agents and knowledge applications retrieve facts by embedding similarity, but facts change: they become true, stop being true, and are corrected. We present ChronoDB, a single-node storage engine whose only record is a *versioned vector edge*: an embedding, two graph endpoints, tags, a payload and two time axes, one for when a fact was true and one for when the database learned it. Its in-memory index groups near-identical revisions on one node of an HNSW graph, applies time and tag filters during the search, and chooses for each query between a graph walk and a scan. We hold one million SIFT vectors constant while the number of revisions per fact grows from 1 to 50. No measured query returned a fact from the wrong time or tenant, and with float32 vectors recall@10 for current facts stays between 0.961 and 1.000, whereas filtering ten times as many results afterwards reaches 0.017 at 50 revisions. This costs speed. Median latency for current facts rises from 0.49 ms to 3.62 ms, and at a recall of at least 0.99 hnswlib answers the same queries 1.5 to 2.9 times faster. ChronoDB is ahead of hnswlib for tenant filters once facts have been revised, and of Qdrant for past facts at 5 revisions, where Qdrant reached that recall only by exact search. Qdrant is faster for tenant filters throughout, and for every query at 20 and 50 revisions. We release the raw measurements.

**Index Terms**—agent memory, bitemporal databases, filtered nearest neighbor search, HNSW, vector databases.

## I. Introduction

An assistant that remembers its users, a support tool over changing documents and a graph of operational knowledge all ask versions of one question: *what was true, related and similar at time t?* The usual answer combines a vector index, a graph or relational store, and date filters in application code. The application must then keep the stores consistent through updates and crashes.

It must also cope with a less obvious problem. Revisions of a fact have similar embeddings, so an index that keeps history fills the neighborhood of a query with outdated versions. Fetching more results and filtering them afterwards works for a few revisions and then fails: in our experiments its recall falls from 0.974 at 5 revisions to 0.017 at 50 (Section VII-B). Deleting old versions avoids the problem, but gives up every question about the past.

ChronoDB keeps the history and filters during the search. This report describes its design and measures what the design costs. Its contributions are:

1. **A data model** in which one record carries meaning, links and two kinds of time, with one transactional write path (Sections III and IV).
2. **An index for revised facts** that groups near-duplicate revisions on one graph node and keeps superseded versions in a side table (Section V).
3. **A cost model** that picks a graph walk or a scan for each query, with an ablation that shows where it helps and where it hurts (Sections V-C and VII-C).
4. **An evaluation under revision** against hnswlib and Qdrant on identical vectors, at equal beam width and at equal recall, including the cases ChronoDB loses (Section VII).

We do not claim a new nearest neighbor algorithm. ChronoDB combines known techniques, and what we study is how they behave together when facts are revised.

**Scope.** ChronoDB runs on one node and its index must fit in memory. Replication, distribution and indexes on disk are out of scope. Section VII evaluates vector search under time and tag filters. Graph traversal is described but not evaluated.

## II. Related Work

**Nearest neighbor search with filters.** ChronoDB's index follows the hierarchical navigable small world (HNSW) graph [1], whose reference implementation is hnswlib [2]. Filtered-DiskANN [3] builds labels into the graph. ACORN [4] searches a graph that is agnostic to the predicate and looks past neighbors that fail it. Engels et al. [5] study filters on a range of an ordered attribute, such as a timestamp. Qdrant [6] combines HNSW with payload indexes and offers ACORN as a search option.

**Vectors with time.** Wang et al. [7] define nearest neighbor search among the vectors valid at a timestamp and build a graph for it. TiGER [8] keeps one versioned graph for searches over arbitrary time ranges, and URNG [9] supports several interval predicates with one graph. These works contribute indexes. ChronoDB is a storage engine around a simpler index, and adds a second time axis, durable transactions, tags and links. We have not compared with them experimentally, and their indexes may well be faster for the queries they support.

**Temporal databases.** Valid time and transaction time are long established in relational systems [10] and part of SQL:2011 [11]. ChronoDB applies the same model to vectors and calls the second axis commit time.

**Graphs, vectors and agent memory.** TigerVector [12] adds vector search to a distributed graph database. Zep [13] builds a temporal knowledge graph for agent memory. LongMemEval [14] tests the long-term memory of chat assistants, and we use its retrieval task in Section VII-F.

## III. Data Model

### A. Versioned Vector Edges

An *edge* is a tuple *e* = (*id*, *v*, *s*, *r*, *o*, *A*, *p*, [*b*, *d*), *c*): an identifier, an embedding *v*, a source *s*, relation *r* and target *o*, a set of tags *A*, an opaque payload *p*, a half-open interval of valid time, and a commit time *c*. An edge that is still true has no end *d*.

The two time axes are independent:

- **Valid time** is when the fact was true in the world. The caller sets it, in seconds.
- **Commit time** is when the database recorded it. The database sets it, in nanoseconds, and it strictly orders all writes.

A correction recorded today can concern last year. Asking what was known yesterday still returns the uncorrected state.

![Fig. 1](figures/fig1-two-clocks.svg)

*Fig. 1. One change on both time axes. In April the database learns that Ada moved from Acme to Globex in March. Query 1 asks where she works in mid-March, using what is known now. Query 2 asks the same, using what was known then.*

### B. Queries

Let *D*(*S*) be the database as of commit time *S*: for each identifier, the version with the greatest *c* ≤ *S*, unless it was retracted. A search for vector *q* takes *k*, a valid time *t*, a commit time *S* (by default the latest) and a set of tags *Q*. The facts it may return are

*R*(*t*, *S*, *Q*) = { *e* ∈ *D*(*S*) : *b* ≤ *t* < *d* and *Q* ⊆ *A* },

and the answer is the *k* members of *R* nearest to *q*. The search is approximate in one direction only: it may miss a near member of *R*, but it never returns an edge outside *R*. A search can also expand each hit through the graph by up to three hops under the same *t* and *S*, and a separate operation walks the graph from a given node.

### C. Changing a Fact

*Supersede* ends an edge and starts its successor at the same instant, in one transaction. *Close* ends an edge without a successor. *Retract* removes an edge from the latest state and keeps its history. *Delete* erases an edge together with its history.

## IV. Storage

**Layout.** BadgerDB [15], a log-structured key-value store, is the only source of truth. It holds the current version of each edge, adjacency in both directions, orderings by valid time and by commit time, superseded versions by edge and commit time, and dictionaries for tags and relation names (Appendix A). The vector index and the tag bitmaps, which use Roaring [16], live in memory and can be rebuilt from the store.

**Writes.** One writer at a time validates an edge, stamps its commit time, persists every affected key in one transaction, and only then updates the in-memory indexes. The server syncs each write to disk. Serializing writers makes commit time a total order, so the state as of a given commit time is final. It also limits write throughput.

**Restart.** A clean shutdown saves the vector index as a snapshot. On opening, the engine loads the snapshot and corrects it against the stored edges. A missing or outdated snapshot costs time and does not change which facts are valid.

**Correctness tests.** A randomized test applies upserts, closes, supersedes, retractions, deletions, reopens and simulated crashes to a small database and to a direct in-memory model of Section III, and requires identical answers from every read path at the present and at earlier commit times. These tests supplement the counts of wrong results in Section VII. They are not a proof.

## V. Index and Query Execution

### A. Vectors

A database stores either float32 vectors or, by default, SQ8 vectors of one byte per component. SQ8 expects components in [−1, 1], the range of normalized embeddings. Results are not re-ranked with exact vectors, which limits the recall SQ8 can reach (Section VII-B).

### B. A Graph for Revised Facts

In a plain HNSW graph, the revisions of one fact fill each other's neighbor lists. ChronoDB changes three things.

**Groups.** Let *n* be the node nearest to a new vector *v*, and let *m* be the nearest of *n*'s graph neighbors. The vector joins *n* as a group member without links of its own if

*dist*(*v*, *n*) < ¼ · *dist*(*n*, *m*).

The threshold adapts to local density, so no absolute distance has to be tuned. A search that reaches *n* compares the query with those members of the group that pass the filter. A group holds at most 1,024 members.

**Past versions.** Closing an edge changes its validity and not its vector. The superseded version therefore shares the current vector and costs one small record in a side table, which `as_of` searches consult.

**Lazy deletion.** A deleted node remains navigable until a sweep, spread over later writes, has rerouted the links that point at it.

### C. Walk or Scan

A graph walk passes through nodes that fail the filter but does not count them towards its beam. The fewer nodes pass, the longer it runs. A scan compares the query with every row that passes. It is exact, and gets cheaper as fewer rows pass. The engine estimates both for each query:

```
SEARCH(q, k, filter)
  sample 512 slots; estimate
    f = fraction of graph nodes with a passing row
    m = number of passing rows
  C = rows the scan has to check
  walk = (max(ef, k) / f) * 17 * c_walk
  scan = C * c_check + m * c_dist
  if walk < scan:
    run a filtered beam search on the graph
    if it found k rows and cost at most 1.2 * scan:
      return them
  return the k nearest rows that pass, by scanning
```

For *D* dimensions, *c*<sub>dist</sub> = 11 + 0.6*D*. A walk reads vectors from scattered memory, so *c*<sub>walk</sub> = *c*<sub>dist</sub> + 150. A check costs *c*<sub>check</sub> = 3, plus 250 for the share of rows that must be looked up by key, as with tag filters and with rows whose past version decides an `as_of` query. The factor 17 is the number of distances computed per expanded node. Units are roughly nanoseconds, but only ratios matter. We fitted the constants to 140 timed cases of both routes, with SQ8 and float32 vectors, 128 to 768 dimensions and 1 to 50 revisions.

Both routes apply the same filter. A wrong estimate can make a query slower or change its recall, but cannot make it return a fact from the wrong time.

### D. Concurrency

Searches share a read lock on the index, and writes take it exclusively.

## VI. Security and Operation

The server binds to loopback without a password. It refuses any other address unless a password is set or insecure mode is requested explicitly. Clients log in for a session token, and TLS is optional. Message size, buffered ingest, result count and traversal depth are capped. This is a baseline and not fine-grained access control. In particular, tags are filters and not a security boundary between tenants.

## VII. Evaluation

We ask four questions. Does recall survive revision, and at what latency (B)? Does the cost model choose well (C)? How does ChronoDB compare with an in-process library (D) and with a server (E)? Does the index lose quality on real chat data (F)?

### A. Method

**Setup.** All measurements ran on AWS EC2 c7i.4xlarge machines (Intel Xeon Platinum 8488C, 16 hardware threads, 32 GB of memory, gp3 volumes) with Go 1.26.12, hnswlib 0.8.0 compiled with `-O3 -march=native`, and Qdrant 1.20.4. Every graph uses *M* = 16 and `efConstruction` = 200. The beam width `efSearch` (*ef*) is 64 unless stated. ChronoDB's distance functions are plain Go, and those of hnswlib use SIMD instructions.

**Workload.** Every run stores one million rows made from SIFT1M [17] (128 dimensions, scaled to unit length, cosine distance). What varies is the number of revisions per fact, 1, 5, 20 or 50, and therefore the number of facts, from 1,000,000 down to 20,000. Facts are revised in a new random order each round, and each revision moves the vector by about 0.05 in a random direction. Each of 1,000 queries asks for the 10 nearest facts now, now within one of 100 tenants, or at a moment halfway through the revisions.

**Metrics.** Recall@10 is measured against an exact float32 scan of the facts valid at the time asked about. A result is *wrong* if it was not valid then or belongs to another tenant. Latency is for one query at a time over three passes after a warm-up. Throughput uses 16 concurrent clients in-process. A separate program recomputed the right answers before it measured hnswlib, Qdrant and the ChronoDB server.

**Rounds.** We measured on 2026-12-16, refitted the cost constants, and repeated the affected measurements on 2026-12-22. Tables I, II and III use the second round. Table IV and Fig. 3 use the first, in which every engine ran at five beam widths. Tables V and VI use the first for 1, 5 and 20 revisions and the second for 50. The random movements at 20 and 50 revisions differ between rounds, so numbers should be compared within a column, where all engines received identical vectors. Where a query was measured more than once, we give the median of the medians.

**Validity of results.** Across all 914 archived measurements of the revision workload, covering every engine, no result was wrong. In the second round, no ChronoDB search that filtered during the search returned fewer than 10 facts.

### B. Search as Facts Are Revised

Table I gives recall and latency for each kind of query, and Fig. 2 shows the trend for current facts.

**TABLE I**  
*ChronoDB in-process, one million rows, results loaded from the store. Recall@10 / median latency in ms.*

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

![Fig. 2](figures/fig2-revisions.svg)

*Fig. 2. Current facts as revisions accumulate, ef = 64. (a) Recall of filtering during the search and of fetching ten times as many rows and filtering afterwards. (b) Median latency of each route with float32 vectors, and of the route the engine chooses. Logarithmic scale.*

**Recall survives revision when the filter is part of the search.** With float32 vectors, recall for current facts rises from 0.961 to 1.000, probably because fewer distinct facts compete, and at 50 revisions because the engine scans. The baseline fetches 100 rows from the same index without a time filter and drops the outdated ones. It is adequate at 5 revisions and useless at 50, where on average fewer than one of 10 right answers remains.

**Latency does not survive as well.** The median for current facts grows from 0.49 ms to 3.62 ms, although only one row in 50 is then current. Past and present share one index, and the present pays for the past.

**SQ8 has a ceiling.** Its recall for current facts stays between 0.901 and 0.940, since rounding error is never corrected by exact vectors.

On disk, one million rows took 1.16 to 1.51 GB with float32 and 0.51 to 0.66 GB with SQ8, including the snapshot. We did not measure memory use systematically. Appendix B gives tail latencies and throughput, and results on unmodified SIFT1M.

### C. Does the Cost Model Choose Well?

The constants first shipped with the engine ignored dimensions, overpriced filter checks and assumed too few distances per step. On the same loaded index we alternated the old and the new constants and forced each route by itself.

**TABLE II**  
*Cost model at 50 revisions. Median latency in ms / queries per second with 16 clients. Ranges span repetitions.*

| Query | Vectors | Old constants | New constants | Always walk | Always scan |
|---|---|---:|---:|---:|---:|
| Now | float32 | 6.81–7.59 / 1,568–1,691 | 3.41–3.83 / 2,163–2,370 | 7.31–7.45 / 1,653–1,685 | 3.53–3.72 / 2,087–2,326 |
| Now | SQ8 | 8.12–8.36 / 1,566–1,659 | 4.16–4.21 / 1,850–1,875 | 7.90 / 1,639 | 6.86 / 1,752 |
| Now, one tenant | float32 | 0.89–1.94 / 6,252–11,480 | 1.30–1.95 / 6,007–10,968 | 131.53–135.60 / 76–89 | 1.29–1.93 / 6,258–9,225 |
| Now, one tenant | SQ8 | 0.81–0.83 / 12,288–12,519 | 0.80–0.81 / 12,412–12,602 | 136.67 / 89 | 0.81 / 12,039 |
| Past, `valid_at` | float32 | 3.42–4.93 / 3,020–3,442 | 3.48–6.23 / 2,050–2,386 | 3.82–4.08 / 3,241–3,417 | 3.52–3.62 / 2,259–2,372 |
| Past, `valid_at` | SQ8 | 3.24–4.34 / 3,551–3,630 | 3.96–4.00 / 1,800–2,060 | 3.26 / 3,639 | 3.92 / 2,065 |
| Past, `valid_at` and `as_of` | float32 | 3.70–5.05 / 2,870–3,191 | 3.69–4.32 / 2,833–3,270 | 3.76–4.11 / 3,014–3,230 | 14.03–20.31 / 1,129–1,254 |
| Past, `valid_at` and `as_of` | SQ8 | 3.64–4.16 / 3,064–3,295 | 3.59–4.23 / 2,874–3,182 | 4.07 / 3,192 | 9.65 / 773 |

For current facts the old constants walk where a scan is cheaper. The new ones scan: median latency falls by about half, and throughput rises by 36% with float32 and 16% with SQ8. Recall changes by at most 0.0003. At 1, 5 and 20 revisions we saw no clear difference (Table A-III shows 20). Timings vary: with SQ8 the forced scan took 6.86 ms, although the new constants, which should choose the same scan, took about 4.2 ms.

**The new constants also do harm.** For the past with `valid_at`, both routes take about as long for a single client, and the new constants choose the scan. With 16 clients, throughput falls by 32% with float32 and 46% with SQ8. A scan reads far more memory, so concurrent scans probably compete for bandwidth. The model prices one query in isolation and cannot see this.

### D. Comparison With an In-Process Library

In hnswlib every revision is an element, and a C++ filter checks validity and tenant during the search. It stores nothing on disk. For current facts we compare it with ChronoDB's index before rows are loaded. ChronoDB's figures for tenants and for the past include loading the rows, which hnswlib does not do.

**TABLE III**  
*In-process engines at equal beam width, float32, ef = 64. Recall@10 / median latency in ms.*

| Query | Engine | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | ChronoDB index | 0.961 / 0.41 | 0.994 / 0.78 | 0.9999 / 2.38 | 1.000 / 3.60 |
| Now | hnswlib | 0.954 / 0.14 | 0.998 / 0.43 | 0.9999 / 1.63 | 1.000 / 5.59 |
| Now | hnswlib, current facts only | – | 0.982 / 0.07 | 0.991 / 0.04 | 0.993 / 0.04 |
| Now, one tenant | ChronoDB | 1.000 / 5.36 | 1.000 / 2.67 | 1.000 / 1.19 | 1.000 / 1.60 |
| Now, one tenant | hnswlib | 1.000 / 6.92 | 1.000 / 23.96 | 1.000 / 74.98 | 1.000 / 149.78 |
| Past, `valid_at` | ChronoDB | – | 0.991 / 0.93 | 0.999 / 1.64 | 1.000 / 4.06 |
| Past, `valid_at` | hnswlib | – | 0.997 / 0.40 | 0.9999 / 1.07 | 1.000 / 2.63 |

At equal beam width ChronoDB appears to overtake hnswlib at 50 revisions. That comparison is misleading. With ef = 16 hnswlib already reaches a recall of 0.999 there, in 2.02 ms. A beam wider than needed slows hnswlib's walk, but not the scan that ChronoDB chooses. Table IV therefore compares the engines at equal quality.

**TABLE IV**  
*In-process engines at equal quality: the lowest median latency in ms with recall@10 of at least 0.99, over ef = 16, 32, 64, 128 and 256. The recall reached is in parentheses. First round, with the old cost constants.*

| Query | Engine | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | ChronoDB index | 1.23 (0.997) | 0.85 (0.994) | 1.48 (0.998) | 2.98 (0.993) |
| Now | hnswlib | 0.51 (0.997) | 0.43 (0.998) | 0.51 (0.993) | 2.03 (0.999) |
| Now | hnswlib, current facts only | – | 0.15 (0.997) | 0.05 (0.993) | 0.04 (0.994) |
| Now, one tenant | ChronoDB | 4.55 (1.000) | 2.42 (1.000) | 1.80 (1.000) | 1.56 (1.000) |
| Now, one tenant | hnswlib | 2.19 (0.996) | 6.87 (0.9998) | 23.79 (1.000) | 58.47 (0.9999) |
| Past, `valid_at` | ChronoDB | – | 0.84 (0.990) | 1.10 (0.994) | 1.33 (0.992) |
| Past, `valid_at` | hnswlib | – | 0.41 (0.997) | 0.58 (0.998) | 0.83 (0.997) |

![Fig. 3](figures/fig3-recall-latency.svg)

*Fig. 3. Recall against median latency for current facts, float32, for ef from 16 to 256. Lower and further right is better. Recall is on a logarithmic scale towards 1, and values above 0.9999 are drawn at 0.9999. ChronoDB uses the old cost constants. With the new ones it took 3.60 ms at a recall of 1.000 at 50 revisions and ef = 64 (Table III).*

**Current and past facts.** At equal quality hnswlib is faster at every number of revisions, by 1.5 to 2.9 times for current facts and 1.6 to 2.0 times for the past. SIMD distance functions and the absence of a storage engine explain part of the gap. We have not separated the causes.

**Tenants.** hnswlib steps through the graph past every other tenant, so it slows down as facts gain revisions. ChronoDB scans the tenant's rows. hnswlib is faster at 1 revision, and ChronoDB is 2.8 times faster at 5 revisions and 37 times at 50.

**The price of history.** A second hnswlib index that holds only current facts answers in 0.04 to 0.15 ms at this quality. An application that never asks about the past should not keep it in the same index. For ChronoDB this is the clearest opportunity for improvement (Section IX).

### E. Comparison With a Server

Qdrant and ChronoDB both ran in Docker and answered gRPC requests from the same Python client, returning payloads. In Qdrant each revision is a point with `valid_from`, `valid_to` and `tenant`, all with payload indexes created before loading. We set `default_segment_number` to 1, and it reported two segments. We measured it with and without ACORN, its option for strict filters. ChronoDB's server fixes ef at 64.

**TABLE V**  
*Servers at equal beam width, float32, ef = 64. Recall@10 / median latency in ms.*

| Query | Engine | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | ChronoDB | 0.961 / 1.36 | 0.994 / 2.02 | 1.000 / 3.66 | 1.000 / 4.45 |
| Now | Qdrant | 0.961 / 1.57 | 0.983 / 1.68 | 0.877 / 1.21 | 0.996 / 1.23 |
| Now | Qdrant, ACORN | 0.964 / 1.39 | 0.982 / 2.18 | 0.998 / 2.93 | 0.991 / 2.09 |
| Now, one tenant | ChronoDB | 1.000 / 6.88 | 1.000 / 3.85 | 1.000 / 2.86 | 1.000 / 2.06 |
| Now, one tenant | Qdrant | 1.000 / 2.26 | 1.000 / 1.68 | 1.000 / 1.43 | 1.000 / 1.43 |
| Now, one tenant | Qdrant, ACORN | 1.000 / 2.44 | 1.000 / 1.67 | 1.000 / 1.49 | 1.000 / 1.48 |
| Past, `valid_at` | ChronoDB | – | 0.991 / 2.03 | 0.9995 / 2.83 | 1.000 / 4.45 |
| Past, `valid_at` | Qdrant | – | 0.087 / 1.11 | 0.978 / 1.34 | 0.962 / 1.33 |
| Past, `valid_at` | Qdrant, ACORN | – | 0.836 / 2.24 | 0.999 / 3.62 | 0.9999 / 3.82 |

**TABLE VI**  
*Servers at equal quality: the lowest median latency in ms with recall@10 of at least 0.99, over all measured settings of Qdrant, including exact search. ChronoDB has one setting. The recall reached is in parentheses.*

| Query | Engine | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | ChronoDB | not reached | 2.02 (0.994) | 3.66 (1.000) | 4.45 (1.000) |
| Now | Qdrant | 1.91 (0.991), ACORN, ef 128 | 1.99 (0.996), ef 128 | 2.93 (0.998), ACORN, ef 64 | 1.23 (0.996), ef 64 |
| Now, one tenant | ChronoDB | 6.88 (1.000) | 3.85 (1.000) | 2.86 (1.000) | 2.06 (1.000) |
| Now, one tenant | Qdrant | 2.14 (1.000), ef 128 | 1.52 (1.000), ef 256 | 1.29 (1.000), ef 32 | 1.17 (1.000), exact |
| Past, `valid_at` | ChronoDB | – | 2.03 (0.991) | 2.83 (0.9995) | 4.45 (1.000) |
| Past, `valid_at` | Qdrant | – | 28.35 (1.000), ACORN, exact | 1.52 (0.995), ef 128 | 3.82 (0.9999), ACORN, ef 64 |

**Where Qdrant is ahead.** It is 1.4 to 3.0 times faster for one tenant, and 3.6 times faster for current facts at 50 revisions. At 1 revision it reaches a recall of 0.99 with a wider beam, which ChronoDB's server does not expose. At equal quality (Table VI) it leads for every query at 20 and 50 revisions.

**Where ChronoDB is ahead.** Its recall is steady without tuning. Without ACORN, Qdrant at ef = 64 finds 88% of the current facts at 20 revisions and 9% of the past ones at 5. ACORN repairs most of this, but the past at 5 revisions stays at 0.836 with ef = 64 and at 0.965 with ef = 256. Among the settings we measured, Qdrant reaches 0.99 there only by exact search, which takes 28.3 ms against ChronoDB's 2.0 ms. We do not know how much of this is specific to these vectors: Qdrant also chooses between routes, and at 50 revisions its unassisted recall for the past was 1.000 in the first round and 0.962 in the second.

**One byte per component.** ChronoDB's SQ8 server reaches a recall of 0.901 to 0.941 for current facts. Qdrant's int8 mode fetches twice as many candidates, re-ranks them with the original vectors, and reaches 0.954 to 0.996 without ACORN, in 1.2 to 1.6 ms (Table A-IV). Re-ranking is what ChronoDB lacks.

**Loading** is not comparable here. At 5 revisions ChronoDB's float32 server took 44 minutes, because one client superseded facts one by one and every write was synced. Qdrant received batches of 500, and we did not verify what it guarantees on power loss. In-process and without syncing, ChronoDB performed 1,368 to 2,173 supersedes per second with float32 vectors.

### F. Retrieval From Chat Memory

LongMemEval-S [14] asks questions about long chat histories. We stored the 246,738 turns of its cleaned release as facts, with `bge-small-en-v1.5` embeddings [18], SQ8 vectors and one tag per question, and searched for the sessions that hold the evidence. As in the benchmark, the 30 questions without an answer are left out.

**TABLE VII**  
*Session retrieval on 470 questions.*

| Search | any@5 | all@5 | all@10 | NDCG@10 |
|---|---:|---:|---:|---:|
| All sessions, exact scan | 0.985 | 0.917 | 0.966 | 0.930 |
| All sessions, ChronoDB | 0.985 | 0.915 | 0.964 | 0.930 |
| Before the question, exact scan | 0.947 | 0.832 | 0.879 | 0.876 |
| Before the question, ChronoDB | 0.947 | 0.830 | 0.879 | 0.877 |

ChronoDB stays within 0.3 percentage points of an exact scan. The median latency at *k* = 10 was 0.95 ms (99th percentile 1.52 ms) over gRPC, and no result came from another question's history. Searches limited to the time of the question score lower, because the data dates evidence *after* the question for 41 of the 470. On the other 429, all@10 is 0.963 either way.

**These are retrieval scores.** Published LongMemEval results usually give the accuracy of answers written by a language model, which is a different metric. The exact scan shows that these scores mostly reflect the embedding model. What they establish is that the index adds almost no loss on real text. This run used the old cost constants.

## VIII. Threats to Validity

**Internal.** The author develops ChronoDB and configured every engine. We followed the public documentation of hnswlib and Qdrant, but their developers might tune them better. The cost constants were fitted on the machine type, and partly on the data, that we evaluate on. Some medians differed by up to a factor of two between repetitions on the same data (Table II), and we report ranges rather than confidence intervals. Taking the lowest latency over several settings, as Tables IV and VI do, slightly favors engines measured at more settings, which in Table VI is Qdrant.

**External.** Revisions are synthetic: small random movements of SIFT vectors. Edits of real text may move an embedding further, which would form fewer groups. We used one dataset at scale, one dimensionality for the comparisons and one machine type. Other hardware may favor other constants.

**Construct.** Recall counts missing neighbors, not whether an application gets the right answer. Zero wrong results in our workloads, together with the tests of Section IV, is evidence and not proof.

**Coverage.** We did not measure graph traversal, mixed reads and writes, memory use, recovery time at scale, embedded databases, or the research indexes for timestamped vectors [7], [8], [9]. Qdrant with int8 and ACORN at 50 revisions is missing from the second round, because our harness failed to start its container.

## IX. Limitations and Future Work

1. **An index of current facts.** Past and present share one index, which makes the present slower than it needs to be. This is the largest gap we measured.
2. **Tenant locality.** Rows of a tenant are found by key, one at a time. Storing them together would make tenant scans cheaper.
3. **Re-ranking.** Keeping exact vectors for the final candidates would lift the ceiling of SQ8.
4. **Write throughput.** Writers are serialized and synced one by one. Group commit would help concurrent writers.
5. **Load-aware cost model.** The model should account for memory bandwidth under concurrency.
6. **Distance kernels, and indexes larger than memory.**
7. **End-to-end evaluation.** LongMemEval answer accuracy with a fixed reader and judge, reported separately from retrieval, and an evaluation of graph expansion.

## X. Conclusion

ChronoDB treats a fact as one record with a meaning, links and two kinds of time. Filtering inside the search keeps recall above 0.96 with float32 vectors while facts are revised up to 50 times, where filtering afterwards loses nearly every answer, and none of our measurements returned a fact from the wrong time or tenant. The price is latency. At equal quality hnswlib is faster on current and past facts, Qdrant is faster on most queries, and an index without history is faster still. For systems that must answer questions about the past, the results support filtering during the search and choosing the route per query. They also suggest that the present deserves an index of its own.

## Reproducibility

The engine is written in Go under the Apache 2.0 license [19]. The benchmark programs are in `bench/revisions`, `bench/sift` and `bench/longmemeval` of its repository, with the exact commands in their README files. The raw results behind every table and figure are in `docs/paper/data`, and `docs/paper/build.py` redraws Figs. 2 and 3 from them.

The first round measured a working version between commits `8bd6ed2` and `a389c37`, which already had the float32 setting. The second added the new cost constants, which are part of `a389c37`. The measured builds were not tagged.

## Acknowledgment

We thank the authors of SIFT1M, LongMemEval, hnswlib and Qdrant for making their data and software public.

## References

[1] Y. A. Malkov and D. A. Yashunin, "Efficient and robust approximate nearest neighbor search using hierarchical navigable small world graphs," *IEEE Trans. Pattern Anal. Mach. Intell.*, vol. 42, no. 4, pp. 824–836, 2020, doi: 10.1109/TPAMI.2018.2889473.

[2] *hnswlib*, version 0.8.0. [Online]. Available: https://github.com/nmslib/hnswlib

[3] S. Gollapudi *et al.*, "Filtered-DiskANN: Graph algorithms for approximate nearest neighbor search with filters," in *Proc. ACM Web Conf.*, 2023, pp. 3406–3416, doi: 10.1145/3543507.3583552.

[4] L. Patel, P. Kraft, C. Guestrin, and M. Zaharia, "ACORN: Performant and predicate-agnostic search over vector embeddings and structured data," *Proc. ACM Manag. Data*, vol. 2, no. 3, pp. 1–27, 2024, doi: 10.1145/3654923.

[5] J. Engels, B. Landrum, S. Yu, L. Dhulipala, and J. Shun, "Approximate nearest neighbor search with window filters," in *Proc. 41st Int. Conf. Mach. Learn. (ICML)*, PMLR vol. 235, 2024, pp. 12469–12490.

[6] *Qdrant*, version 1.20.4. [Online]. Available: https://qdrant.tech/documentation/

[7] Y. Wang, Z. He, Y. Tong, Z. Zhou, and Y. Zhong, "Timestamp approximate nearest neighbor search over high-dimensional vector data," in *Proc. IEEE 41st Int. Conf. Data Eng. (ICDE)*, 2025, pp. 3043–3055, doi: 10.1109/ICDE65448.2025.00228.

[8] J. W. Chung and W. Zhao, "A versioned unified graph index for dynamic timestamp-aware nearest neighbor search," 2026, arXiv:2608.27663.

[9] S. Liang *et al.*, "Efficient graph indexing for interval-aware vector search," 2026, arXiv:2606.11789.

[10] R. T. Snodgrass, *Developing Time-Oriented Database Applications in SQL*. San Francisco, CA, USA: Morgan Kaufmann, 2000.

[11] K. Kulkarni and J.-E. Michels, "Temporal features in SQL:2011," *ACM SIGMOD Rec.*, vol. 41, no. 3, pp. 34–43, 2012, doi: 10.1145/2380776.2380786.

[12] S. Liu *et al.*, "TigerVector: Supporting vector search in graph databases for advanced RAGs," in *Companion Int. Conf. Manag. Data (SIGMOD)*, 2025, pp. 553–565, doi: 10.1145/3722212.3724456.

[13] P. Rasmussen, P. Paliychuk, T. Beauvais, J. Ryan, and D. Chalef, "Zep: A temporal knowledge graph architecture for agent memory," 2025, arXiv:2501.13956.

[14] D. Wu, H. Wang, W. Yu, Y. Zhang, K.-W. Chang, and D. Yu, "LongMemEval: Benchmarking chat assistants on long-term interactive memory," in *Proc. Int. Conf. Learn. Represent. (ICLR)*, 2025, arXiv:2410.10813.

[15] *BadgerDB*. [Online]. Available: https://github.com/dgraph-io/badger

[16] S. Chambi, D. Lemire, O. Kaser, and R. Godin, "Better bitmap performance with Roaring bitmaps," *Softw. Pract. Exp.*, vol. 46, no. 5, pp. 709–719, 2016, doi: 10.1002/spe.2325.

[17] H. Jégou, M. Douze, and C. Schmid, "Product quantization for nearest neighbor search," *IEEE Trans. Pattern Anal. Mach. Intell.*, vol. 33, no. 1, pp. 117–128, 2011, doi: 10.1109/TPAMI.2010.57. Data: http://corpus-texmex.irisa.fr/

[18] S. Xiao, Z. Liu, P. Zhang, N. Muennighoff, D. Lian, and J.-Y. Nie, "C-Pack: Packed resources for general Chinese embeddings," 2023, arXiv:2309.07597.

[19] *ChronoDB*. [Online]. Available: https://github.com/chronodb-oss/chronodb

## Appendix A: Key Layout

**TABLE A-I**  
*Key prefixes in BadgerDB.*

| Prefix | Contents |
|---|---|
| `e:` | Current version of each edge |
| `g:`, `r:` | Forward and reverse adjacency |
| `t:`, `c:` | Edges by valid time and by commit time |
| `v:` | Superseded versions, by edge and commit time |
| `G:`, `R:` | Adjacency that the current version no longer has |
| `a:`, `k:`, `n:` | Dictionaries of tags, tag keys and relation names |
| `m:` | Database-wide settings, such as the vector type |

## Appendix B: Additional Results

**TABLE A-II**  
*Tail latency and throughput of ChronoDB in-process, second round. 99th percentile in ms / queries per second with 16 clients.*

| Query | Vectors | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | float32 | 0.64 / 20,149 | 1.18 / 12,696 | 4.01 / 4,723 | 5.61 / 2,260 |
| Now | SQ8 | 0.44 / 25,645 | 1.04 / 14,115 | 4.47 / 4,800 | 6.53 / 1,863 |
| Now, one tenant | float32 | 7.34 / 2,084 | 3.13 / 5,507 | 1.54 / 9,278 | 1.88 / 9,548 |
| Now, one tenant | SQ8 | 5.59 / 2,690 | 2.41 / 6,503 | 2.16 / 7,866 | 1.22 / 12,507 |
| Past, `valid_at` | float32 | – | 1.16 / 13,138 | 2.14 / 6,980 | 5.84 / 2,193 |
| Past, `valid_at` | SQ8 | – | 1.17 / 14,416 | 2.50 / 7,086 | 6.55 / 1,930 |
| Past, `valid_at` and `as_of` | float32 | – | 1.28 / 10,740 | 2.41 / 5,963 | 6.63 / 3,106 |
| Past, `valid_at` and `as_of` | SQ8 | – | 1.26 / 11,428 | 2.71 / 6,179 | 6.02 / 3,028 |
| Now, filtered afterwards | float32 | – | 1.72 / 4,361 | 1.75 / 4,124 | 1.44 / 4,325 |
| Now, filtered afterwards | SQ8 | – | 1.24 / 4,627 | 1.42 / 3,977 | 1.50 / 4,423 |

**TABLE A-III**  
*Cost model at 20 revisions. Median latency in ms / queries per second with 16 clients.*

| Query | Vectors | Old constants | New constants | Always walk | Always scan |
|---|---|---:|---:|---:|---:|
| Now | float32 | 2.60–2.73 / 4,811–4,821 | 2.43–2.63 / 4,683–4,764 | 2.51 / 4,959 | 9.35 / 1,641 |
| Now | SQ8 | 2.99–3.13 / 4,456–4,581 | 2.70–2.82 / 4,761–4,839 | 3.24 / 4,214 | 8.76 / 1,222 |
| Now, one tenant | float32 | 1.22–1.26 / 6,765–9,933 | 1.16–1.22 / 8,557–9,999 | 76.26 / 159 | 1.15 / 10,088 |
| Now, one tenant | SQ8 | 1.75–2.15 / 5,457–7,001 | 1.43–2.23 / 5,607–10,126 | 92.64 / 159 | 1.71 / 10,467 |
| Past, `valid_at` | float32 | 1.84–1.88 / 6,899–7,085 | 1.60–1.69 / 6,843–7,117 | 1.69 / 6,789 | 4.75 / 1,775 |
| Past, `valid_at` | SQ8 | 1.57–1.91 / 7,383–7,637 | 1.80–1.83 / 6,811–7,361 | 1.68 / 6,845 | 6.06 / 1,355 |
| Past, `valid_at` and `as_of` | float32 | 1.87–1.91 / 6,162–6,212 | 1.86–1.89 / 5,814–6,112 | 1.87 / 6,082 | 21.19 / 611 |
| Past, `valid_at` and `as_of` | SQ8 | 1.75–2.07 / 6,566–6,613 | 1.74–2.52 / 5,643–6,715 | 1.75 / 6,632 | 18.84 / 329 |

**TABLE A-IV**  
*Servers with one byte per component, ef = 64. Recall@10 / median latency in ms. ChronoDB's figures at 1, 5 and 20 revisions come from a machine that ran our calibration about 15% faster than the others, which favors ChronoDB.*

| Query | Engine | 1 revision | 5 | 20 | 50 |
|---|---|---:|---:|---:|---:|
| Now | ChronoDB, SQ8 | 0.901 / 1.03 | 0.932 / 1.66 | 0.941 / 3.23 | 0.940 / 4.96 |
| Now | Qdrant | 0.957 / 1.37 | 0.970 / 1.47 | 0.954 / 1.19 | 0.996 / 1.60 |
| Now | Qdrant, ACORN | 0.955 / 1.32 | 0.981 / 1.81 | 0.999 / 2.78 | – |
| Now, one tenant | ChronoDB, SQ8 | 0.949 / 5.35 | 0.962 / 2.78 | 0.972 / 2.09 | 0.975 / 1.96 |
| Now, one tenant | Qdrant | 1.000 / 1.55 | 1.000 / 1.61 | 1.000 / 1.29 | 1.000 / 1.67 |
| Now, one tenant | Qdrant, ACORN | 1.000 / 1.81 | 1.000 / 1.53 | 1.000 / 1.52 | – |
| Past, `valid_at` | ChronoDB, SQ8 | – | 0.930 / 1.51 | 0.940 / 2.49 | 0.945 / 4.95 |
| Past, `valid_at` | Qdrant | – | 0.085 / 1.22 | 0.992 / 1.84 | 1.000 / 10.12 |
| Past, `valid_at` | Qdrant, ACORN | – | 0.878 / 2.73 | 0.9996 / 3.37 | – |

**TABLE A-V**  
*Unmodified SIFT1M without revisions: float32, Euclidean distance, 10,000 queries, one at a time, in-process.*

| `efSearch` | Recall@10 | p50 (ms) | p95 (ms) | p99 (ms) | Queries/s |
|---|---:|---:|---:|---:|---:|
| 64 | 0.965 | 0.37 | 0.45 | 0.48 | 2,810 |
| 128 | 0.990 | 0.65 | 0.80 | 0.84 | 1,593 |
| 256 | 0.997 | 1.17 | 1.45 | 1.53 | 894 |
| 512 | 0.999 | 2.07 | 2.66 | 2.79 | 502 |

Loading and indexing SIFT1M took 791 s (1,265 vectors per second) without syncing each write. The snapshot is 662 MB, and reopening took 5.1 s.
