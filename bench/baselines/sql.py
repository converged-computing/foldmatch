"""Relational baselines: SQLite and DuckDB, the same SQL.

Two tables. `res` has one row per resource unit under a node (id, node, type, free).
`nodefree` has one row per node with its free count of each type, kept up to date on
every allocation: the materialized aggregate a database designer would add, since
without it every request re-counts every node. `variant="scan"` leaves it out and
counts with GROUP BY each time, for contrast.
"""

from .common import load_graph


class SQL:
    def __init__(self, graph, engine="sqlite", variant="counts"):
        self.name = f"{engine}-{variant}" if variant != "counts" else engine
        self.variant = variant
        nodes, leaves, self.paths = load_graph(graph)
        self.types = sorted({t for _, _, t in leaves})
        if engine == "sqlite":
            import sqlite3
            self.db = sqlite3.connect(":memory:", isolation_level=None)
            self.least = "MIN"
        else:
            import duckdb
            self.db = duckdb.connect(":memory:")
            self.db.execute("SET threads TO 1")  # the queries are small; more threads cost more than they save
            self.least = "LEAST"
        x = self.db.execute
        x("CREATE TABLE res (id BIGINT PRIMARY KEY, node BIGINT, type VARCHAR, free INTEGER)")
        self.db.executemany("INSERT INTO res VALUES (?, ?, ?, 1)", leaves)
        x("CREATE INDEX res_pick ON res (node, type, free, id)")
        counts = {n: dict.fromkeys(self.types, 0) for n in nodes}
        for _, node, t in leaves:
            counts[node][t] += 1
        cols = ", ".join(f'"{t}" INTEGER' for t in self.types)
        x(f"CREATE TABLE nodefree (node BIGINT PRIMARY KEY, {cols})")
        self.db.executemany(f"INSERT INTO nodefree VALUES (?{', ?' * len(self.types)})",
                            [(n, *(counts[n][t] for t in self.types)) for n in nodes])
        x("CREATE TABLE nodeflag (node BIGINT PRIMARY KEY, used INTEGER, taken INTEGER)")
        self.db.executemany("INSERT INTO nodeflag VALUES (?, 0, 0)", [(n,) for n in nodes])

    def source(self, exclusive):
        """Nodes open to this request with their free counts: from the kept table, or counted over every unit."""
        counts = "nodefree"
        if self.variant != "counts":
            sums = ", ".join(f"SUM(CASE WHEN type = '{t}' AND free = 1 THEN 1 ELSE 0 END) AS \"{t}\""
                             for t in self.types)
            counts = f"(SELECT node, {sums} FROM res GROUP BY node)"
        return (f"{counts} AS c JOIN nodeflag AS f ON f.node = c.node WHERE f.taken = 0"
                + (" AND f.used = 0" if exclusive else ""))

    def take(self, node, need, bundles=1, exclusive=False):
        ids = [node] if exclusive else []
        for t, k in need.items():
            rows = self.db.execute(
                "UPDATE res SET free = 0 WHERE id IN (SELECT id FROM res WHERE node = ? AND type = ? AND free = 1 "
                "ORDER BY id LIMIT ?) RETURNING id", (node, t, k * bundles)).fetchall()
            ids += [r[0] for r in rows]
            self.db.execute(f'UPDATE nodefree SET "{t}" = "{t}" - ? WHERE node = ?', (k * bundles, node))
        self.db.execute("UPDATE nodeflag SET used = 1, taken = ? WHERE node = ?", (int(exclusive), node))
        return ids

    def allocate(self, wants):
        """Vertex ids given to the job, or None when it does not fit now."""
        if any(t not in self.types for _, _, need, _ in wants for t in need):
            return None
        self.db.execute("BEGIN")
        ids = []
        for form, count, need, exclusive in wants:
            where = "".join(f' AND c."{t}" >= {k}' for t, k in need.items())
            if form == "nodes":
                rows = self.db.execute(f"SELECT c.node FROM {self.source(exclusive)}{where} ORDER BY c.node LIMIT ?",
                                       (count,)).fetchall()
                if len(rows) < count:
                    self.db.execute("ROLLBACK")
                    return None
                for (node,) in rows:
                    ids += self.take(node, need, exclusive=exclusive)
                continue
            if not need:
                self.db.execute("ROLLBACK")
                return None
            fit = ", ".join(f'c."{t}" / {k}' for t, k in need.items())
            fit = f"{self.least}({fit})" if len(need) > 1 else fit
            cursor = self.db.execute(f"SELECT c.node, {fit} FROM {self.source(False)}{where} ORDER BY c.node")
            plan, left = [], count
            while left > 0:
                row = cursor.fetchone()
                if row is None:
                    break
                n = min(int(row[1]), left)
                plan.append((row[0], n))
                left -= n
            if left > 0:
                self.db.execute("ROLLBACK")
                return None
            for node, n in plan:
                ids += self.take(node, need, n)
        self.db.execute("COMMIT")
        return ids
