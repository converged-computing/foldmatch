#!/usr/bin/env python3
"""Race foldmatch against Fluxion on the same graphs and the same jobs.

Both read the same exact graph (JSON Graph Format) and the same jobspec files (JSON) in
the same order. Fluxion runs as its own resource-query tool: its matcher in one process,
no broker, no RPC, timing itself per match. foldmatch times the same span: parse the
jobspec, match, write the resource set.

Scenarios (each on every graph):
  allocate      policy first; single phase (each job on an empty graph) and stream phase
                (allocations kept). A job that cannot start is asked "could it ever".
  reserve       stream; a job that cannot start now is reserved at its earliest start
  low           stream; lowest-numbered resources first. Fluxion's "first" re-sorts
                children by what they have left, so it picks other vertices than
                foldmatch's first fit; its "low" and "high" visit in a fixed order, and
                under those the two pick the same vertices (bench/compare_sets.py)
  low-reserve   the same with reservations
  high          stream; highest-numbered resources first
  node-excl     stream; every node a job touches is the job's alone
  constraints   stream; nodes carry their offer's family, architecture and machine type
                as properties, and each job has an RFC 31 constraint on them

    python3 bench/run.py --qmanager ../experiments/qmanager --out bench/results

Answers are compared job by job; the report counts and lists the ones that differ.
"""

import argparse
import csv
import json
import os
import re
import subprocess
import sys
import tempfile

import yaml

HERE = os.path.dirname(os.path.abspath(__file__))

# name, phase, mode, Fluxion policy, foldmatch flags, graph variant, constrained jobs
SCENARIOS = [
    ("allocate", "single", "allocate", "first", [], "plain", False),
    ("allocate", "stream", "allocate", "first", [], "plain", False),
    ("reserve", "stream", "reserve", "first", [], "plain", False),
    ("low", "stream", "allocate", "low", [], "plain", False),
    ("low-reserve", "stream", "reserve", "low", [], "plain", False),
    ("high", "stream", "allocate", "high", ["-policy", "high"], "plain", False),
    ("node-excl", "stream", "allocate", "firstnodex", ["-node-exclusive"], "plain", False),
    ("constraints", "stream", "allocate", "first", [], "props", True),
]
CONSTRAINTS = [
    {"properties": ["c7i"]},
    {"or": [{"properties": ["m7i"]}, {"properties": ["c6a"]}]},
    {"properties": ["x86_64", "^g6"]},
    {"not": [{"properties": ["arm64"]}]},
    {"properties": ["arm64"]},
    {"and": [{"properties": ["x86_64"]}, {"not": [{"properties": ["c7i", "^m7i"]}]}]},
]


def jobs_for(qmanager, phase, workdir, constrained):
    """[(id, json path)] in submission order."""
    out = []
    with open(os.path.join(qmanager, "jobspecs", "jobs.tsv"), encoding="utf-8") as handle:
        for row in csv.DictReader(handle, delimiter="\t"):
            source = os.path.join(qmanager, "jobspecs", "exact", row["id"] + ".yaml")
            if row["phase"] != phase or not os.path.exists(source):
                continue
            with open(source, encoding="utf-8") as y:
                spec = yaml.safe_load(y)
            if constrained:
                spec["attributes"]["system"]["constraints"] = CONSTRAINTS[len(out) % len(CONSTRAINTS)]
            target = os.path.join(workdir, f"{row['id']}{'-c' if constrained else ''}.json")
            with open(target, "w", encoding="utf-8") as j:
                json.dump(spec, j)
            out.append((row["id"], target))
    return out


def with_properties(graph, target):
    """Copy the graph with each node given its offer's family, architecture and machine type as properties."""
    with open(graph, encoding="utf-8") as handle:
        doc = json.load(handle)
    nodes = {n["id"]: n for n in doc["graph"]["nodes"]}
    parent = {e["target"]: e["source"] for e in doc["graph"]["edges"]}
    for n in doc["graph"]["nodes"]:
        if n["metadata"]["type"] != "node":
            continue
        up = n["id"]
        while up in parent and nodes[up]["metadata"]["type"] != "offer":
            up = parent[up]
        offer = nodes[up]["metadata"].get("properties") or {}
        n["metadata"]["properties"] = {offer[k]: "" for k in ("family", "architecture", "machine_type") if offer.get(k)}
    with open(target, "w", encoding="utf-8") as handle:
        json.dump(doc, handle)


def run_fluxion(graph, jobs, phase, mode, policy, filters):
    command = "allocate_orelse_reserve" if mode == "reserve" else "allocate_with_satisfiability"
    lines = []
    for n, (_, path) in enumerate(jobs, 1):
        lines.append(f"match {command} {path}")
        if phase == "single":
            lines.append(f"cancel {n}")
    lines.append("quit")
    run = subprocess.run(["/usr/bin/time", "-f", "RSS_KB=%M", "resource-query", "-L", graph, "-f", "jgf", "-S", "CA",
                          "-P", policy, "-d", "-e", "-p", filters],
                         input="\n".join(lines) + "\n", capture_output=True, text=True, check=False)
    text = run.stdout
    results = []
    # One block per match: "No matching resources found [Unsatisfiable request] JOBID ELAPSE"
    # or "JOBID RESOURCES=<ALLOCATED|RESERVED> SCHEDULED AT=<Now|t> ELAPSE".
    for block in re.finditer(r"(INFO: No matching resources found\n(?:INFO: Unsatisfiable request\n)?)?"
                             r"INFO: JOBID=(\d+)\n(?:INFO: RESOURCES=(\w+)\nINFO: SCHEDULED AT=(\w+)\n)?"
                             r"INFO: ELAPSE=([\d.]+)", text):
        failed, jobid, state, at, elapse = block.groups()
        if state:
            verdict, at = state.lower(), 0 if at == "Now" else int(at)
        elif mode == "reserve" or "Unsatisfiable" in failed:
            verdict, at = "unsatisfiable", 0
        else:
            verdict, at = "busy", 0
        results.append({"job": jobs[int(jobid) - 1][0], "verdict": verdict, "at": at, "ns": int(float(elapse) * 1e9)})
    if len(results) != len(jobs):
        sys.exit(f"resource-query answered {len(results)} of {len(jobs)} jobs\n{text[-2000:]}\n{run.stderr[-2000:]}")
    return {"load_seconds": float(re.search(r"Graph Load Time: ([\d.]+)", text).group(1)),
            "rss_mb": int(re.search(r"RSS_KB=(\d+)", run.stderr).group(1)) / 1024, "results": results}


def run_fold(binary, graph, jobs, phase, mode, flags, rounds, workdir):
    listing = os.path.join(workdir, "jobs.txt")
    with open(listing, "w", encoding="utf-8") as handle:
        handle.write("\n".join(path for _, path in jobs) + "\n")
    out = os.path.join(workdir, "fold.json")
    run = subprocess.run(["/usr/bin/time", "-f", "RSS_KB=%M", binary, "bench", "-graph", graph, "-jobs", listing,
                          "-phase", phase, "-mode", mode, "-rounds", str(rounds), "-out", out, *flags],
                         capture_output=True, text=True, check=False)
    if run.returncode:
        sys.exit(run.stderr[-2000:])
    with open(out, encoding="utf-8") as handle:
        report = json.load(handle)
    report["rss_mb"] = int(re.search(r"RSS_KB=(\d+)", run.stderr).group(1)) / 1024
    return report


def stats(results):
    ns = sorted(r["ns"] for r in results)
    pick = lambda q: ns[min(len(ns) - 1, int(q * len(ns)))] / 1e3
    return {"median_us": pick(0.5), "p95_us": pick(0.95), "max_us": ns[-1] / 1e3, "total_ms": sum(ns) / 1e6}


def tally(results):
    out = {}
    for r in results:
        out[r["verdict"]] = out.get(r["verdict"], 0) + 1
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--qmanager", required=True, help="experiments/qmanager: graphs*/exact.json and jobspecs/")
    ap.add_argument("--graphs", nargs="+", default=["graphs", "graphs-16", "graphs-64"])
    ap.add_argument("--binary", default=os.path.join(HERE, "..", "bin", "foldmatch"))
    ap.add_argument("--filters", default="ALL:core,ALL:node,ALL:gpu", help="Fluxion prune filters")
    ap.add_argument("--warm-rounds", type=int, default=5)
    ap.add_argument("--fluxion-runs", type=int, default=3, help="keep each job's fastest time over this many runs")
    ap.add_argument("--out", default=os.path.join(HERE, "results"))
    ap.add_argument("--scenarios", nargs="+", help="run only these; their rows replace the old ones in the summary")
    args = ap.parse_args()
    os.makedirs(args.out, exist_ok=True)

    rows = []
    with tempfile.TemporaryDirectory() as workdir:
        for name in args.graphs:
            plain = os.path.join(args.qmanager, name, "exact.json")
            if not os.path.exists(plain):
                continue
            variants = {"plain": plain}
            for scenario, phase, mode, policy, flags, variant, constrained in SCENARIOS:
                if args.scenarios and scenario not in args.scenarios:
                    continue
                if variant not in variants:
                    variants[variant] = os.path.join(workdir, f"{name}-{variant}.json")
                    with_properties(plain, variants[variant])
                graph = variants[variant]
                jobs = jobs_for(args.qmanager, phase, workdir, constrained)
                # Fluxion's times vary from run to run; give it its best: the fastest of
                # several runs for each job. Its answers must not vary.
                fluxion = run_fluxion(graph, jobs, phase, mode, policy, args.filters)
                for _ in range(args.fluxion_runs - 1):
                    again = run_fluxion(graph, jobs, phase, mode, policy, args.filters)
                    for a, b in zip(fluxion["results"], again["results"]):
                        if (a["verdict"], a["at"]) != (b["verdict"], b["at"]):
                            sys.exit(f"Fluxion changed its answer for {a['job']} between runs")
                        a["ns"] = min(a["ns"], b["ns"])
                # foldmatch cold: one run, first sight of every request (its slowest case).
                cold = run_fold(args.binary, graph, jobs, phase, mode, flags, 1, workdir)
                warm = run_fold(args.binary, graph, jobs, phase, mode, flags, args.warm_rounds, workdir)
                differ = [(a["job"], f"{a['verdict']}@{a['at']}", f"{b['verdict']}@{b['at']}")
                          for a, b in zip(fluxion["results"], cold["results"])
                          if (a["verdict"], a["at"]) != (b["verdict"], b["at"])]
                row = {"graph": name, "scenario": scenario, "phase": phase, "jobs": len(jobs),
                       "vertices": cold["vertices"], "distinct_nodes": cold["distinct_nodes"],
                       "distinct_nodes_after": cold["distinct_nodes_after"],
                       "timeline_moments": cold["max_timeline_moments"],
                       "fluxion_verdicts": tally(fluxion["results"]), "fold_verdicts": tally(cold["results"]),
                       "differ": differ,
                       "fluxion": {**stats(fluxion["results"]), "load_seconds": fluxion["load_seconds"],
                                   "rss_mb": fluxion["rss_mb"]},
                       "fold_cold": {**stats(cold["results"]), "load_seconds": cold["load_seconds"],
                                     "rss_mb": cold["rss_mb"], "heap_mb": cold["heap_mb"]},
                       "fold_warm": stats(warm["results"])}
                rows.append(row)
                with open(os.path.join(args.out, f"{name}-{scenario}-{phase}.json"), "w", encoding="utf-8") as handle:
                    json.dump({"summary": row, "fluxion": fluxion["results"], "fold": cold["results"],
                               "fold_warm": warm["results"]}, handle, indent=1)
                print(f"{name} {scenario} {phase}: {row['vertices']:,} -> {row['distinct_nodes']} distinct; differ "
                      f"{len(differ)}/{len(jobs)}; median {row['fluxion']['median_us']:.0f} vs "
                      f"{row['fold_cold']['median_us']:.0f} us; total {row['fluxion']['total_ms']:.1f} vs "
                      f"{row['fold_cold']['total_ms']:.2f} ms; {row['fluxion_verdicts']} vs {row['fold_verdicts']}",
                      flush=True)

    summary = os.path.join(args.out, "summary.json")
    if args.scenarios and os.path.exists(summary):
        with open(summary, encoding="utf-8") as handle:
            done = {(r["graph"], r["scenario"], r["phase"]) for r in rows}
            rows = [r for r in json.load(handle) if (r["graph"], r["scenario"], r["phase"]) not in done] + rows
        order = {name: i for i, (name, *_rest) in enumerate(SCENARIOS)}
        rows.sort(key=lambda r: (r["vertices"], order.get(r["scenario"], 99), r["phase"]))
    with open(summary, "w", encoding="utf-8") as handle:
        json.dump(rows, handle, indent=1)
    fmt = lambda us: f"{us / 1000:.1f} ms" if us >= 1000 else f"{us:.0f} us"
    lines = ["| vertices | scenario | phase | answers differ | engine | median | p95 | worst | all jobs | memory |",
             "|---|---|---|---|---|---|---|---|---|---|"]
    for r in rows:
        for label, key in (("Fluxion", "fluxion"), ("foldmatch, cold", "fold_cold"), ("foldmatch, warm", "fold_warm")):
            s = r[key]
            lines.append(f"| {r['vertices']:,} | {r['scenario']} | {r['phase']} | {len(r['differ'])} of {r['jobs']} | "
                         f"{label} | {fmt(s['median_us'])} | {fmt(s['p95_us'])} | {fmt(s['max_us'])} | "
                         f"{s['total_ms']:.2f} ms | " + (f"{s['rss_mb']:.0f} MB |" if "rss_mb" in s else "|"))
    with open(os.path.join(args.out, "summary.md"), "w", encoding="utf-8") as handle:
        handle.write("\n".join(lines) + "\n")
    for r in rows:
        if r["differ"]:
            print(r["graph"], r["scenario"], r["phase"], "differ:", r["differ"][:6])


if __name__ == "__main__":
    main()
