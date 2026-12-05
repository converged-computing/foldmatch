"""Subgraph isomorphism baseline: VF2, as implemented in igraph.

The graph is each node joined to its resource units. A vertex's colour is its type, and
a unit that is taken (or a node closed to the request) gets a colour nothing asks for.
A request for one node with k units of each type is a star: a node vertex with one leaf
per unit. VF2 looks for that star in the graph with matching colours.

Only the one-node form is put to it. Several nodes would be a disconnected pattern, and
bundles packed over nodes are not one pattern at all.

VF2 has no notion of "enough": the leaves of one colour are interchangeable, and when a
star does not fit it may try their orderings one after another. So each request runs in
a worker process with a time limit; a request that runs out is counted and the worker
is started again from the current state.
"""

import multiprocessing as mp

from .common import Unsupported, load_graph

DEAD = 0
NODE = 1


def work(conn, n, edges, colours):
    import igraph
    graph = igraph.Graph(n=n, edges=edges, directed=False)
    while True:
        message = conn.recv()
        if message[0] == "set":
            for v, c in message[1]:
                colours[v] = c
            continue
        pattern_colours = message[1]
        pattern = igraph.Graph(n=len(pattern_colours), edges=[(0, i) for i in range(1, len(pattern_colours))])
        found, _, mapping = graph.subisomorphic_vf2(pattern, color1=colours, color2=pattern_colours,
                                                    return_mapping_21=True)
        conn.send(mapping if found else None)


class VF2:
    name = "vf2"
    timeout = 10.0

    def __init__(self, graph):
        nodes, leaves, paths = load_graph(graph)
        self.types = sorted({t for _, _, t in leaves})
        self.colour_of = {t: 2 + i for i, t in enumerate(self.types)}
        ids = nodes + [i for i, _, _ in leaves]
        self.index = {v: k for k, v in enumerate(ids)}
        self.ids = ids
        self.paths = paths
        self.edges = [(self.index[node], self.index[i]) for i, node, _ in leaves]
        self.colours = [NODE] * len(nodes) + [self.colour_of[t] for _, _, t in leaves]
        self.used = set()
        self.worker = None
        self.start()

    def start(self):
        self.parent, child = mp.Pipe()
        self.worker = mp.Process(target=work, args=(child, len(self.ids), self.edges, list(self.colours)), daemon=True)
        self.worker.start()

    def close(self):
        if self.worker:
            self.worker.kill()

    def allocate(self, wants):
        if len(wants) != 1 or wants[0][0] != "nodes" or wants[0][1] != 1 or not wants[0][2]:
            raise Unsupported("not one node with units")
        _, _, need, exclusive = wants[0]
        if exclusive:
            raise Unsupported("exclusive node")
        if any(t not in self.colour_of for t in need):
            return None
        pattern = [NODE] + [self.colour_of[t] for t, k in need.items() for _ in range(k)]
        self.parent.send(("match", pattern))
        if not self.parent.poll(self.timeout):
            self.worker.kill()
            self.worker.join()
            self.start()
            raise TimeoutError
        mapping = self.parent.recv()
        if mapping is None:
            return None
        taken = mapping[1:]
        for v in taken:
            self.colours[v] = DEAD
        self.parent.send(("set", [(v, DEAD) for v in taken]))
        return [self.ids[v] for v in taken]
