#!/usr/bin/env python3
"""What do more subsystems cost? Adds three to a benchmark graph and times the same
job stream with and without them.

The graph gets a network (switches of 32 nodes; half carry the property fabric=ib), a
software subsystem (30 packages, each installed on about 3 nodes in 10) and a power
subsystem that is one pool, a budget of 1 unit a node for 6 nodes in 10. The stream is
then run five ways:

    plain       the jobs as they are
    one mask    every job needs one package (30 different masks)
    two masks   the package, and a switch with fabric=ib
    pool        every job takes 1 unit of the power budget for each node it asks for
    views       the machine is loaded as two views, containment and network; every other
                job that asks for nodes is written against the network, as nodes on one
                switch

    python3 bench/subsystems.py --graph /tmp/flux-4.json --jobs /tmp/corpus/mixed.txt --out /tmp/subsystems
"""

import argparse
import json
import os
import random
import statistics
import subprocess
import time

HERE = os.path.dirname(os.path.abspath(__file__))
PACKAGES, PER_SWITCH = 30, 32


def extend(graph_path, out_path):
    with open(graph_path, encoding="utf-8") as handle:
        doc = json.load(handle)
    nodes, edges = doc["graph"]["nodes"], doc["graph"]["edges"]
    rng = random.Random(1)
    last = max(int(n["id"]) for n in nodes)
    root = next(n for n in nodes if n["metadata"]["paths"]["containment"].count("/") == 1)
    root["metadata"]["paths"]["network"] = "/" + root["metadata"]["name"]
    machines = [n for n in nodes if n["metadata"]["type"] == "node"]

    def vertex(kind, name, subsystem, **more):
        nonlocal last
        last += 1
        nodes.append({"id": str(last), "metadata": {"type": kind, "name": name, "id": last, "uniq_id": last,
                                                    "paths": {subsystem: "/" + name}, **more}})
        return str(last)

    def edge(a, b, subsystem):
        edges.append({"source": a, "target": b, "metadata": {"subsystem": subsystem}})

    for i in range(0, len(machines), PER_SWITCH):
        props = {"fabric": "ib"} if (i // PER_SWITCH) % 2 == 0 else {"fabric": "eth"}
        switch = vertex("switch", f"switch{i // PER_SWITCH}", "network", properties=props)
        edge(root["id"], switch, "network")
        for machine in machines[i:i + PER_SWITCH]:
            machine["metadata"]["paths"]["network"] = "/net/" + machine["metadata"]["name"]
            edge(switch, machine["id"], "network")
    for p in range(PACKAGES):
        package = vertex("package", f"pkg{p}", "software")
        for machine in machines:
            if rng.random() < 0.3:
                edge(package, machine["id"], "software")
    plant = vertex("plant", "plant", "power")
    edge(plant, vertex("budget", "budget", "power", size=len(machines) * 6 // 10), "power")
    with open(out_path, "w", encoding="utf-8") as handle:
        json.dump(doc, handle)
    return len(nodes), len(machines)


def asked_nodes(resources):
    """How many nodes the request names at its top (0 when it does not ask by node)."""
    return sum(r["count"] for r in resources if r["type"] == "node" and isinstance(r.get("count", 1), int))


def variants(jobs, out):
    """Write each variant's jobspecs and return {variant: listing file}."""
    made = {}
    for name in ("plain", "one mask", "two masks", "pool", "views"):
        folder = os.path.join(out, name.replace(" ", "-"))
        os.makedirs(folder, exist_ok=True)
        listing = os.path.join(out, name.replace(" ", "-") + ".txt")
        with open(listing, "w", encoding="utf-8") as index:
            for i, path in enumerate(jobs):
                with open(path, encoding="utf-8") as handle:
                    job = json.load(handle)
                system = job.setdefault("attributes", {}).setdefault("system", {})
                package = {"type": "package", "name": f"pkg{i % PACKAGES}", "with": [{"type": "node"}]}
                if name == "one mask":
                    system["requires"] = {"software": [package]}
                elif name == "two masks":
                    system["requires"] = {"software": [package], "network": [
                        {"type": "switch", "properties": ["fabric=ib"], "with": [{"type": "node"}]}]}
                elif name == "pool":
                    system["requires"] = {"power": [{"type": "budget", "take": max(asked_nodes(job["resources"]), 1)}]}
                elif name == "views" and i % 2 == 0 and asked_nodes(job["resources"]) and len(job["resources"]) == 1:
                    system["subsystem"] = "network"
                    job["resources"] = [{"type": "switch", "count": 1, "with": job["resources"]}]
                target = os.path.join(folder, os.path.basename(path))
                with open(target, "w", encoding="utf-8") as handle:
                    json.dump(job, handle)
                index.write(target + "\n")
        made[name] = listing
    return made


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--graph", required=True)
    ap.add_argument("--jobs", required=True, help="file listing jobspec files (JSON)")
    ap.add_argument("--out", required=True, help="working directory")
    ap.add_argument("--binary", default=os.path.join(HERE, "..", "bin", "foldmatch"))
    ap.add_argument("--repeat", type=int, default=3, help="runs of each variant; the fastest is reported")
    args = ap.parse_args()
    os.makedirs(args.out, exist_ok=True)
    graph = os.path.join(args.out, "graph.json")
    vertices, machines = extend(args.graph, graph)
    with open(args.jobs, encoding="utf-8") as handle:
        jobs = [line.strip() for line in handle if line.strip()]
    rows = []
    for name, listing in variants(jobs, args.out).items():
        best = None
        for _ in range(args.repeat):
            report = os.path.join(args.out, "report.json")
            cmd = [args.binary, "bench", "-graph", graph, "-jobs", listing, "-phase", "stream", "-mode", "reserve",
                   "-out", report]
            if name == "views":
                cmd += ["-views", "containment,network"]
            began = time.time()
            subprocess.run(cmd, check=True)
            wall = time.time() - began
            with open(report, encoding="utf-8") as handle:
                rep = json.load(handle)
            ns = sorted(r["ns"] for r in rep["results"])
            row = {"variant": name, "jobs": len(ns), "vertices": vertices, "nodes": machines,
                   "placed_now": sum(r["verdict"] == "allocated" for r in rep["results"]),
                   "reserved": sum(r["verdict"] == "reserved" for r in rep["results"]),
                   "never": sum(r["verdict"] == "unsatisfiable" for r in rep["results"]),
                   "median_us": statistics.median(ns) / 1e3, "p95_us": ns[int(len(ns) * 0.95)] / 1e3,
                   "max_ms": ns[-1] / 1e6, "all_jobs_s": sum(ns) / 1e9, "load_s": rep["load_seconds"], "wall_s": wall}
            if best is None or row["all_jobs_s"] < best["all_jobs_s"]:
                best = row
        rows.append(best)
        print(f"{name:10s} now {best['placed_now']:5d} later {best['reserved']:5d} never {best['never']:4d}  "
              f"median {best['median_us']:7.0f} us  p95 {best['p95_us']:8.0f} us  max {best['max_ms']:7.1f} ms  "
              f"all {best['all_jobs_s']:6.2f} s  load {best['load_s']:5.2f} s", flush=True)
    with open(os.path.join(args.out, "results.json"), "w", encoding="utf-8") as handle:
        json.dump(rows, handle, indent=1)


if __name__ == "__main__":
    main()
