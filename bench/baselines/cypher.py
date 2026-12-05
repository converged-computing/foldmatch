"""Graph database baseline: LadybugDB, asked in Cypher over the graph as it is.

One vertex per node and per resource unit, one containment edge from a node to each of
its units, `free` a property of the unit. A request is a traversal: from every node to
its free units, counted per type. This is the natural way to put the question to a
property graph; no counts are kept on the side.
"""

import csv
import os
import tempfile

from .common import Unsupported, load_graph


class Cypher:
    name = "ladybug"

    def __init__(self, graph):
        import ladybug
        nodes, leaves, self.paths = load_graph(graph)
        self.types = sorted({t for _, _, t in leaves})
        self.dir = tempfile.mkdtemp(prefix="foldmatch-lbug-")
        self.db = ladybug.Database(os.path.join(self.dir, "graph.lbug"))
        self.conn = ladybug.Connection(self.db, num_threads=1)
        vertices, edges = os.path.join(self.dir, "v.csv"), os.path.join(self.dir, "e.csv")
        with open(vertices, "w", newline="", encoding="utf-8") as handle:
            out = csv.writer(handle)
            out.writerows((n, "node", 1, 0, 0) for n in nodes)
            out.writerows((i, t, 1, 0, 0) for i, _, t in leaves)
        with open(edges, "w", newline="", encoding="utf-8") as handle:
            csv.writer(handle).writerows((node, i) for i, node, _ in leaves)
        self.conn.execute("CREATE NODE TABLE V(id INT64 PRIMARY KEY, type STRING, free INT64, used INT64, taken INT64)")
        self.conn.execute("CREATE REL TABLE C(FROM V TO V)")
        self.conn.execute(f"COPY V FROM '{vertices}'")
        self.conn.execute(f"COPY C FROM '{edges}'")

    def rows(self, query, params=None):
        result = self.conn.execute(query, params or {})
        out = []
        while result.has_next():
            out.append(result.get_next())
        return out

    def counted(self, need, exclusive=False):
        """Cypher that yields each node open to the request with its free count of every asked type."""
        sums = ", ".join(f"sum(CASE WHEN r.type = '{t}' THEN 1 ELSE 0 END) AS c{i}" for i, t in enumerate(need))
        kinds = ", ".join(f"'{t}'" for t in need)
        where = " AND ".join(f"c{i} >= {k}" for i, k in enumerate(need.values()))
        open_ = "n.taken = 0" + (" AND n.used = 0" if exclusive else "")
        return (f"MATCH (n:V)-[:C]->(r:V) WHERE n.type = 'node' AND {open_} AND r.free = 1 AND r.type IN [{kinds}] "
                f"WITH n, {sums} WHERE {where} ")

    def take(self, node, need, bundles=1, exclusive=False):
        ids = [node] if exclusive else []
        for t, k in need.items():
            got = self.rows("MATCH (n:V)-[:C]->(r:V) WHERE n.id = $node AND r.type = $type AND r.free = 1 "
                            "WITH r ORDER BY r.id LIMIT $k SET r.free = 0 RETURN r.id",
                            {"node": node, "type": t, "k": k * bundles})
            ids += [g[0] for g in got]
        self.rows("MATCH (n:V) WHERE n.id = $node SET n.used = 1, n.taken = $taken",
                  {"node": node, "taken": int(exclusive)})
        return ids

    def allocate(self, wants):
        if any(t not in self.types for _, _, need, _ in wants for t in need):
            return None
        if len(wants) != 1:
            raise Unsupported("more than one top-level resource")  # no transaction to undo the first part
        form, count, need, exclusive = wants[0]
        if not need:
            raise Unsupported("a node or slot that asks for no units")
        if form == "nodes":
            rows = self.rows(self.counted(need, exclusive) + "RETURN n.id ORDER BY n.id LIMIT $count", {"count": count})
            plan = [(r[0], 1) for r in rows]
            left = count - len(rows)
        else:
            cols = ", ".join(f"c{i}" for i in range(len(need)))
            rows = self.rows(self.counted(need) + f"RETURN n.id, {cols} ORDER BY n.id")
            plan, left = [], count
            for row in rows:
                if left == 0:
                    break
                n = min(min(c // k for c, k in zip(row[1:], need.values())), left)
                plan.append((row[0], n))
                left -= n
        if left > 0:
            return None
        ids = []
        for node, n in plan:
            ids += self.take(node, need, n, exclusive)
        return ids
