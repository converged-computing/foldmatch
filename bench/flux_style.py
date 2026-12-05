#!/usr/bin/env python3
"""Rewrite an exact resource graph in the shape production Flux graphs have.

Fluxion and foldmatch read a request the same way only where the graph gives them no
room to differ. Two things in the cloud graphs do:

  sockets   Fluxion looks for a request's children among the direct children of the
            matched vertex, so `node > slot > core` finds nothing when cores sit under
            sockets. foldmatch looks at any depth.
  pools     Under a slot, Fluxion takes a pool vertex whole and needs one vertex big
            enough per slot (a 16 GB request takes a 96 GB memory vertex). foldmatch
            takes the 16 and leaves 80 for the next job.

This script removes both: a node's cores, GPUs and other devices become its direct
children, and each memory pool of S GB becomes S memory vertices of 1 GB. In that graph
`memory: 16` means 16 vertices to both engines, as `core: 16` does. Vertices other than
memory keep their type, size and properties.

    python3 bench/flux_style.py exact.json flux-style.json
"""

import json
import sys


def main():
    source, target = sys.argv[1], sys.argv[2]
    with open(source, encoding="utf-8") as handle:
        graph = json.load(handle)["graph"]
    meta = {n["id"]: n["metadata"] for n in graph["nodes"]}
    kids = {}
    has_parent = set()
    for e in graph["edges"]:
        kids.setdefault(e["source"], []).append(e["target"])
        has_parent.add(e["target"])
    root = next(n["id"] for n in graph["nodes"] if n["id"] not in has_parent)

    nodes, edges, counters = [], [], {}

    def emit(m, parent, parent_path, local):
        uid = len(nodes)
        name = f"{m['basename']}{local}" if local is not None else m["name"]
        path = f"{parent_path}/{name}"
        out = {k: v for k, v in m.items() if k not in ("paths", "name", "id", "uniq_id")}
        # id is what Fluxion's low and high policies order by. Numbering it in file order
        # makes "lowest id first" mean the same thing at every level, with no ties
        # between the core0 of one node and the core0 of another.
        out.update({"name": name, "id": uid, "uniq_id": uid,
                    "paths": {"containment": path}})
        nodes.append({"id": str(uid), "metadata": out})
        if parent is not None:
            edges.append({"source": str(parent), "target": str(uid), "metadata": {"subsystem": "containment"}})
        return uid, path

    def walk(vid, parent, parent_path, in_node):
        """Copy vid under parent. Inside a node, sockets vanish and their children move up."""
        m = meta[vid]
        if in_node is not None and m["type"] == "socket":
            for k in kids.get(vid, []):
                walk(k, parent, parent_path, in_node)
            return
        if in_node is not None and m["type"] == "memory":
            for _ in range(int(m["size"])):
                local = in_node.setdefault("memory", 0)
                in_node["memory"] += 1
                emit({**m, "size": 1}, parent, parent_path, local)
            return
        local = None
        if in_node is not None:  # renumber within the node: two sockets both had a core0
            local = in_node.setdefault(m["type"], 0)
            in_node[m["type"]] += 1
        uid, path = emit(m, parent, parent_path, local)
        inside = {} if m["type"] == "node" else in_node
        for k in kids.get(vid, []):
            walk(k, uid, path, inside)

    sys.setrecursionlimit(10000)
    walk(root, None, "", None)
    with open(target, "w", encoding="utf-8") as handle:
        json.dump({"graph": {"nodes": nodes, "edges": edges}}, handle)
    types = {}
    for n in nodes:
        types[n["metadata"]["type"]] = types.get(n["metadata"]["type"], 0) + 1
    print(f"{len(graph['nodes']):,} vertices -> {len(nodes):,}:", dict(sorted(types.items(), key=lambda kv: -kv[1])[:6]))


if __name__ == "__main__":
    main()
