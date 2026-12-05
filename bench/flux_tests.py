#!/usr/bin/env python3
"""Run flux-sched's own test jobspecs through Fluxion and foldmatch, one at a time.

For every JGF graph in flux-sched's test data and every test jobspec that asks only for
resource types the graph has, each engine is given the empty graph and that one job.
The answers and the vertices are compared (as in compare_sets.py) and tallied by where
the slot sits in the request, since that is what varies most between jobspecs.

    python3 bench/flux_tests.py --flux-sched /opt/flux-sched [--out bench/results-flux-tests.json]
"""

import argparse
import collections
import glob
import json
import os
import subprocess
import sys
import tempfile

import yaml

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import compare_sets as cs  # noqa: E402


def slot_paths(resources, prefix=()):
    """Where each slot sits: the types above it and the types directly inside it."""
    out = []
    for r in resources:
        here = prefix + (r["type"],)
        if r["type"] in ("slot", "xor_slot"):
            out.append(" > ".join(here) + " > " + ",".join(sorted(k["type"] for k in r.get("with", []))))
        out.extend(slot_paths(r.get("with", []), here))
    return out


def twins(held):
    """What a job holds with every vertex reduced to its own name: equal for two jobs
    that hold vertices of the same ids under different parents."""
    return sorted((path.rsplit("/", 1)[1], qty) for path, qty in cs.canonical(held))


def types(resources):
    out = set()
    for r in resources:
        if r["type"] not in ("slot", "xor_slot"):
            out.add(r["type"])
        out |= types(r.get("with", []))
    return out


def plain_counts(resources):
    return all(isinstance(r.get("count", 1), int) and plain_counts(r.get("with", [])) for r in resources)


SUBSYSTEM = ""  # the hierarchy to match in; "" is containment


def alternatives(resources):
    """Whether the request holds alternatives: xor_slot, or slots side by side.
    Fluxion reads those with its flexible traverser only."""
    kinds = [r["type"] for r in resources]
    return ("xor_slot" in kinds or (len(kinds) > 1 and set(kinds) == {"slot"})
            or any(alternatives(r.get("with", [])) for r in resources))


def fluxion_one(graph, job, policy, flexible=False):
    """compare_sets.fluxion_sets for one job, in the chosen subsystem and traverser."""
    if not SUBSYSTEM and not flexible:
        return cs.fluxion_sets(graph, [job], policy, "allocate").get(0)
    real = subprocess.run

    def run(cmd, **kw):
        if SUBSYSTEM:
            cmd = [{"CA": {"power": "PA"}[SUBSYSTEM]}.get(c, c) for c in cmd]
        if flexible and cmd[0] == "resource-query":
            cmd = cmd + ["-T", "flexible"]
        return real(cmd, **kw)
    subprocess.run = run
    try:
        return cs.fluxion_sets(graph, [job], policy, "allocate").get(0)
    finally:
        subprocess.run = real


def fold_one(binary, graph, job, work):
    listing, sets = os.path.join(work, "jobs.txt"), os.path.join(work, "sets.jsonl")
    with open(listing, "w", encoding="utf-8") as handle:
        handle.write(job + "\n")
    subprocess.run([binary, "bench", "-graph", graph, "-jobs", listing, "-phase", "stream", "-mode", "allocate",
                    "-policy", "first", "-hosts", "-subsystem", SUBSYSTEM, "-sets", sets, "-out", os.devnull], check=True, capture_output=True, text=True)
    with open(sets, encoding="utf-8") as handle:
        row = json.loads(handle.readline())
    held = set()
    for item in row["resources"]:
        path, qty = item.rsplit("[", 1)
        held.add((path, int(qty[:-1])))
    return ({"verdict": row["verdict"] if row["verdict"] in ("allocated", "reserved") else "none", "at": row["at"]}, held)


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--flux-sched", default="/opt/flux-sched")
    ap.add_argument("--policy", default="low", help="Fluxion policy; foldmatch runs first fit (the same order)")
    ap.add_argument("--binary", default=os.path.join(HERE, "..", "bin", "foldmatch"))
    ap.add_argument("--out", default=os.path.join(HERE, "results-flux-tests.json"))
    ap.add_argument("--subsystem", default="", choices=["", "power"],
                    help="match in this subsystem's hierarchy (Fluxion -S PA for power); only graphs that have it")
    args = ap.parse_args()
    global SUBSYSTEM
    SUBSYSTEM = args.subsystem
    data = os.path.join(args.flux_sched, "t", "data", "resource")

    specs = []
    for path in sorted(glob.glob(os.path.join(data, "jobspecs", "**", "*.yaml"), recursive=True)):
        if os.sep + "invalid" + os.sep in path:  # jobspecs meant to fail validation, which is not matching
            continue
        try:
            with open(path, encoding="utf-8") as handle:
                doc = yaml.safe_load(handle)
            resources = doc["resources"]
            specs.append((path, doc, types(resources), slot_paths(resources), plain_counts(resources)))
        except Exception:  # deliberately broken jobspecs are part of the test data
            continue

    rows = []
    with tempfile.TemporaryDirectory() as work:
        for graph in sorted(glob.glob(os.path.join(data, "jgfs", "*.json"))):
            with open(graph, encoding="utf-8") as handle:
                doc = json.load(handle)
            if "graph" not in doc:  # an R document wrapping a graph, not plain JGF
                continue
            have = {n["metadata"]["type"] for n in doc["graph"]["nodes"]
                    if not SUBSYSTEM or SUBSYSTEM in n["metadata"].get("paths", {})}
            if not have:
                continue
            for path, doc, want, slots, plain in specs:
                if not want <= have:
                    continue
                as_json = os.path.join(work, "job.json")
                with open(as_json, "w", encoding="utf-8") as handle:
                    json.dump(doc, handle)
                row = {"graph": os.path.basename(graph), "jobspec": os.path.relpath(path, data),
                       "slots": slots, "plain_counts": plain, "alternatives": alternatives(doc["resources"])}
                fluxion = fluxion_one(graph, path, args.policy, row["alternatives"])
                try:
                    fold = fold_one(args.binary, graph, as_json, work)
                except subprocess.CalledProcessError as err:
                    fold, row["foldmatch_error"] = None, err.stderr.strip()[-200:]
                if fluxion is None or fold is None:
                    row["result"] = "Fluxion gave no answer" if fluxion is None else "foldmatch failed"
                elif fluxion[0] != fold[0]:
                    row["result"] = f"answers differ: Fluxion {fluxion[0]['verdict']}, foldmatch {fold[0]['verdict']}"
                elif fluxion[0]["verdict"] == "none":
                    row["result"] = "same: neither places it"
                elif cs.canonical(fluxion[1]) == cs.canonical(fold[1]):
                    row["result"] = "same: same vertices"
                elif twins(fluxion[1]) == twins(fold[1]):
                    # Fluxion sorts candidates by score with an unstable sort, so which of two
                    # equal-scored vertices it takes (core0 of node0 or core0 of node1) is not
                    # a rule to follow.
                    row["result"] = "same: same ids, another vertex of equal score"
                else:
                    row["result"] = "placed by both, other vertices"
                rows.append(row)

    with open(args.out, "w", encoding="utf-8") as handle:
        json.dump(rows, handle, indent=1)
    total = collections.Counter(r["result"] for r in rows)
    print(f"{len(rows)} graph and jobspec pairs")
    for result, n in total.most_common():
        print(f"  {n:4d}  {result}")
    by_slot = collections.defaultdict(collections.Counter)
    for r in rows:
        for s in r["slots"] or ["(no slot)"]:
            by_slot[s]["same" if r["result"].startswith("same") else "differs"] += 1
    alt = collections.Counter(r["result"] for r in rows if r["alternatives"])
    print(f"of these, {sum(alt.values())} pairs ask for alternatives (Fluxion's flexible traverser):")
    for result, n in alt.most_common():
        print(f"  {n:4d}  {result}")
    print("by slot position (same / differs):")
    for s, c in sorted(by_slot.items(), key=lambda kv: -sum(kv[1].values())):
        print(f"  {c['same']:4d} {c['differs']:4d}  {s}")


if __name__ == "__main__":
    main()
