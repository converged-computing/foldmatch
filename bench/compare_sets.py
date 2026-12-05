#!/usr/bin/env python3
"""Compare which resources Fluxion and foldmatch give each job, vertex by vertex.

Runs the same jobs through both in stream mode and compares, per job, the answer, the
start time, and the set of vertices held exclusively, as containment paths. Fluxion
lists every vertex under an exclusive vertex and foldmatch lists the ones the request
named, so the comparison keeps, for each engine, the exclusive vertices that have no
exclusive ancestor, plus pool quantities.

    python3 bench/compare_sets.py --graph ../experiments/qmanager/graphs/exact.json \\
        --jobs jobs.txt --fluxion-policy first --fold-policy high [--mode reserve]
"""

import argparse
import json
import os
import re
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
LINE = re.compile(r"^\s+(-+)(.+)\[(\d+):([xs])\]$")
JOB = re.compile(r"INFO: JOBID=(\d+)")
STATE = re.compile(r"INFO: RESOURCES=(\w+)")
AT = re.compile(r"INFO: SCHEDULED AT=(\w+)")


def top_exclusive(paths):
    """Drop every path that has another path in the set as an ancestor."""
    keep = set(paths)
    return {p for p in keep if not any(p[:i] in keep for i in range(len(p)) if p[i] == "/" and i)}


def fluxion_sets(graph, jobs, policy, mode):
    command = "allocate_orelse_reserve" if mode == "reserve" else "allocate"
    lines = "\n".join(f"match {command} {j}" for j in jobs) + "\nquit\n"
    text = subprocess.run(["resource-query", "-L", graph, "-f", "jgf", "-S", "CA", "-P", policy, "-d"],
                          input=lines, capture_output=True, text=True, check=False).stdout
    out, pending, answer = {}, [], {}
    for raw in text.split("\n"):
        m = LINE.match(raw)
        if m:
            depth, name, qty, mark = len(m.group(1)) // 3, m.group(2), int(m.group(3)), m.group(4)
            kids = []
            while pending and pending[-1][0] > depth:
                kids.append(pending.pop())
            pending.append((depth, name, qty, mark, kids[::-1]))
            continue
        if raw.startswith("INFO: No matching"):
            answer = {"verdict": "none", "at": 0}
        if m := JOB.match(raw):
            answer["job"] = int(m.group(1)) - 1
        if m := STATE.match(raw):
            answer["verdict"] = m.group(1).lower()
        if m := AT.match(raw):
            answer["at"] = 0 if m.group(1) == "Now" else int(m.group(1))
        # A failed match ends at its JOBID line, a successful one at SCHEDULED AT.
        if "job" in answer and "at" in answer:
            held = set()

            def walk(item, prefix):
                _, name, qty, mark, kids = item
                path = prefix + "/" + name
                if mark == "x":
                    held.add((path, qty) if not kids else (path, 1))
                for k in kids:
                    walk(k, path)
            for item in pending:
                walk(item, "")
            pending = []
            out[answer.pop("job")] = (answer, held)
            answer = {}
    return out


def fold_sets(binary, graph, jobs, policy, mode, workdir):
    listing, sets = os.path.join(workdir, "jobs.txt"), os.path.join(workdir, "sets.jsonl")
    with open(listing, "w", encoding="utf-8") as handle:
        handle.write("\n".join(jobs) + "\n")
    subprocess.run([binary, "bench", "-graph", graph, "-jobs", listing, "-phase", "stream", "-mode", mode,
                    "-policy", policy, "-sets", sets, "-out", os.devnull], check=True)
    out = {}
    with open(sets, encoding="utf-8") as handle:
        for i, line in enumerate(handle):
            row = json.loads(line)
            held = set()
            for item in row["resources"]:
                path, qty = item.rsplit("[", 1)
                held.add((path, int(qty[:-1])))
            verdict = row["verdict"] if row["verdict"] in ("allocated", "reserved") else "none"
            out[i] = ({"verdict": verdict, "at": row["at"]}, held)
    return out


def canonical(held):
    paths = {p for p, _ in held}
    top = top_exclusive(paths)
    return {(p, q) for p, q in held if p in top}


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--graph", required=True)
    ap.add_argument("--jobs", required=True, help="file listing jobspec files (JSON)")
    ap.add_argument("--mode", default="allocate", choices=["allocate", "reserve"])
    ap.add_argument("--fluxion-policy", default="first")
    ap.add_argument("--fold-policy", default="high")
    ap.add_argument("--binary", default=os.path.join(HERE, "..", "bin", "foldmatch"))
    args = ap.parse_args()
    with open(args.jobs, encoding="utf-8") as handle:
        jobs = [line.strip() for line in handle if line.strip()]
    fluxion = fluxion_sets(args.graph, jobs, args.fluxion_policy, args.mode)
    with tempfile.TemporaryDirectory() as workdir:
        fold = fold_sets(args.binary, args.graph, jobs, args.fold_policy, args.mode, workdir)
    if len(fluxion) != len(jobs) or len(fold) != len(jobs):
        sys.exit(f"answers: Fluxion {len(fluxion)}, foldmatch {len(fold)}, jobs {len(jobs)}")
    answers = sets = placed = 0
    first = None
    for i in range(len(jobs)):
        (fa, fh), (ga, gh) = fluxion[i], fold[i]
        same_answer = fa == ga
        answers += same_answer
        if fa["verdict"] != "none" and ga["verdict"] != "none":
            placed += 1
            same_set = canonical(fh) == canonical(gh)
            sets += same_set
            if first is None and not (same_answer and same_set):
                first = (i, os.path.basename(jobs[i]), fa, ga, sorted(canonical(fh) - canonical(gh))[:4],
                         sorted(canonical(gh) - canonical(fh))[:4])
        elif first is None and not same_answer:
            first = (i, os.path.basename(jobs[i]), fa, ga, [], [])
    print(f"jobs {len(jobs)}: same answer and start time {answers}; placed by both {placed}, "
          f"of those on exactly the same vertices {sets}")
    if first:
        print("first difference:", first)


if __name__ == "__main__":
    main()
