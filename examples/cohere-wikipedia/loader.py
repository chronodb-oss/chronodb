#!/usr/bin/env python3
import argparse
import json
from typing import Iterable, List

import grpc
import pandas as pd

try:
    from proto.chronodb.v1 import chronodb_pb2, chronodb_pb2_grpc
except ImportError:
    # Alternate import path when stubs are generated in the current directory.
    import chronodb_pb2  # type: ignore
    import chronodb_pb2_grpc  # type: ignore


DEFAULT_VALID_FROM = 1701388800  # 2023-12-01T00:00:00Z (unix seconds)


def batched(items: List[object], batch_size: int) -> Iterable[List[object]]:
    for i in range(0, len(items), batch_size):
        yield items[i : i + batch_size]


def build_edges(df: pd.DataFrame, limit: int, valid_from: int) -> List[object]:
    rows = df.head(limit) if limit > 0 else df
    edges = []
    for _, row in rows.iterrows():
        emb = row.get("emb")
        if emb is None:
            continue
        vec = [float(x) for x in emb]
        if not vec:
            continue
        payload = json.dumps(
            {
                "id": str(row.get("_id", "")),
                "url": str(row.get("url", "")),
                "title": str(row.get("title", "")),
                "text": str(row.get("text", "")),
            }
        ).encode("utf-8")
        edges.append(
            chronodb_pb2.Edge(
                vector=vec,
                valid_from=valid_from,
                payload=payload,
            )
        )
    return edges


def stream_ingest(stub: object, edges: List[object], batch_size: int) -> object:
    def requests() -> Iterable[object]:
        for chunk in batched(edges, batch_size):
            yield chronodb_pb2.IngestRequest(edges=chunk)

    return stub.Ingest(requests())


def main() -> None:
    parser = argparse.ArgumentParser(description="Load Cohere parquet into ChronoDB via gRPC.")
    parser.add_argument("--data", default="datasets/0000.parquet", help="path to parquet file")
    parser.add_argument("--addr", default="localhost:50051", help="chronod gRPC address")
    parser.add_argument("--n", type=int, default=50000, help="max rows to ingest")
    parser.add_argument("--batch-size", type=int, default=512, help="edges per streamed request")
    parser.add_argument("--valid-from", type=int, default=DEFAULT_VALID_FROM, help="unix seconds")
    args = parser.parse_args()

    print(f"Reading parquet: {args.data}")
    df = pd.read_parquet(args.data)
    edges = build_edges(df, args.n, args.valid_from)
    print(f"Prepared {len(edges)} edges")

    with grpc.insecure_channel(args.addr) as channel:
        stub = chronodb_pb2_grpc.ChronoDBServiceStub(channel)
        resp = stream_ingest(stub, edges, args.batch_size)
        print(f"Ingested {len(resp.ids)} edges")


if __name__ == "__main__":
    main()
