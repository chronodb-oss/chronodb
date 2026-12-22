"""Measures how well ChronoDB finds the right memories on LongMemEval.

Every turn of every chat becomes one fact: its embedding, valid from the time of the session, with
a tag for the question whose history it belongs to. All 500 histories share one database. A search
asks for the turns nearest to a question, and the sessions they come from are graded against the
ones that LongMemEval marks as evidence. No language model is involved. See README.md.
"""
import argparse
import datetime
import json
import math
import pathlib
import platform
import os
import sys
import time

import grpc
import numpy as np
import onnxruntime
from tokenizers import Tokenizer

REPO = pathlib.Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO))
from proto.chronodb.v1 import chronodb_pb2 as pb  # noqa: E402
from proto.chronodb.v1 import chronodb_pb2_grpc as pb_grpc  # noqa: E402

QUERY_PREFIX = "Represent this sentence for searching relevant passages: "  # as the model card says
MAX_TOKENS = 512  # the model's limit; longer turns are cut
DEPTH = 200  # turns fetched per question, then reduced to sessions
CUTS = (5, 10)


def timestamp(s):
    t = datetime.datetime.strptime(s, "%Y/%m/%d (%a) %H:%M")
    return int(t.replace(tzinfo=datetime.timezone.utc).timestamp())


def embed(texts, model_dir):
    tokenizer = Tokenizer.from_file(str(model_dir / "tokenizer.json"))
    tokenizer.enable_truncation(MAX_TOKENS)
    tokenizer.no_padding()
    options = onnxruntime.SessionOptions()
    options.intra_op_num_threads = os.cpu_count() // 2  # one per core
    session = onnxruntime.InferenceSession(str(model_dir / "model.onnx"), options, providers=["CPUExecutionProvider"])
    tokens = [e.ids for e in tokenizer.encode_batch(texts)]
    order = sorted(range(len(texts)), key=lambda i: len(tokens[i]))  # similar lengths need little padding
    out = np.empty((len(texts), 384), "f4")
    start = time.time()
    for lo in range(0, len(order), 32):
        batch = order[lo:lo + 32]
        width = len(tokens[batch[-1]])
        ids, mask = np.zeros((len(batch), width), "i8"), np.zeros((len(batch), width), "i8")
        for row, i in enumerate(batch):
            ids[row, :len(tokens[i])], mask[row, :len(tokens[i])] = tokens[i], 1
        hidden = session.run(None, {"input_ids": ids, "attention_mask": mask, "token_type_ids": np.zeros_like(ids)})[0]
        vecs = hidden[:, 0]  # bge uses the first token
        out[batch] = vecs / np.linalg.norm(vecs, axis=1, keepdims=True)
        if lo % 16000 == 0:
            print(f"embedded {lo} of {len(order)} texts, {time.time() - start:.0f} s", flush=True)
    return out, sum(len(t) == MAX_TOKENS for t in tokens)


def grade(ranked, evidence):
    """ranked: sessions, best first, without repeats."""
    out = {}
    for k in CUTS:
        hits = [s in evidence for s in ranked[:k]]
        ideal = sum(1 / math.log2(i + 2) for i in range(min(k, len(evidence))))
        out[f"any@{k}"] = float(any(hits))
        out[f"all@{k}"] = float(sum(hits) == len(evidence))
        out[f"ndcg@{k}"] = sum(h / math.log2(i + 2) for i, h in enumerate(hits)) / ideal
    return out


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--data", type=pathlib.Path, required=True, help="longmemeval_s_cleaned.json")
    p.add_argument("--model", type=pathlib.Path, required=True, help="directory with model.onnx and tokenizer.json of bge-small-en-v1.5")
    p.add_argument("--addr", default="127.0.0.1:50051", help="an empty ChronoDB server")
    p.add_argument("--cache", type=pathlib.Path, required=True, help="file for the embeddings (.npz)")
    p.add_argument("--out", type=pathlib.Path, required=True)
    args = p.parse_args()
    questions = json.loads(args.data.read_text())

    turns = []  # (question, session, text)
    for q, x in enumerate(questions):
        for s, session in enumerate(x["haystack_sessions"]):
            turns += [(q, s, t["content"]) for t in session if t["content"].strip()]
    texts = sorted({t for _, _, t in turns})
    if args.cache.exists():
        with np.load(args.cache) as f:
            vectors, asked, cut = f["vectors"], f["asked"], int(f["cut"])
    else:
        vectors, cut = embed(texts, args.model)
        asked, _ = embed([QUERY_PREFIX + x["question"] for x in questions], args.model)
        np.savez(args.cache, vectors=vectors, asked=asked, cut=cut)
    row = {t: i for i, t in enumerate(texts)}
    rows = np.array([row[t] for _, _, t in turns])
    owner = np.array([q for q, _, _ in turns])
    since = [[timestamp(d) for d in x["haystack_dates"]] for x in questions]
    when = [timestamp(x["question_date"]) for x in questions]
    print(f"{len(turns)} turns, {len(texts)} distinct, {cut} cut at {MAX_TOKENS} tokens", flush=True)

    stub = pb_grpc.ChronoDBServiceStub(grpc.insecure_channel(args.addr))
    if stub.GetStats(pb.GetStatsRequest()).total_vectors:
        sys.exit("the server is not empty")
    start = time.time()
    of = {}  # edge ID -> turn
    for lo in range(0, len(turns), 500):
        batch = range(lo, min(lo + 500, len(turns)))
        edges = [pb.Edge(vector=vectors[rows[i]].tolist(), valid_from=since[turns[i][0]][turns[i][1]],
                         tags=[pb.Tag(key="question", value=questions[turns[i][0]]["question_id"])],
                         payload=str(i).encode()) for i in batch]
        of.update(zip(stub.Ingest(iter([pb.IngestRequest(edges=edges)])).ids, batch))
    load = time.time() - start
    print(f"loaded in {load:.0f} s", flush=True)
    if len(of) != len(turns):
        sys.exit(f"{len(of)} distinct ids for {len(turns)} turns")

    wrong = {"history": 0, "time": 0}

    def exact(q, at):
        mine = np.flatnonzero(owner == q)
        if at:
            mine = np.array([i for i in mine if since[q][turns[i][1]] <= at], "i8")  # may be empty
        sims = vectors[rows[mine]] @ asked[q]
        return mine[np.argsort(-sims, kind="stable")[:DEPTH]].tolist()

    def search(q, at, k=DEPTH):
        return stub.Search(pb.SearchRequest(query_vector=asked[q].tolist(), k=k, valid_at=at,
                                            tags=[pb.Tag(key="question", value=questions[q]["question_id"])])).results

    def chronodb(q, at):
        found = [of[h.id] for h in search(q, at)]
        wrong["history"] += sum(turns[i][0] != q for i in found)
        wrong["time"] += sum(bool(at) and since[q][turns[i][1]] > at for i in found)
        return found

    # Questions without an answer in the history have no evidence to find.
    graded = [q for q, x in enumerate(questions) if not x["question_id"].endswith("_abs")]
    hidden = [q for q in graded if any(i in set(questions[q]["answer_session_ids"]) and t > when[q]
                                       for i, t in zip(questions[q]["haystack_session_ids"], since[q]))]
    report = {"started_at": datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds"),
              "machine": platform.processor() or platform.machine(), "logical_cpus": os.cpu_count(),
              "dataset": args.data.name, "model": "BAAI/bge-small-en-v1.5", "turns": len(turns),
              "turns_cut_at_512_tokens": cut, "questions": len(graded), "load_seconds": round(load, 1),
              "questions_with_evidence_dated_after_them": len(hidden),
              "questions_with_no_session_before_them": sum(min(since[q]) > when[q] for q in graded), "results": []}
    skip = set(hidden)
    overlap = []
    runs = [("exact, all sessions", exact, False), ("ChronoDB, all sessions", chronodb, False),
            ("exact, sessions before the question", exact, True), ("ChronoDB, sessions before the question", chronodb, True)]
    top = {}
    for name, find, dated in runs:
        scores = {}
        for q in graded:
            found = find(q, when[q] if dated else 0)
            top[name, q] = set(found[:10])
            ids = questions[q]["haystack_session_ids"]
            ranked = list(dict.fromkeys(ids[turns[i][1]] for i in found))
            g = grade(ranked, set(questions[q]["answer_session_ids"]))
            groups = ["all", questions[q]["question_type"]] + ([] if q in skip else ["all, evidence dated before the question"])
            for group in groups:
                scores.setdefault(group, []).append(g)
        res = {"name": name, "scores": {group: {"questions": len(v), **{m: round(float(np.mean([g[m] for g in v])), 4) for m in v[0]}}
                                        for group, v in sorted(scores.items())}}
        report["results"].append(res)
        print(name, json.dumps(res["scores"]["all"]), flush=True)
    for dated in ("all sessions", "sessions before the question"):
        overlap.append(float(np.mean([len(top[f"exact, {dated}", q] & top[f"ChronoDB, {dated}", q]) / max(1, len(top[f"exact, {dated}", q]))
                                      for q in graded])))
    report["turn_recall_at_10_vs_exact"] = dict(zip(("all sessions", "sessions before the question"), np.round(overlap, 4).tolist()))
    report["wrong_results"] = wrong
    ms = []
    for _ in range(4):
        for q in graded:
            start = time.perf_counter()
            search(q, when[q], 10)
            ms.append((time.perf_counter() - start) * 1000)
    ms = ms[len(graded):]  # the first pass warms up
    report["search_ms_k10"] = {"p50": round(float(np.percentile(ms, 50)), 3), "p99": round(float(np.percentile(ms, 99)), 3)}
    args.out.write_text(json.dumps(report, indent=2) + "\n")
    print({k: v for k, v in report.items() if k != "results"})


if __name__ == "__main__":
    main()
