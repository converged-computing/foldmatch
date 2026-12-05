#!/usr/bin/env python3
"""Build a workload of real request shapes from the two harvested corpora.

Draws jobs uniformly at random from the per-script shapes of jobscript-harvester and
the per-workload shapes of the Kubernetes manifest harvester (so a shape appears as
often as people ask for it), and writes each as a jobspec file both engines can read,
plus a list file in submission order with the two sources interleaved.

A Kubernetes workload becomes one job per pod, each written node[1] > slot[1] > what
the pod asks for. That is how Kubernetes schedules, pod by pod, and it is the only form
that says what a pod needs: everything on one node, with other pods free to share that
node. (The harvested shape is a top-level slot per role, which lets an engine build one
pod's cores from several nodes.) A workload with more than --max-pods pods is left out
and counted; such counts are template leftovers, not requests.

Jobscripts are used as harvested: a top-level slot is what `flux submit -n` writes.

Two more things are changed, and nothing else:
  memory    the corpora count MiB; the resource graph's memory pools are in GB, so a
            request is rounded up to whole GB
  duration  a job with no run time gets --default-duration (Kubernetes workloads have
            none but for 1.7%; 15% of jobscripts do not say)

    python3 bench/corpus.py --jobscripts <jobscript-harvester>/experiments/shapes/data/shapes.csv.gz \\
        --manifests <harvester>/experiments/shapes/data/shapes.csv.gz --out /tmp/corpus --n 1000
"""

import argparse
import csv
import gzip
import json
import math
import os
import random


def sample(path, n, rng):
    """n rows that have a jobspec, uniformly (reservoir sampling)."""
    kept, seen = [], 0
    with gzip.open(path, "rt", encoding="utf-8", newline="") as handle:
        for row in csv.DictReader(handle):
            if not row["jobspec"]:
                continue
            seen += 1
            item = (row["blob_sha"], row["jobspec"])
            if len(kept) < n:
                kept.append(item)
            elif (j := rng.randrange(seen)) < n:
                kept[j] = item
    return kept, seen


def adapt(spec, default_duration):
    def walk(vertex):
        if vertex["type"] == "memory":
            vertex["count"] = max(1, math.ceil(vertex["count"] / 1024))
            vertex.pop("unit", None)
        for kid in vertex.get("with", []):
            walk(kid)
    for vertex in spec["resources"]:
        walk(vertex)
    system = spec.setdefault("attributes", {}).setdefault("system", {})
    if not system.get("duration"):
        system["duration"] = default_duration
    for task in spec.get("tasks", []):
        if not task.get("command"):
            task["command"] = ["app"]
    return spec


def pods(spec, default_duration):
    """One jobspec per pod of a Kubernetes workload shape, as (role, replica, jobspec)."""
    spec = adapt(spec, default_duration)
    out = []
    for role, slot in enumerate(spec["resources"]):
        one = {"version": spec.get("version", 9999), "attributes": spec["attributes"],
               "resources": [{"type": "node", "count": 1, "with": [
                   {"type": "slot", "count": 1, "label": "task", "with": slot["with"]}]}],
               "tasks": [{"command": ["app"], "slot": "task", "count": {"per_slot": 1}}]}
        out += [(role, replica, one) for replica in range(slot["count"])]
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--jobscripts", required=True)
    ap.add_argument("--manifests", required=True)
    ap.add_argument("--out", required=True)
    ap.add_argument("--n", type=int, default=1000, help="jobs from each corpus")
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--default-duration", type=int, default=3600)
    ap.add_argument("--max-pods", type=int, default=1000)
    args = ap.parse_args()
    csv.field_size_limit(1 << 24)
    rng = random.Random(args.seed)
    os.makedirs(args.out, exist_ok=True)

    sources = {}
    for name, path in (("hpc", args.jobscripts), ("k8s", args.manifests)):
        rows, seen = sample(path, args.n, rng)
        rng.shuffle(rows)
        sources[name] = rows
        print(f"{name}: {len(rows)} of {seen:,} shapes")
    listing = {name: [] for name in ("hpc", "k8s", "mixed")}
    dropped = 0

    def write(name, stem, spec):
        target = os.path.join(args.out, stem + ".json")
        with open(target, "w", encoding="utf-8") as handle:
            json.dump(spec, handle)
        listing[name].append(target)
        listing["mixed"].append(target)

    for i in range(args.n):
        if i < len(sources["hpc"]):
            sha, text = sources["hpc"][i]
            write("hpc", f"hpc-{i:05d}-{sha[:10]}", adapt(json.loads(text), args.default_duration))
        if i < len(sources["k8s"]):
            sha, text = sources["k8s"][i]
            spec = json.loads(text)
            if sum(slot["count"] for slot in spec["resources"]) > args.max_pods:
                dropped += 1
                continue
            for role, replica, one in pods(spec, args.default_duration):
                write("k8s", f"k8s-{i:05d}-{sha[:10]}-r{role}-p{replica}", one)
    print(f"k8s: {len(listing['k8s'])} pods from {len(sources['k8s']) - dropped} workloads; "
          f"{dropped} workloads over {args.max_pods} pods left out")
    for name, paths in listing.items():
        with open(os.path.join(args.out, f"{name}.txt"), "w", encoding="utf-8") as handle:
            handle.write("\n".join(paths) + "\n")


if __name__ == "__main__":
    main()
