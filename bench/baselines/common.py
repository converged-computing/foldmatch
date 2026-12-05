"""What every baseline engine shares: the graph as rows, and a request as plain numbers.

The race is the allocate-now stream on a Flux-style graph (bench/flux_style.py), where a
node's cores, GPUs and memory units are its direct children. A request from the corpora
then has one of two forms, and each engine is asked the same two questions:

  on nodes   node[N] > slot[S] > {type: k}    N nodes, lowest id first, that each have
                                              S*k free units of every type; from each,
                                              the S*k lowest free units of each type
  anywhere   slot[S] > {type: k}              S bundles, each on one node, packed onto
                                              nodes in id order; a node holds as many
                                              bundles as its scarcest type allows

A node may be asked for exclusively (`exclusive: true`, Slurm's --exclusive): it must
then be untouched, and nothing else may use it afterwards. Each engine keeps two flags
per node for that, `used` and `taken`.

"Lowest first" is the order foldmatch and Fluxion's `low` policy use, so an engine that
answers these correctly gives the same vertices they do.
"""

import json


class Unsupported(Exception):
    """A request form outside the two the race covers."""


def load_graph(path):
    """(nodes, leaves, paths): node ids in file order, (id, node id, type) per direct child, path by id."""
    with open(path, encoding="utf-8") as handle:
        graph = json.load(handle)["graph"]
    meta = {int(n["id"]): n["metadata"] for n in graph["nodes"]}
    nodes = sorted(i for i, m in meta.items() if m["type"] == "node")
    is_node = set(nodes)
    leaves = sorted((int(e["target"]), int(e["source"]), meta[int(e["target"])]["type"])
                    for e in graph["edges"] if int(e["source"]) in is_node)
    paths = {i: m["paths"]["containment"] for i, m in meta.items()}
    return nodes, leaves, paths


def demands(slot):
    out = {}
    for r in slot.get("with", []):
        if r.get("with"):
            raise Unsupported(f"{r['type']} with children under a slot")
        out[r["type"]] = out.get(r["type"], 0) + int(r["count"])
    return out


def normalize(text):
    """A jobspec as a list of wants: (form, count, {type: units}, exclusive), form "nodes" or "bundles"."""
    wants = []
    for top in json.loads(text)["resources"]:
        if top["type"] == "slot":
            wants.append(("bundles", int(top["count"]), demands(top), False))
        elif top["type"] == "node":
            per_node = {}
            for slot in top.get("with", []):
                if slot["type"] != "slot":
                    raise Unsupported(f"{slot['type']} directly under a node")
                for t, k in demands(slot).items():
                    per_node[t] = per_node.get(t, 0) + k * int(slot["count"])
            wants.append(("nodes", int(top["count"]), per_node, bool(top.get("exclusive"))))
        else:
            raise Unsupported(f"top-level {top['type']}")
    return wants
