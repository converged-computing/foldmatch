#!/usr/bin/env python3
"""Race foldmatch against database and graph-matching engines on real request shapes.

The task is the allocate-now stream: every job asks for its resources now and keeps them
if it gets them. The graph is a Flux-style graph (bench/flux_style.py) and the workload
comes from bench/corpus.py. Each engine holds the same graph in its own form and is
asked for the same thing in its own language (bench/baselines/). Every engine's answers
are compared with foldmatch's, job by job and vertex by vertex.

    python3 bench/db_race.py --graph flux-4.json --jobs corpus/mixed.txt

Engines: sqlite, duckdb (SQL with a kept per-node count table), sqlite-scan, duckdb-scan
(the same without it), ladybug (Cypher traversal), vf2 (subgraph isomorphism, igraph).
Each job's time covers reading the jobspec, deciding, changing the engine's state and
naming the resources given. A job that cannot start is simply refused: no engine is
asked whether it ever could. There is no time in this race: a job holds what it gets,
no engine keeps a schedule, and foldmatch runs with -timeless.
"""

import argparse
import json
import os
import subprocess
import sys
import tempfile
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
from baselines.common import Unsupported, normalize  # noqa: E402


def make(engine, graph):
    if engine in ("sqlite", "duckdb", "sqlite-scan", "duckdb-scan"):
        from baselines.sql import SQL
        name, _, variant = engine.partition("-")
        return SQL(graph, name, variant or "counts")
    if engine == "ladybug":
        from baselines.cypher import Cypher
        return Cypher(graph)
    if engine == "vf2":
        from baselines.subgraph import VF2
        return VF2(graph)
    sys.exit(f"unknown engine {engine}")


def run_fold(binary, graph, jobs, workdir):
    listing, sets, out = (os.path.join(workdir, n) for n in ("jobs.txt", "sets.jsonl", "fold.json"))
    with open(listing, "w", encoding="utf-8") as handle:
        handle.write("\n".join(jobs) + "\n")
    subprocess.run([binary, "bench", "-graph", graph, "-jobs", listing, "-phase", "stream", "-mode", "allocate",
                    "-satisfiability=false", "-timeless", "-sets", sets, "-out", out], check=True)
    with open(out, encoding="utf-8") as handle:
        report = json.load(handle)
    held = []
    with open(sets, encoding="utf-8") as handle:
        for line in handle:
            row = json.loads(line)
            held.append({item.rsplit("[", 1)[0] for item in row["resources"]} if row["verdict"] == "allocated" else None)
    return report, held


def stats(ns):
    ns = sorted(ns)
    pick = lambda q: ns[min(len(ns) - 1, int(q * len(ns)))] / 1e3
    return {"median_us": pick(0.5), "p95_us": pick(0.95), "max_us": ns[-1] / 1e3, "total_ms": sum(ns) / 1e6}


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--graph", required=True)
    ap.add_argument("--jobs", required=True, help="list file from bench/corpus.py")
    ap.add_argument("--engines", nargs="+", default=["sqlite", "duckdb", "sqlite-scan", "duckdb-scan", "ladybug"])
    ap.add_argument("--binary", default=os.path.join(HERE, "..", "bin", "foldmatch"))
    ap.add_argument("--limit", type=int, default=0, help="only the first N jobs")
    ap.add_argument("--timeout", type=float, default=10.0, help="vf2: seconds allowed per job")
    ap.add_argument("--out", default=os.path.join(HERE, "results-db"))
    args = ap.parse_args()
    os.makedirs(args.out, exist_ok=True)
    with open(args.jobs, encoding="utf-8") as handle:
        jobs = [line.strip() for line in handle if line.strip()]
    if args.limit:
        jobs = jobs[:args.limit]
    texts = []
    for path in jobs:
        with open(path, encoding="utf-8") as handle:
            texts.append(handle.read())

    with tempfile.TemporaryDirectory() as workdir:
        fold, fold_held = run_fold(args.binary, args.graph, jobs, workdir)
    name = os.path.splitext(os.path.basename(args.jobs))[0]
    summary = {"graph": os.path.basename(args.graph), "workload": name, "jobs": len(jobs),
               "vertices": fold["vertices"], "placed": sum(h is not None for h in fold_held),
               "engines": {"foldmatch": {**stats([r["ns"] for r in fold["results"]]),
                                         "load_seconds": fold["load_seconds"]}}}
    print(f"{name}: {len(jobs)} jobs, {summary['vertices']:,} vertices; foldmatch placed {summary['placed']}, "
          f"median {summary['engines']['foldmatch']['median_us']:.0f} us, all "
          f"{summary['engines']['foldmatch']['total_ms']:.1f} ms", flush=True)

    for engine_name in args.engines:
        t0 = time.perf_counter()
        engine = make(engine_name, args.graph)
        if hasattr(engine, "timeout"):
            engine.timeout = args.timeout
        load = time.perf_counter() - t0
        ns, same_answer, same_vertices, placed, unsupported, timed_out = [], 0, 0, 0, 0, 0
        for text, want_held in zip(texts, fold_held):
            start = time.perf_counter_ns()
            try:
                ids = engine.allocate(normalize(text))
                # foldmatch writes the job's resources out as paths inside its timer; so does each engine.
                held = None if ids is None else {engine.paths[i] for i in ids}
            except Unsupported:
                unsupported += 1
                continue
            except TimeoutError:
                timed_out += 1
                ns.append(time.perf_counter_ns() - start)
                continue
            ns.append(time.perf_counter_ns() - start)
            placed += ids is not None
            if (ids is None) == (want_held is None):
                same_answer += 1
                if held is not None and held == want_held:
                    same_vertices += 1
        row = {**stats(ns), "load_seconds": load, "placed": placed, "same_answer": same_answer,
               "same_vertices": same_vertices, "unsupported": unsupported, "timed_out": timed_out}
        summary["engines"][engine_name] = row
        print(f"  {engine_name}: placed {placed}, same answer {same_answer}/{len(jobs)}, same vertices "
              f"{same_vertices}/{summary['placed']}, unsupported {unsupported}, timed out {timed_out}; median "
              f"{row['median_us']:.0f} us, p95 {row['p95_us']:.0f} us, all {row['total_ms'] / 1000:.2f} s", flush=True)
        if hasattr(engine, "close"):
            engine.close()
        with open(os.path.join(args.out, f"{summary['graph']}-{name}.json"), "w", encoding="utf-8") as handle:
            json.dump(summary, handle, indent=1)


if __name__ == "__main__":
    main()
