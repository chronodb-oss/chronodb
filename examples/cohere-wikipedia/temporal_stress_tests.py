#!/usr/bin/env python3
"""
Temporal and vector stress tests against a running chronod (gRPC).

Usage:
  cd examples/cohere-wikipedia && PYTHONPATH=../.. python temporal_stress_tests.py
  make -C examples/cohere-wikipedia py-stress

Requires:
  - chronod listening (e.g. make server DB=./tmp/stress-db ADDR=:50051)
  - Parquet at datasets/0000.parquet (or pass --data)

Environment:
  CHRONODB_ADDR              gRPC address (default localhost:50051)
  CHRONODB_DATA              Parquet path for dim + test 3/4 data
  CHRONOD_BIN                Path to chronod binary → enables TestColdBoot
  CHRONODB_STRESS_ADDR       Cold-boot bind (default 127.0.0.1:59991)
  CHRONODB_STRESS_THROUGHPUT=1  Run test_6 throughput smoke
  CHRONODB_STRESS_LATENCY=1     After unit tests, run latency reporter (same as --latency-after-tests)

Latency reporter:
  --latency-report          Only run the reporter (no unit tests)
  --latency-after-tests     Run reporter after tests
  Ingests batches of random vectors and prints mean/stdev Search time (ms) per stage.

Tests:
  1. Vanishing point: valid_at = valid_from - 1 excludes edge
  2. Evolution: two payloads, non-overlapping validity windows
  3. HNSW shadow: at 2023 valid_at, no hit with valid_from >= 2026-01-01
  4. SQ8 ranking: random a + perturbed b; query a ranks a closer than b
  5. Delete: gRPC Delete then id absent from Search
  6. Throughput (optional env)
  ColdBoot: restart chronod on temp DB, data survives (needs CHRONOD_BIN)
"""
from __future__ import annotations

import argparse
import json
import os
import random
import shutil
import statistics
import subprocess
import tempfile
import time
import unittest
from typing import Any, List, Tuple

import grpc
import pandas as pd

try:
    from proto.chronodb.v1 import chronodb_pb2, chronodb_pb2_grpc
except ImportError:
    import chronodb_pb2  # type: ignore
    import chronodb_pb2_grpc  # type: ignore

VALID_AT_2023 = 1701388800
DEFAULT_VALID_FROM_LOADER = 1701388800
VALID_FROM_2026 = 1767225600
T_STARSHIP = VALID_FROM_2026
T_STARSHIP_MINUS_1 = T_STARSHIP - 1
T2024_START = 1704067200
T2027 = 1798761600


def stream_ingest(stub: Any, edges: List[Any], chunk_size: int = 64) -> Any:
    def requests():
        for i in range(0, len(edges), chunk_size):
            yield chronodb_pb2.IngestRequest(edges=edges[i : i + chunk_size])
    return stub.Ingest(requests())


def first_embedding(df: pd.DataFrame) -> List[float]:
    for _, row in df.iterrows():
        emb = row.get("emb")
        if emb is None:
            continue
        vec = [float(x) for x in emb]
        if vec:
            return vec
    raise ValueError("no embedding column values in parquet")


def row_embedding(row: Any) -> List[float]:
    emb = row.get("emb")
    if emb is None:
        raise ValueError("row missing emb")
    return [float(x) for x in emb]


def random_unit_vec(dim: int, rng: random.Random) -> List[float]:
    v = [rng.uniform(-1.0, 1.0) for _ in range(dim)]
    s = sum(x * x for x in v) ** 0.5
    if s < 1e-6:
        v[0] = 1.0
        s = 1.0
    return [x / s for x in v]


def payload_title(title: str) -> bytes:
    return json.dumps({"title": title, "text": ""}).encode("utf-8")


def hit_ids(results: Any) -> List[int]:
    return [int(h.id) for h in results]


def hit_by_id(results: Any, eid: int) -> Any:
    for h in results:
        if int(h.id) == eid:
            return h
    return None


def parse_title(hit: Any) -> str:
    if not hit.payload:
        return ""
    try:
        return str(json.loads(hit.payload.decode("utf-8")).get("title", ""))
    except Exception:
        return ""


def wait_grpc(addr: str, timeout_s: float = 15.0) -> None:
    """Wait until the gRPC channel is up (no Search — avoids index dimension mismatch)."""
    deadline = time.time() + timeout_s
    last_err: Exception | None = None
    while time.time() < deadline:
        try:
            with grpc.insecure_channel(addr) as ch:
                grpc.channel_ready_future(ch).result(timeout=2.0)
            return
        except Exception as e:
            last_err = e
            time.sleep(0.2)
    raise RuntimeError(f"gRPC not ready at {addr}: {last_err}")


def run_latency_report(
    addr: str,
    data_path: str,
    *,
    k: int,
    batch_count: int,
    batch_size: int,
    search_reps: int,
    warmup: int,
) -> None:
    """Measure Search latency while ingesting batch_count * batch_size new edges (cumulative)."""
    if not os.path.isfile(data_path):
        raise SystemExit(f"parquet not found: {data_path}")
    df = pd.read_parquet(data_path)
    dim = len(first_embedding(df))
    rng = random.Random(99)
    q = random_unit_vec(dim, rng)
    req = chronodb_pb2.SearchRequest(
        query_vector=q, k=k, valid_at=VALID_AT_2023
    )

    def bench_search(stub: Any, reps: int) -> Tuple[float, float, int]:
        times_ms: List[float] = []
        last_n = 0
        for _ in range(reps):
            t0 = time.perf_counter()
            r = stub.Search(req)
            times_ms.append((time.perf_counter() - t0) * 1000.0)
            last_n = len(r.results)
        mean_ms = statistics.mean(times_ms)
        stdev_ms = statistics.stdev(times_ms) if len(times_ms) > 1 else 0.0
        return mean_ms, stdev_ms, last_n

    print("=== Latency reporter (Search vs. growth during this run) ===")
    print(
        f"addr={addr} dim={dim} k={k} batches={batch_count} "
        f"batch_size={batch_size} search_reps={search_reps} warmup={warmup}"
    )
    print(
        "note: edges_ingested_this_run is only what this reporter adds; "
        "the server may already hold more from earlier loads/tests."
    )
    print(
        "stage  edges_ingested_this_run  search_mean_ms  search_stdev_ms  hits  ingest_ms"
    )

    with grpc.insecure_channel(addr) as ch:
        stub = chronodb_pb2_grpc.ChronoDBServiceStub(ch)
        grpc.channel_ready_future(ch).result(timeout=10.0)
        for _ in range(warmup):
            stub.Search(req)

        cumulative = 0
        for stage in range(batch_count + 1):
            ing_ms = 0.0
            if stage > 0:
                edges = [
                    chronodb_pb2.Edge(
                        vector=random_unit_vec(dim, rng),
                        valid_from=DEFAULT_VALID_FROM_LOADER,
                        valid_to=0,
                        payload=payload_title(f"lat_{stage}_{i}"),
                    )
                    for i in range(batch_size)
                ]
                t_ing = time.perf_counter()
                stream_ingest(stub, edges, chunk_size=min(256, batch_size))
                ing_ms = (time.perf_counter() - t_ing) * 1000.0
                cumulative += batch_size

            mean_ms, stdev_ms, nhits = bench_search(stub, search_reps)
            print(
                f"{stage:5d}  {cumulative:24d}  {mean_ms:14.3f}  {stdev_ms:14.3f}  "
                f"{nhits:4d}  {ing_ms:9.1f}"
            )

    print("=== end latency report ===")


class TestTemporalStress(unittest.TestCase):
    addr = os.environ.get("CHRONODB_ADDR", "localhost:50051")
    data_path = os.environ.get("CHRONODB_DATA", "datasets/0000.parquet")
    _df: pd.DataFrame | None
    _dim: int

    @classmethod
    def setUpClass(cls) -> None:
        if not os.path.isfile(cls.data_path):
            raise unittest.SkipTest(f"parquet not found: {cls.data_path}")
        cls._df = pd.read_parquet(cls.data_path)
        cls._dim = len(first_embedding(cls._df))
        cls._rng = random.Random(42)

    def _stub(self) -> Tuple[Any, grpc.Channel]:
        ch = grpc.insecure_channel(self.addr)
        self.addCleanup(ch.close)
        return chronodb_pb2_grpc.ChronoDBServiceStub(ch), ch

    def test_1_vanishing_point_boundary(self) -> None:
        stub, _ = self._stub()
        v = random_unit_vec(self._dim, self._rng)
        edges = [
            chronodb_pb2.Edge(
                vector=v,
                valid_from=T_STARSHIP,
                valid_to=0,
                payload=payload_title("boundary_probe"),
            )
        ]
        ing = stream_ingest(stub, edges)
        self.assertEqual(len(ing.ids), 1)
        eid = int(ing.ids[0])
        r_before = stub.Search(
            chronodb_pb2.SearchRequest(query_vector=v, k=50, valid_at=T_STARSHIP_MINUS_1)
        )
        self.assertNotIn(eid, hit_ids(r_before.results))
        r_at = stub.Search(
            chronodb_pb2.SearchRequest(query_vector=v, k=50, valid_at=T_STARSHIP)
        )
        self.assertIn(eid, hit_ids(r_at.results))

    def test_2_evolution_of_a_fact(self) -> None:
        stub, _ = self._stub()
        _ = random_unit_vec(self._dim, self._rng)
        v = random_unit_vec(self._dim, self._rng)
        # Half-open validity [valid_from, valid_to): the prototype ends exactly where the
        # orbital version begins, and the two must never be visible at the same instant.
        e1 = chronodb_pb2.Edge(
            vector=v,
            valid_from=T2024_START,
            valid_to=T_STARSHIP,
            payload=payload_title("Starship (Prototype)"),
        )
        e2 = chronodb_pb2.Edge(
            vector=v,
            valid_from=T_STARSHIP,
            valid_to=0,
            payload=payload_title("Starship (Orbital)"),
        )
        ing = stream_ingest(stub, [e1, e2])
        self.assertEqual(len(ing.ids), 2)
        id_a, id_b = int(ing.ids[0]), int(ing.ids[1])
        r_last_2025 = stub.Search(
            chronodb_pb2.SearchRequest(query_vector=v, k=10, valid_at=T_STARSHIP_MINUS_1)
        )
        ha = hit_by_id(r_last_2025.results, id_a)
        hb = hit_by_id(r_last_2025.results, id_b)
        self.assertIsNotNone(ha)
        self.assertIsNone(hb)
        self.assertIn("Prototype", parse_title(ha))
        r_2026 = stub.Search(
            chronodb_pb2.SearchRequest(query_vector=v, k=10, valid_at=T_STARSHIP)
        )
        ha2 = hit_by_id(r_2026.results, id_a)
        hb2 = hit_by_id(r_2026.results, id_b)
        self.assertIsNone(ha2)
        self.assertIsNotNone(hb2)
        self.assertIn("Orbital", parse_title(hb2))

    def test_3_hnsw_shadow_no_future_leakage(self) -> None:
        stub, _ = self._stub()
        df = self._df
        assert df is not None
        n_past = min(80, len(df))
        m_future = 15
        q = first_embedding(df)
        past_edges: List[Any] = []
        for i in range(n_past):
            try:
                vec = row_embedding(df.iloc[i])
            except ValueError:
                continue
            past_edges.append(
                chronodb_pb2.Edge(
                    vector=vec,
                    valid_from=DEFAULT_VALID_FROM_LOADER,
                    valid_to=0,
                    payload=payload_title(f"past_{i}"),
                )
            )
        self.assertGreater(len(past_edges), 5)
        future_edges = [
            chronodb_pb2.Edge(
                vector=q,
                valid_from=VALID_FROM_2026,
                valid_to=0,
                payload=payload_title(f"future_clone_{j}"),
            )
            for j in range(m_future)
        ]
        stream_ingest(stub, past_edges + future_edges)
        r = stub.Search(
            chronodb_pb2.SearchRequest(query_vector=q, k=100, valid_at=VALID_AT_2023)
        )
        for h in r.results:
            self.assertLess(int(h.valid_from), VALID_FROM_2026, msg=f"hit id={h.id}")

    def test_4_sq8_ranking_order(self) -> None:
        """SQ8 search ranks exact query vector ahead of a slightly perturbed twin.

        Parquet-based neighbors often miss top-k on large indexes (approximate HNSW).
        Random directions are nearly orthogonal to a fixed corpus, so the two inserted
        edges dominate neighbors for query=a.
        """
        stub, _ = self._stub()
        rng = random.Random(12345)
        dim = self._dim
        a = random_unit_vec(dim, rng)
        b = list(a)
        b[0] += 0.05
        s = sum(x * x for x in b) ** 0.5
        b = [x / s for x in b]

        ea = chronodb_pb2.Edge(
            vector=a, valid_from=T2027, valid_to=0, payload=payload_title("rank_a")
        )
        eb = chronodb_pb2.Edge(
            vector=b, valid_from=T2027, valid_to=0, payload=payload_title("rank_b")
        )
        ing = stream_ingest(stub, [ea, eb])
        id_a, id_b = int(ing.ids[0]), int(ing.ids[1])

        ha, hb = None, None
        for k in (32, 128, 512):
            r = stub.Search(
                chronodb_pb2.SearchRequest(query_vector=a, k=k, valid_at=T2027)
            )
            ha = hit_by_id(r.results, id_a)
            hb = hit_by_id(r.results, id_b)
            if ha is not None and hb is not None:
                break
        self.assertIsNotNone(ha, "ingested query vector should appear in ANN results")
        self.assertIsNotNone(
            hb,
            "perturbed twin missing from top-k; try empty/small DB or raise k",
        )
        self.assertLess(ha.distance, hb.distance)

    def test_5_delete_removes_from_search(self) -> None:
        """Delete removes id from the vector layer; Search must not return it.

        Large indexes: small k often misses the new edge (approximate HNSW). Increase k until found.
        """
        stub, _ = self._stub()
        v = random_unit_vec(self._dim, self._rng)
        ing = stream_ingest(
            stub,
            [
                chronodb_pb2.Edge(
                    vector=v,
                    valid_from=DEFAULT_VALID_FROM_LOADER,
                    valid_to=0,
                    payload=payload_title("to_delete"),
                )
            ],
        )
        eid = int(ing.ids[0])
        k_used = None
        for k in (32, 128, 512, 2048, 8192):
            r1 = stub.Search(
                chronodb_pb2.SearchRequest(query_vector=v, k=k, valid_at=VALID_AT_2023)
            )
            if eid in hit_ids(r1.results):
                k_used = k
                break
        self.assertIsNotNone(
            k_used,
            f"ingested id={eid} not in ANN top-k up to 8192",
        )
        stub.Delete(chronodb_pb2.DeleteRequest(ids=[eid]))
        r2 = stub.Search(
            chronodb_pb2.SearchRequest(query_vector=v, k=k_used, valid_at=VALID_AT_2023)
        )
        self.assertNotIn(eid, hit_ids(r2.results))

    def test_6_throughput_smoke(self) -> None:
        if os.environ.get("CHRONODB_STRESS_THROUGHPUT", "") != "1":
            self.skipTest("set CHRONODB_STRESS_THROUGHPUT=1")
        stub, _ = self._stub()
        n = 2000
        edges = [
            chronodb_pb2.Edge(
                vector=random_unit_vec(self._dim, self._rng),
                valid_from=DEFAULT_VALID_FROM_LOADER,
                valid_to=0,
                payload=payload_title(f"tp_{i}"),
            )
            for i in range(n)
        ]
        t0 = time.perf_counter()
        stream_ingest(stub, edges, chunk_size=256)
        dt = time.perf_counter() - t0
        print(f"\n[throughput] n={n} dt={dt:.3f}s rate={n/dt:.1f}/s\n")


@unittest.skipUnless(os.environ.get("CHRONOD_BIN"), "CHRONOD_BIN not set")
class TestColdBoot(unittest.TestCase):
    def test_restart_keeps_data(self) -> None:
        bind = os.environ.get("CHRONODB_STRESS_ADDR", "127.0.0.1:59991")
        port = bind.split(":")[-1]
        host = bind.rsplit(":", 1)[0]
        addr = f"{host}:{port}"
        dbdir = tempfile.mkdtemp(prefix="chronodb-stress-")
        self.addCleanup(lambda: shutil.rmtree(dbdir, ignore_errors=True))
        bin_path = os.environ["CHRONOD_BIN"]

        def start() -> subprocess.Popen:
            return subprocess.Popen(
                [bin_path, "-db", dbdir, "-addr", ":" + port],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.PIPE,
            )

        p = start()
        try:
            wait_grpc(addr, timeout_s=20.0)
            rng = random.Random(7)
            v = random_unit_vec(32, rng)
            with grpc.insecure_channel(addr) as ch:
                stub = chronodb_pb2_grpc.ChronoDBServiceStub(ch)
                ing = stream_ingest(
                    stub,
                    [
                        chronodb_pb2.Edge(
                            vector=v,
                            valid_from=DEFAULT_VALID_FROM_LOADER,
                            valid_to=0,
                            payload=payload_title("cold_boot"),
                        )
                    ],
                )
                eid = int(ing.ids[0])
        finally:
            p.terminate()
            p.wait(timeout=10)

        p2 = start()
        try:
            wait_grpc(addr, timeout_s=20.0)
            with grpc.insecure_channel(addr) as ch:
                stub = chronodb_pb2_grpc.ChronoDBServiceStub(ch)
                r = stub.Search(
                    chronodb_pb2.SearchRequest(
                        query_vector=v, k=10, valid_at=VALID_AT_2023
                    )
                )
                self.assertIn(eid, hit_ids(r.results))
        finally:
            p2.terminate()
            p2.wait(timeout=10)


def main() -> None:
    parser = argparse.ArgumentParser(
        description="ChronoDB temporal stress tests and optional latency reporter."
    )
    parser.add_argument("--addr", default=None)
    parser.add_argument("--data", default=None)
    parser.add_argument("-v", "--verbose", action="store_true")
    parser.add_argument(
        "--latency-report",
        action="store_true",
        help="Only run latency reporter (no unit tests).",
    )
    parser.add_argument(
        "--latency-after-tests",
        action="store_true",
        help="Run latency reporter after unit tests.",
    )
    parser.add_argument("--latency-k", type=int, default=32, help="Search k")
    parser.add_argument("--latency-batches", type=int, default=5)
    parser.add_argument("--latency-batch-size", type=int, default=500)
    parser.add_argument("--latency-search-reps", type=int, default=30)
    parser.add_argument("--latency-warmup", type=int, default=3)
    args = parser.parse_args()

    addr = args.addr or os.environ.get("CHRONODB_ADDR", "localhost:50051")
    data_path = args.data or os.environ.get(
        "CHRONODB_DATA", "datasets/0000.parquet"
    )
    if args.addr:
        TestTemporalStress.addr = args.addr
    if args.data:
        TestTemporalStress.data_path = args.data

    lat_params = dict(
        k=args.latency_k,
        batch_count=args.latency_batches,
        batch_size=args.latency_batch_size,
        search_reps=args.latency_search_reps,
        warmup=args.latency_warmup,
    )

    if args.latency_report:
        run_latency_report(addr, data_path, **lat_params)
        raise SystemExit(0)

    suite = unittest.TestSuite()
    suite.addTests(unittest.TestLoader().loadTestsFromTestCase(TestTemporalStress))
    suite.addTests(unittest.TestLoader().loadTestsFromTestCase(TestColdBoot))
    r = unittest.TextTestRunner(verbosity=2 if args.verbose else 1).run(suite)
    ok = r.wasSuccessful()

    if args.latency_after_tests or os.environ.get("CHRONODB_STRESS_LATENCY", "") == "1":
        run_latency_report(addr, data_path, **lat_params)

    raise SystemExit(0 if ok else 1)


if __name__ == "__main__":
    main()
