"""Runs the revision benchmark's data through hnswlib, Qdrant and a ChronoDB server.

The Go benchmark exports the vectors and the right answers, so every engine gets the same facts in
the same rounds and is graded the same way. See ../README.md.
"""
import argparse
import datetime
import json
import os
import pathlib
import platform
import random
import subprocess
import sys
import time
from concurrent.futures import ThreadPoolExecutor

import grpc
import numpy as np
from qdrant_client import QdrantClient, models
from qdrant_client import grpc as qpb

HERE = pathlib.Path(__file__).resolve().parent
REPO = HERE.parents[2]
sys.path.insert(0, str(REPO))
from proto.chronodb.v1 import chronodb_pb2 as pb  # noqa: E402
from proto.chronodb.v1 import chronodb_pb2_grpc as pb_grpc  # noqa: E402

QDRANT_IMAGE = "qdrant/qdrant:v1.20.4"
NEVER = 1 << 60  # valid_to of current rows in Qdrant
PASSES = 3


class Run:
    """One exported run. Round r of a fact is valid from (r+1)*round_len until round r+1 starts."""

    def __init__(self, path):
        self.path = path
        for key, value in json.loads((path / "meta.json").read_text()).items():
            setattr(self, key, value)
        self.vectors = np.fromfile(path / "vectors.f32", "<f4").reshape(self.revisions, self.facts, self.dims)
        self.query_vectors = np.fromfile(path / "queries.f32", "<f4").reshape(self.queries, self.dims)
        last = self.revisions - 1
        self.kinds = {"now": (last, self.now, False), "now, one tenant": (last, self.now, True)}
        if self.revisions > 1:
            self.kinds["valid_at the past"] = (self.past_round, self.past, False)
        self.truth = {}
        for (name, (round_, _, tagged)), file in zip(self.kinds.items(), ("now", "tenant", "past")):
            t = np.fromfile(path / f"truth_{file}.i32", "<i4").reshape(self.queries, -1)
            self.check_truth(name, t, round_, tagged)
            self.truth[name] = [set(row) for row in t.tolist()]

    def check_truth(self, name, truth, round_, tagged):
        """Recomputes the right answers, so that a mistake in the Go benchmark cannot hide."""
        tenant = np.arange(self.facts) % self.tenants
        vectors = self.vectors[round_].T
        k = truth.shape[1]
        for lo in range(0, self.queries, 50):  # in parts, to keep the matrix small
            q = np.arange(lo, min(lo + 50, self.queries))
            sims = self.query_vectors[q] @ vectors
            if tagged:
                sims[(q % self.tenants)[:, None] != tenant[None, :]] = -np.inf
            best = np.sort(np.partition(sims, self.facts - k, axis=1)[:, self.facts - k:], axis=1)
            given = np.sort(np.take_along_axis(sims, truth[q], axis=1), axis=1)
            if not np.allclose(best, given, atol=1e-5) or any(len(set(row)) < k for row in truth[q].tolist()):
                sys.exit(f"{self.path}: the exported answers for {name!r} are wrong")

    def valid(self, round_):
        return (round_ + 1) * self.round_len, (round_ + 2) * self.round_len

    def measure(self, name, search):
        """search(q) returns (round, fact) pairs, and the time the server reports in ms or None."""
        round_, _, tagged = self.kinds[name]
        found = wrong = short = 0
        for q, want in enumerate(self.truth[name]):
            got, _ = search(q)
            short += len(got) < len(want)
            for r, f in got:
                if r != round_ or tagged and f % self.tenants != q % self.tenants:
                    wrong += 1
                else:
                    found += f in want
        ms, server = [], []
        for _ in range(PASSES):
            for q in range(self.queries):
                start = time.perf_counter()
                _, own = search(q)
                ms.append((time.perf_counter() - start) * 1000)
                server.append(own)
        out = {"name": name, "live_facts": self.facts // self.tenants if tagged else self.facts,
               "recall_at_10": round(found / sum(map(len, self.truth[name])), 4), "wrong_results": wrong,
               "short_answers": short, "p50_ms": round(float(np.percentile(ms, 50)), 4),
               "p99_ms": round(float(np.percentile(ms, 99)), 4)}
        if server[0] is not None:
            out["server_p50_ms"] = round(float(np.percentile(server, 50)), 4)
        return out


def round_trip(call):
    """Median time of a request that does no work: the network and gRPC share of every number."""
    ms = []
    for _ in range(1000):
        start = time.perf_counter()
        call()
        ms.append((time.perf_counter() - start) * 1000)
    return round(float(np.median(ms)), 4)


class Container:
    def __init__(self, name, port, args):
        self.name = f"chronodb-compare-{name}"
        subprocess.run(["docker", "run", "--rm", "-d", "--name", self.name, "-p", f"127.0.0.1::{port}", *args],
                       check=True, stdout=subprocess.DEVNULL)
        out = subprocess.run(["docker", "port", self.name, str(port)], check=True, capture_output=True, text=True)
        self.port = int(out.stdout.split(":")[-1])

    def memory(self):
        out = subprocess.run(["docker", "stats", "--no-stream", "--format", "{{.MemUsage}}", self.name],
                             check=True, capture_output=True, text=True)
        return out.stdout.split("/")[0].strip()

    def __enter__(self):
        return self

    def __exit__(self, *_):
        subprocess.run(["docker", "stop", self.name], check=True, stdout=subprocess.DEVNULL)


def wait_until(what, ready, seconds=3600):
    end = time.monotonic() + seconds
    while True:
        try:
            if ready():
                return
        except Exception as e:  # the server may still be starting
            error = e
        else:
            error = None
        if time.monotonic() > end:
            sys.exit(f"{what} was not ready after {seconds} s: {error}")
        time.sleep(0.2)


def bench_hnswlib(run, binary, efs):
    out = subprocess.run([binary, run.path, *map(str, (run.revisions, run.facts, run.dims, run.queries, run.tenants, run.k,
                          run.round_len, run.now, run.past, run.past_round, os.cpu_count(), ",".join(map(str, efs))))],
                         check=True, stdout=subprocess.PIPE, text=True).stdout
    lines = [json.loads(line) for line in out.splitlines()]
    return {"inserts_per_sec": lines[0]["inserts_per_sec"], "queries": lines[1:]}


def bench_qdrant(run, efs, quantized, acorn):
    """Each revision is a point. Closing one sets its valid_to; searches filter on both ends."""
    with Container("qdrant", 6334, ["-v", "/qdrant/storage", QDRANT_IMAGE]) as box:
        channel = grpc.insecure_channel(f"127.0.0.1:{box.port}")
        health = qpb.QdrantStub(channel)
        wait_until("Qdrant", lambda: health.HealthCheck(qpb.HealthCheckRequest(), timeout=2))
        client = QdrantClient(host="127.0.0.1", grpc_port=box.port, prefer_grpc=True, timeout=600,
                              check_compatibility=False)
        stub = qpb.CollectionsStub(channel)
        quantization = None
        if quantized:
            quantization = qpb.QuantizationConfig(scalar=qpb.ScalarQuantization(type=qpb.QuantizationType.Int8, always_ram=True))
        # One segment, indexed whatever its size: the defaults split this few rows over several
        # segments and may leave some of them without an index.
        stub.Create(qpb.CreateCollection(
            collection_name="facts", quantization_config=quantization,
            vectors_config=qpb.VectorsConfig(params=qpb.VectorParams(size=run.dims, distance=qpb.Distance.Cosine)),
            hnsw_config=qpb.HnswConfigDiff(m=16, ef_construct=200),
            optimizers_config=qpb.OptimizersConfigDiff(default_segment_number=1, indexing_threshold=1)))
        points = qpb.PointsStub(channel)
        integer = qpb.PayloadIndexParams(integer_index_params=qpb.IntegerIndexParams(lookup=False, range=True))
        for field, kind, params in (
                ("valid_from", qpb.FieldType.FieldTypeInteger, integer), ("valid_to", qpb.FieldType.FieldTypeInteger, integer),
                ("tenant", qpb.FieldType.FieldTypeKeyword,
                 qpb.PayloadIndexParams(keyword_index_params=qpb.KeywordIndexParams(is_tenant=True)))):
            points.CreateFieldIndex(qpb.CreateFieldIndexCollection(
                collection_name="facts", wait=True, field_name=field, field_type=kind, field_index_params=params))

        start = time.perf_counter()
        for r in range(run.revisions):
            order = random.Random(r).sample(range(run.facts), run.facts)
            for lo in range(0, run.facts, 500):
                batch = order[lo:lo + 500]
                ops = []
                if r > 0:
                    ops.append(models.SetPayloadOperation(set_payload=models.SetPayload(
                        payload={"valid_to": run.valid(r)[0]}, points=[(r - 1) * run.facts + f for f in batch])))
                ops.append(models.UpsertOperation(upsert=models.PointsList(points=[
                    models.PointStruct(id=r * run.facts + f, vector=run.vectors[r, f].tolist(),
                                       payload={"valid_from": run.valid(r)[0], "valid_to": NEVER,
                                                "tenant": str(f % run.tenants), "payload": f"fact {f}"}) for f in batch])))
                client.batch_update_points("facts", ops, wait=True)
        written = time.perf_counter() - start
        rows = run.revisions * run.facts

        def indexed():
            info = stub.Get(qpb.GetCollectionInfoRequest(collection_name="facts")).result
            return info.status == qpb.CollectionStatus.Green and info.points_count == rows \
                and info.indexed_vectors_count >= rows and info
        wait_until("Qdrant's index", lambda: indexed() and not time.sleep(2) and indexed())
        info = indexed()
        result = {"load_seconds": round(written, 1), "load_and_index_seconds": round(time.perf_counter() - start, 1),
                  "segments": info.segments_count, "memory": box.memory(),
                  "round_trip_ms": round_trip(lambda: health.HealthCheck(qpb.HealthCheckRequest())), "queries": []}

        def condition(key, **match):
            return qpb.Condition(field=qpb.FieldCondition(key=key, **match))
        for name, (_, at, tagged) in run.kinds.items():
            for ef in [*efs, "exact"]:
                params = qpb.SearchParams(exact=True) if ef == "exact" else qpb.SearchParams(hnsw_ef=ef)
                if quantized and ef != "exact":  # fetch twice as many, then rank them by the original vectors
                    params.quantization.CopyFrom(qpb.QuantizationSearchParams(rescore=True, oversampling=2.0))
                if acorn and ef != "exact":  # also looks past neighbors that the filter excludes
                    params.acorn.CopyFrom(qpb.AcornSearchParams(enable=True))
                requests = []
                for q in range(run.queries):
                    must = [condition("valid_from", range=qpb.Range(lte=at)), condition("valid_to", range=qpb.Range(gt=at))]
                    if tagged:
                        must.append(condition("tenant", match=qpb.Match(keyword=str(q % run.tenants))))
                    requests.append(qpb.SearchPoints(
                        collection_name="facts", vector=run.query_vectors[q].tolist(), limit=run.k, params=params,
                        filter=qpb.Filter(must=must), with_payload=qpb.WithPayloadSelector(enable=True)))

                def search(q):
                    res = points.Search(requests[q])
                    return [divmod(h.id.num, run.facts) for h in res.result], res.time * 1000
                result["queries"].append({"ef_search": ef, **run.measure(name, search)})
        return result


def bench_chronodb(run, binary, vector_type):
    """The server with its fixed settings: ef_search 64, every write synced to disk."""
    with Container("chronodb", 50051, ["-v", "/data", "-v", f"{binary}:/chronod:ro", "-e", "CHRONODB_ALLOW_INSECURE=1",
                   "alpine:3.21", "/chronod", "--db", "/data", "--addr", "0.0.0.0:50051",
                   "--vector-type", vector_type]) as box:
        stub = pb_grpc.ChronoDBServiceStub(grpc.insecure_channel(f"127.0.0.1:{box.port}"))
        wait_until("ChronoDB", lambda: stub.Health(pb.HealthRequest(), timeout=2))
        fact_of = {}  # edge ID -> (round, fact)

        def edge(r, f, **more):
            return pb.Edge(vector=run.vectors[r, f].tolist(), payload=f"fact {f}".encode(), **more)
        start = time.perf_counter()
        ids = []
        for lo in range(0, run.facts, 500):
            batch = range(lo, min(lo + 500, run.facts))
            ids += stub.Ingest(iter([pb.IngestRequest(edges=[
                edge(0, f, valid_from=run.valid(0)[0], tags=[pb.Tag(key="tenant", value=str(f % run.tenants))])
                for f in batch])])).ids
        fact_of.update((e, (0, f)) for f, e in enumerate(ids))
        with ThreadPoolExecutor(16) as pool:
            for r in range(1, run.revisions):
                def supersede(f):
                    ids[f] = stub.SupersedeEdge(pb.SupersedeEdgeRequest(id=ids[f], at=run.valid(r)[0], successor=edge(r, f))).id
                    fact_of[ids[f]] = (r, f)
                for _ in pool.map(supersede, random.Random(r).sample(range(run.facts), run.facts)):
                    pass
        result = {"load_seconds": round(time.perf_counter() - start, 1), "memory": box.memory(),
                  "round_trip_ms": round_trip(lambda: stub.Health(pb.HealthRequest())), "queries": []}
        if len(fact_of) != run.revisions * run.facts:
            sys.exit(f"ChronoDB returned {len(fact_of)} distinct ids")
        for name, (_, at, tagged) in run.kinds.items():
            requests = [pb.SearchRequest(query_vector=run.query_vectors[q].tolist(), k=run.k, valid_at=at,
                                         tags=[pb.Tag(key="tenant", value=str(q % run.tenants))] if tagged else [])
                        for q in range(run.queries)]

            def search(q):
                return [fact_of[h.id] for h in stub.Search(requests[q]).results], None
            result["queries"].append({"ef_search": 64, **run.measure(name, search)})
        return result


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--data", type=pathlib.Path, required=True, help="directory written by the benchmark's -export")
    p.add_argument("--engines", default="hnswlib,qdrant,qdrant-acorn,qdrant-sq8,qdrant-sq8-acorn,chronodb,chronodb-sq8",
                   help="chronodb and qdrant use float32, the -sq8 ones one byte per number")
    p.add_argument("--hnswlib", type=pathlib.Path, help="hnswlib source directory, the one that contains hnswlib/hnswlib.h")
    p.add_argument("--chronod", type=pathlib.Path, help="chronod built for Linux")
    p.add_argument("--ef", default="16,32,64,128,256")
    p.add_argument("--work", type=pathlib.Path, required=True, help="where to put the compiled hnswlib program")
    p.add_argument("--out", type=pathlib.Path, required=True)
    args = p.parse_args()
    efs = [int(x) for x in args.ef.split(",")]
    engines = args.engines.split(",")

    binary = args.work.resolve() / "hnswlib_bench"
    if "hnswlib" in engines:
        subprocess.run(["c++", "-O3", "-march=native", "-std=c++17", "-pthread", "-I", args.hnswlib,
                        HERE / "hnswlib_bench.cc", "-o", binary], check=True)
    report = {"started_at": datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds"),
              "os": platform.system(), "arch": platform.machine(), "logical_cpus": os.cpu_count(),
              "versions": {"hnswlib": "0.8.0", "qdrant": QDRANT_IMAGE}, "runs": []}
    for path in sorted(args.data.glob("r*/"), key=lambda d: int(d.name[1:])):
        run = Run(path)
        print(f"\n{run.revisions} revisions of {run.facts} facts", flush=True)
        entry = {"revisions_per_fact": run.revisions, "facts": run.facts, "engines": {}}
        report["runs"].append(entry)
        for engine in engines:
            if engine == "hnswlib":
                res = bench_hnswlib(run, binary, efs)
            elif engine in ("chronodb", "chronodb-sq8"):
                res = bench_chronodb(run, args.chronod.resolve(), "sq8" if engine == "chronodb-sq8" else "float32")
            elif engine in ("qdrant", "qdrant-sq8", "qdrant-acorn", "qdrant-sq8-acorn"):
                res = bench_qdrant(run, efs, "sq8" in engine, "acorn" in engine)
            else:
                sys.exit(f"unknown engine {engine!r}")
            entry["engines"][engine] = res
            print(f"  {engine}: " + ", ".join(f"{k} {v}" for k, v in res.items() if k != "queries"))
            for q in res["queries"]:
                print(f"    {q['name']:<20} ef {q['ef_search']!s:>5}  recall {q['recall_at_10']:.4f}  wrong {q['wrong_results']}"
                      f"  short {q['short_answers']}  p50 {q['p50_ms']:.3f}  p99 {q['p99_ms']:.3f} ms"
                      + (f"  server {q['server_p50_ms']:.3f}" if "server_p50_ms" in q else "")
                      + (f"  {q['qps']:.0f} QPS" if "qps" in q else ""), flush=True)
            args.out.write_text(json.dumps(report, indent=2) + "\n")


if __name__ == "__main__":
    main()
