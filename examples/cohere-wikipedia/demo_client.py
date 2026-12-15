#!/usr/bin/env python3
import argparse
import json
from datetime import datetime, timezone
from typing import List, Tuple

import grpc
import pandas as pd

try:
    from proto.chronodb.v1 import chronodb_pb2, chronodb_pb2_grpc
except ImportError:
    import chronodb_pb2  # type: ignore
    import chronodb_pb2_grpc  # type: ignore


VALID_AT_2023 = 1701388800
VALID_FROM_2026 = 1767225600


def choose_query(df: pd.DataFrame) -> Tuple[List[float], str]:
    for _, row in df.iterrows():
        text = f"{row.get('title', '')} {row.get('text', '')}".lower()
        emb = row.get("emb")
        if emb is None:
            continue
        vec = [float(x) for x in emb]
        if not vec:
            continue
        if "starship" in text or "spacex" in text:
            return vec, str(row.get("title", ""))
    first = df.iloc[0]
    return [float(x) for x in first["emb"]], str(first.get("title", ""))


def print_hits(label: str, hits: List[object], max_show: int = 5) -> None:
    print(f"--- {label} (total={len(hits)}) ---")
    for i, hit in enumerate(hits[:max_show], start=1):
        title = ""
        try:
            payload = json.loads(hit.payload.decode("utf-8")) if hit.payload else {}
            title = payload.get("title", "")
        except Exception:
            pass
        print(
            f"{i}. id={hit.id} dist={hit.distance:.6f} t={hit.valid_from} title={title!r}"
        )


def stream_ingest(stub: object, edges: List[object], chunk_size: int = 64) -> object:
    def requests():
        for i in range(0, len(edges), chunk_size):
            yield chronodb_pb2.IngestRequest(edges=edges[i : i + chunk_size])

    return stub.Ingest(requests())


def main() -> None:
    parser = argparse.ArgumentParser(description="Temporal search demo using ChronoDB gRPC.")
    parser.add_argument("--data", default="datasets/0000.parquet", help="parquet source for query vector")
    parser.add_argument("--addr", default="localhost:50051", help="chronod gRPC address")
    parser.add_argument("--k", type=int, default=32, help="top-k search")
    parser.add_argument("--cluster", type=int, default=5, help="synthetic edge count")
    args = parser.parse_args()

    df = pd.read_parquet(args.data)
    query_vec, source_title = choose_query(df)
    print(f"Query source title: {source_title!r}")

    payload = json.dumps(
        {
            "title": "SpaceX Starship",
            "text": "Starship is fully operational in 2026",
            "url": "",
            "inserted_at": datetime.now(timezone.utc).isoformat(),
        }
    ).encode("utf-8")

    synthetic = [
        chronodb_pb2.Edge(
            vector=query_vec,
            valid_from=VALID_FROM_2026,
            payload=payload,
        )
        for _ in range(args.cluster)
    ]

    with grpc.insecure_channel(args.addr) as channel:
        stub = chronodb_pb2_grpc.ChronoDBServiceStub(channel)
        ing = stream_ingest(stub, synthetic)
        print(f"Inserted synthetic IDs: {list(ing.ids)}")

        r2023 = stub.Search(
            chronodb_pb2.SearchRequest(
                query_vector=query_vec,
                k=args.k,
                valid_at=VALID_AT_2023,
            )
        )
        r2026 = stub.Search(
            chronodb_pb2.SearchRequest(
                query_vector=query_vec,
                k=args.k,
                valid_at=VALID_FROM_2026,
            )
        )

    print_hits("ValidAt 2023", r2023.results)
    print_hits("ValidAt 2026", r2026.results)


if __name__ == "__main__":
    main()
