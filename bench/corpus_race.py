#!/usr/bin/env python3
"""Race foldmatch against Fluxion on real request shapes.

The workload comes from bench/corpus.py (jobscript shapes and Kubernetes pods) and the
graph from bench/flux_style.py. Every job is submitted at time 0 with allocate-or-
reserve, so the stream fills the machine and then queues.

Fluxion is run under two policies:
  first   its fastest. It re-sorts children by what they have left, so it may put a
          job on other vertices than foldmatch and, once the machine is full, give
          a later job another start time.
  low     lowest id first, the order foldmatch's first fit uses. Answers and start
          times must be identical, and are checked.

    python3 bench/corpus_race.py --graph flux-4.json --jobs corpus/hpc.txt corpus/k8s.txt --out bench/results-corpus
"""

import argparse
import json
import os
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
from run import run_fluxion, run_fold, stats, tally  # noqa: E402


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--graph", nargs="+", required=True)
    ap.add_argument("--jobs", nargs="+", required=True, help="list files from bench/corpus.py")
    ap.add_argument("--binary", default=os.path.join(HERE, "..", "bin", "foldmatch"))
    ap.add_argument("--filters", default="ALL:core,ALL:node,ALL:gpu")
    ap.add_argument("--policies", nargs="+", default=["first", "low"])
    ap.add_argument("--warm-rounds", type=int, default=3)
    ap.add_argument("--out", default=os.path.join(HERE, "results-corpus"))
    args = ap.parse_args()
    os.makedirs(args.out, exist_ok=True)

    rows = []
    with tempfile.TemporaryDirectory() as workdir:
        for graph in args.graph:
            for listing in args.jobs:
                with open(listing, encoding="utf-8") as handle:
                    jobs = [(os.path.basename(p.strip()), p.strip()) for p in handle if p.strip()]
                name = os.path.splitext(os.path.basename(listing))[0]
                cold = run_fold(args.binary, graph, jobs, "stream", "reserve", [], 1, workdir)
                warm = run_fold(args.binary, graph, jobs, "stream", "reserve", [], args.warm_rounds, workdir)
                row = {"graph": os.path.basename(graph), "workload": name, "jobs": len(jobs),
                       "vertices": cold["vertices"], "distinct_nodes": cold["distinct_nodes"],
                       "distinct_nodes_after": cold["distinct_nodes_after"],
                       "timeline_moments": cold["max_timeline_moments"], "verdicts": tally(cold["results"]),
                       "fold_cold": {**stats(cold["results"]), "rss_mb": cold["rss_mb"], "heap_mb": cold["heap_mb"],
                                     "load_seconds": cold["load_seconds"]},
                       "fold_warm": stats(warm["results"]), "fluxion": {}}
                for policy in args.policies:
                    fluxion = run_fluxion(graph, jobs, "stream", "reserve", policy, args.filters)
                    differ = sum((a["verdict"], a["at"]) != (b["verdict"], b["at"])
                                 for a, b in zip(fluxion["results"], cold["results"]))
                    row["fluxion"][policy] = {**stats(fluxion["results"]), "rss_mb": fluxion["rss_mb"],
                                              "load_seconds": fluxion["load_seconds"], "answers_differ": differ,
                                              "verdicts": tally(fluxion["results"])}
                    f = row["fluxion"][policy]
                    print(f"{row['graph']} {name} ({len(jobs)} jobs, {row['vertices']:,} vertices -> "
                          f"{row['distinct_nodes']}): Fluxion {policy} median {f['median_us']:.0f} us, all "
                          f"{f['total_ms'] / 1000:.1f} s, {f['rss_mb']:.0f} MB; foldmatch median "
                          f"{row['fold_cold']['median_us']:.0f} us, all {row['fold_cold']['total_ms']:.1f} ms, "
                          f"{row['fold_cold']['heap_mb']:.1f} MB; answers differ {differ}", flush=True)
                rows.append(row)
                with open(os.path.join(args.out, "summary.json"), "w", encoding="utf-8") as handle:
                    json.dump(rows, handle, indent=1)


if __name__ == "__main__":
    main()
