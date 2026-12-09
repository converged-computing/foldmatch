# foldmatch

[![DOI](https://zenodo.org/badge/github/1484941636.svg)](https://doi.org/10.5281/zenodo.25023417)

Matches jobspecs against a resource graph by folding the graph first.

A resource graph is a containment tree: site, zone, node, socket, core. Almost all of it
is repetition: a thousand nodes of one machine type are a thousand copies of one subtree.
A scheduler that walks the graph vertex by vertex, as Fluxion does, pays for every copy.
foldmatch pays for each distinct subtree once.

## How it works

1. **Fold.** Each distinct subtree is stored once (hash-consing), and the children of a
   vertex are written as runs: "this subtree, 1,000 times". The folded graph is a DAG as
   large as the number of distinct subtrees. A 419,268-vertex graph of AWS instance types
   folds to 209.
2. **Stay folded while jobs run.** Nodes are never edited. An allocation builds a new
   root that shares everything it did not touch, and the new subtrees are hash-consed
   too: "a node with 4 of 16 cores taken" is one state, however many nodes are in it.
   Draining 400 identical nodes builds the drained state once and writes one run of 400.
3. **Remember every answer.** Because a node never changes, "how many units of this
   request fit under this subtree" has one answer for ever. It is computed once per
   (request subtree, graph subtree) pair. Requests are hash-consed the same way, so jobs
   that share a shape share the answers. A match is a walk over runs with table lookups.
4. **Keep identity.** Runs are ordered, so a child's ordinal says which vertex of the
   exact graph it is. A job's record is a tree of ordinal ranges, and cancelling it gives
   the resources back to exactly those vertices, whatever other jobs did around it.
   When every job is cancelled the graph is, pointer for pointer, the one it started as.
5. **Forget what is out of use.** A stored subtree is needed only while the empty
   graph or a state on the schedule contains it. The rest is dropped, with its
   remembered answers, whenever the store has grown fourfold.
6. **Time is a list of roots.** The schedule is a list of moments at which the state
   changes, each with its root; roots share structure, and equal neighbours merge. What
   is free for a whole time window is the *meet* of the roots in it (free in the meet
   only if free in every one), itself a hash-consed node whose answers are remembered.
   A job that cannot start now is tried at each later moment and reserved at the first
   that works.

## What it supports

| | |
|---|---|
| Requests | RFC 14 jobspec resources: nested vertices with counts and count ranges, `slot`, slots side by side as alternatives, `xor_slot`, `exclusive: true`, pools taken in part (memory in GB) |
| Subsystems | match in any one hierarchy of the graph file; ask others where a job may run (`requires`); take from their pools (`take`); several hierarchies as views of one machine (`-views`) |
| Time | `attributes.system.duration`; allocate now, or allocate-or-reserve at the earliest start; cancel; "could this ever run" |
| Constraints | RFC 31 `properties`, `and`, `or`, `not` (with `^name` for absent), and with `-hosts` also `hostlist` and `ranks`; tested at node vertices as in Fluxion |
| Policies | first/low (lowest children first), high, and node-exclusive |
| Output | the resource set as containment paths with quantities |

The matching rules are Fluxion's, found by testing it (`bench/` has the probes):

- A request vertex below another matches among the **direct children** of the vertex
  its parent matched. `node > slot > core` finds cores that are children of the node,
  not cores under a socket under the node.
- A slot is virtual and bundles what one task gets. Below a matched vertex, its bundles
  are made of that vertex's direct children. At the top of a request it is **anchored**:
  each bundle is made of the direct children of one vertex somewhere in the graph, so a
  task's cores and memory are never gathered from two nodes.
- A request vertex at the top of a request matches at any depth.
- Everything under a slot is held exclusively; everything above it is shared.

- Under a slot a pool vertex is taken whole: a 16 GB request takes a 96 GB memory
  vertex, and a request bigger than one vertex takes as many whole vertices as it needs.
- Selection is by id (see "Against flux-sched's own test jobspecs" below).

## Checked against

- **An exact-tree reference.** `go test ./...` runs random streams of allocations,
  reservations and cancellations, under both policies and with constraints and
  exclusive requests, on the folded graph and on a plain tree with one object per
  vertex and no sharing. It requires the same verdict and start time at every step and
  the identical state at several moments after every step.
- **Fluxion.** `bench/run.py` gives both the same graph file and the same jobspecs and
  compares verdicts job by job.

## Benchmark against Fluxion

```bash
go build -o bin/foldmatch ./cmd/foldmatch
python3 bench/run.py --qmanager ../experiments/qmanager     # bench/results/
```

`experiments/qmanager` (the graphs, jobspecs and Fluxion harness) is in the [cloud-topology](https://github.com/converged-computing/cloud-topology) repository; pass its path with `--qmanager`.

Both engines read the same exact graph file and the same jobspec files (JSON) in the
same order. Fluxion runs as `resource-query`, its matcher alone in one process with its
own per-match timer (flux-sched in this container, prune filters
`ALL:core,ALL:node,ALL:gpu`). That timer covers parsing the jobspec, matching and
writing the resource set, and foldmatch's timer covers the same three things. Fluxion
is run three times and each job keeps its fastest time; foldmatch is run once, cold, so
every request is one it has not seen.

The graphs are seven AWS families at nine sizes in us-east-1 with 4, 16 and 64 nodes
per offer. The workload is the scheduling fidelity set of `experiments/qmanager`: 33
single jobs, each on an empty graph, and a stream of 200 whose allocations are kept.

| Scenario | Fluxion | foldmatch |
|---|---|---|
| allocate | policy `first`, `match allocate_with_satisfiability` | first fit; "could it ever" when it cannot start |
| reserve | policy `first`, `match allocate_orelse_reserve` | `-mode reserve` |
| low, low-reserve | policy `low` (lowest id first), without and with reservations | first fit, which is the same order |
| high | policy `high` | `-policy high` |
| node-excl | policy `firstnodex` | `-node-exclusive` |
| constraints | policy `first`; nodes carry their offer's family, architecture and machine type as properties and each job has an RFC 31 constraint | the same graph and jobs |

Measured 2026-12-02 in the devcontainer.

| vertices | scenario | answers that differ | Fluxion median | foldmatch median | Fluxion p95 | foldmatch p95 | Fluxion all jobs | foldmatch all jobs |
|---|---|---|---|---|---|---|---|---|
| 32,828 | allocate (single jobs) | 1 of 33 | 328 us | 37 us | 23.3 ms | 81 us | 81.4 ms | 1.3 ms |
| 32,828 | allocate | 0 of 200 | 272 us | 28 us | 10.9 ms | 121 us | 317.0 ms | 8.7 ms |
| 32,828 | reserve | 0 of 200 | 287 us | 28 us | 27.4 ms | 132 us | 538.3 ms | 8.5 ms |
| 32,828 | low | 0 of 200 | 15.3 ms | 27 us | 34.5 ms | 112 us | 2.7 s | 8.8 ms |
| 32,828 | low-reserve | 0 of 200 | 15.0 ms | 27 us | 51.5 ms | 115 us | 2.9 s | 8.5 ms |
| 32,828 | high | 0 of 200 | 15.4 ms | 32 us | 34.2 ms | 101 us | 2.7 s | 8.1 ms |
| 32,828 | node-excl | 0 of 200 | 262 us | 27 us | 11.2 ms | 113 us | 310.0 ms | 8.4 ms |
| 32,828 | constraints | 0 of 200 | 285 us | 34 us | 6.8 ms | 158 us | 216.4 ms | 11.5 ms |
| 115,196 | allocate (single jobs) | 1 of 33 | 390 us | 39 us | 79.2 ms | 73 us | 264.3 ms | 1.4 ms |
| 115,196 | allocate | 0 of 200 | 334 us | 26 us | 46.4 ms | 61 us | 1.0 s | 6.8 ms |
| 115,196 | reserve | 0 of 200 | 346 us | 30 us | 91.6 ms | 85 us | 1.7 s | 8.4 ms |
| 115,196 | low | 0 of 200 | 72.1 ms | 27 us | 145.0 ms | 67 us | 12.3 s | 7.1 ms |
| 115,196 | low-reserve | 0 of 200 | 72.5 ms | 27 us | 218.0 ms | 63 us | 13.5 s | 6.5 ms |
| 115,196 | high | 0 of 200 | 73.5 ms | 26 us | 148.9 ms | 73 us | 12.5 s | 6.5 ms |
| 115,196 | node-excl | 0 of 200 | 439 us | 26 us | 46.1 ms | 72 us | 1.0 s | 6.7 ms |
| 115,196 | constraints | 0 of 200 | 413 us | 35 us | 27.6 ms | 117 us | 724.4 ms | 8.6 ms |
| 419,268 | allocate (single jobs) | 1 of 33 | 1.1 ms | 39 us | 286.1 ms | 84 us | 994.3 ms | 1.6 ms |
| 419,268 | allocate | 0 of 200 | 393 us | 26 us | 171.8 ms | 46 us | 3.6 s | 5.5 ms |
| 419,268 | reserve | 0 of 200 | 351 us | 27 us | 338.0 ms | 53 us | 6.0 s | 6.0 ms |
| 419,268 | low | 0 of 200 | 286.9 ms | 26 us | 550.8 ms | 54 us | 48.2 s | 5.8 ms |
| 419,268 | low-reserve | 0 of 200 | 297.3 ms | 29 us | 847.6 ms | 52 us | 54.5 s | 6.5 ms |
| 419,268 | high | 0 of 200 | 305.1 ms | 26 us | 589.8 ms | 50 us | 51.4 s | 5.6 ms |
| 419,268 | node-excl | 0 of 200 | 760 us | 25 us | 181.1 ms | 48 us | 3.8 s | 5.6 ms |
| 419,268 | constraints | 0 of 200 | 694 us | 34 us | 108.1 ms | 64 us | 2.6 s | 7.4 ms |

- **Answers agree on every job in every scenario at every size**, start times of
  reservations included, with one exception: a job asking for a `pd_ssd` pool, a type
  this graph does not have. Fluxion returns an error and foldmatch says unsatisfiable.
- **Fluxion's cost grows with the graph; foldmatch's does not.** All three graphs fold
  to the same 209 distinct subtrees (233 with node properties), because more nodes of
  an offer are more copies. foldmatch's median is 25 to 42 us at every size.
- **Against Fluxion's fastest policy (`first`)** a typical match is about 10 to 15
  times faster and the whole stream several hundred times faster, because Fluxion's
  slow matches walk the exact graph and foldmatch has none.
- **Against the policies that make the same choices (`low`, `high`)**, which score
  every candidate, a typical match is three to four orders of magnitude faster.
- **Warm.** Replaying a phase with the tables kept, foldmatch's median is 13 to 20 us
  (`bench/results/summary.md`).
- **Memory.** Fluxion holds 272 MB, 748 MB and 2.7 GB. foldmatch holds 1.4, 3.9 and
  13 MB once loaded, vertex names included; its peak while reading the graph file is
  37, 126 and 459 MB, because it parses the same exact JSON file before folding it.

### Which vertices, not only which answer

`bench/compare_sets.py` compares the two engines' resource sets vertex by vertex.
Fluxion's `first` does not visit children in a fixed order: it visits untouched
subtrees first and re-sorts touched ones by what they have left, so under `first` the
two engines give the same answers on the 200-job stream but put only 2 of 154 placed
jobs on the same vertices, and on a long, nearly full stream the answers drift apart
too (24 of 1,000 jobs). Fluxion's `low` and `high` visit in a fixed order, and under
those the two are identical:

| workload (smallest graph) | same answer and start time | placed by both | on exactly the same vertices |
|---|---|---|---|
| 200-job stream, allocate, low and high | 200 of 200 | 154 | 154 |
| 200-job stream repeated 5 times, reserve, low and high | 1,000 of 1,000 | 895 | 895 |

### Real request shapes

```bash
python3 bench/corpus.py --jobscripts <jobscript-harvester>/experiments/shapes/data/shapes.csv.gz \
    --manifests <harvester>/experiments/shapes/data/shapes.csv.gz --out /tmp/corpus --n 1000
python3 bench/flux_style.py ../experiments/qmanager/graphs/exact.json /tmp/flux-4.json
python3 bench/compare_sets.py --graph /tmp/flux-4.json --jobs /tmp/corpus/mixed.txt --mode reserve \
    --fluxion-policy low --fold-policy first
python3 bench/corpus_race.py --graph /tmp/flux-4.json --jobs /tmp/corpus/hpc.txt /tmp/corpus/k8s.txt /tmp/corpus/mixed.txt
```

The workload is 1,000 jobscript shapes and 1,000 Kubernetes workloads drawn at random
from the two harvested corpora, so a shape appears as often as people ask for it. A
Kubernetes workload becomes one job per pod, `node[1] > slot[1] > (what the pod asks
for)`: 1,636 pods. Every job is submitted at time 0 with allocate-or-reserve. The graph
is the same AWS fleet rewritten the way production Flux graphs are shaped
(`bench/flux_style.py`): cores, GPUs and memory are children of the node, and memory is
1 GB unit vertices, so both engines read `memory: 16` as 16 vertices.

Under the same selection order the two engines agree on everything:

| workload | same answer and start time | placed by both | on exactly the same vertices |
|---|---|---|---|
| 1,000 jobscript shapes | 1,000 of 1,000 | 967 | 967 |
| 1,636 Kubernetes pods | 1,636 of 1,636 | 1,527 | 1,527 |
| both, interleaved (low, and again with high) | 2,636 of 2,636 | 2,494 | 2,494 |

Timing, one run each, foldmatch cold (2026-12-03, on the workload drawn after the parser
fixes of that day):

| vertices | workload | engine | median | p95 | all jobs | memory |
|---|---|---|---|---|---|---|
| 162,000 | 1,000 jobscripts | Fluxion `first` | 480 us | 203 ms | 57.2 s | 1.1 GB |
| | | Fluxion `low` | 64 ms | 194 ms | 100.5 s | 1.1 GB |
| | | foldmatch | 313 us | 3.8 ms | 0.87 s | 149 MB |
| 162,000 | 1,636 pods | Fluxion `first` | 214 us | 126 ms | 15.0 s | 1.1 GB |
| | | Fluxion `low` | 51 ms | 127 ms | 124.3 s | 1.1 GB |
| | | foldmatch | 67 us | 171 us | 0.12 s | 148 MB |
| 162,000 | both (2,636) | Fluxion `first` | 476 us | 419 ms | 170.4 s | 1.1 GB |
| | | Fluxion `low` | 58 ms | 513 ms | 306.3 s | 1.1 GB |
| | | foldmatch | 151 us | 2.4 ms | 1.6 s | 148 MB |
| 566,404 | both (2,636) | Fluxion `first` | 350 us | 836 ms | 312.1 s | 4.2 GB |
| | | Fluxion `low` | 208 ms | 954 ms | 921.5 s | 4.2 GB |
| | | foldmatch | 168 us | 1.0 ms | 1.1 s | 502 MB |

Memory is the peak of the process over the run. For foldmatch nearly all of it is
reading the graph file: its own heap at the end is 5 MB and 18 MB.

- **Real shapes are harder for foldmatch than the synthetic ones.** Its typical match
  here is 70 to 310 us, not 30, and against Fluxion's `first` the median is only 1.5 to
  3 times faster. Real jobs take odd amounts of memory and cores from shared nodes, so
  nodes end up in many different states and fewer answers can be reused.
- **The whole stream is still 65 to 285 times faster than `first`** and 115 to 1,030
  times faster than `low`, because Fluxion's slow matches take from a fifth of a second
  to most of a minute and foldmatch's slowest takes 30 ms.
- **Against `first` the answers are not all the same** (83, 0, 161 and 39 jobs differ in
  the four rows), for the reason given above: it picks other vertices, and once the
  machine is full that changes which later jobs start now.
- **Old states are cleaned up.** A stored subtree only has to exist while a state still
  in use contains it: the empty graph, or a root on the schedule. When the store has
  grown fourfold since the last cleanup (`-sweep`), everything else is dropped, with
  every answer remembered about it. On the 2,636-job stream that keeps the store at
  35 thousand subtrees at most instead of 703 thousand, with the same answers, and
  keeps the peak memory on the smaller graph at the 148 MB it takes to read the graph
  file. The timing table above was measured with cleanup on.

## Against flux-sched's own test jobspecs

```bash
python3 bench/flux_tests.py --flux-sched /opt/flux-sched
```

A slot can sit anywhere in a jobspec, and where it sits changes the shape that is
looked for. So every valid jobspec in flux-sched's test data is run against every JGF
test graph that has the types it asks for, one job on an empty graph, Fluxion `low`
against foldmatch (2026-12-04):

| of 1,338 pairs | |
|---|---|
| neither engine places the job | 700 |
| both place it on exactly the same vertices | 555 |
| both place it on vertices of the same ids under another parent | 81 |
| differ | 2 |

- **The 81** are ties. Fluxion scores a vertex by its id, keeps the best k with an
  unstable sort, and so picks one of two equal candidates (core0 of node0, core0 of
  node1) by accident of the sort. foldmatch takes the first met.
- **62 of the pairs ask for alternatives**: slots side by side, or `xor_slot`. Fluxion
  reads those only with its flexible traverser (`-T flexible`), so the script turns it
  on for them. All 62 agree: 40 on the same vertices, 14 ties, 8 placed by neither.
- **The 2** are one jobspec (`flexible/test007.yaml`) on two graphs. It asks for a
  socket and, beside it, a slot. Fluxion's traverser cannot match a slot that has a
  sibling of another kind (its source calls this a limitation) and refuses.
  foldmatch places it, and that is kept on purpose.
- An earlier run of this comparison had 8 differences. Seven were alternatives, which
  foldmatch did not have and Fluxion's default traverser reads by quietly dropping all
  but the last slot. One was a graph whose SSDs are marked down (`"status": 1`), which
  foldmatch did not read.
- The script runs foldmatch with `-hosts`, which keeps node names and ranks so that
  `hostlist` and `ranks` constraints can be tested. Nodes then do not fold with each
  other; what is below them still does.
- `jgfs/power.json` holds two hierarchies over the same vertices: containment
  (cluster, rack, node, socket, core) and power (powerpanel, pdu, node, power). The
  table above matches it in containment, as most of flux-sched's tests do (`-S CA`).
  With `--subsystem power` the script matches in the power hierarchy instead (Fluxion
  `-S PA`, foldmatch `-subsystem power`): 18 pairs, all the same, 16 of them placed on
  the same vertices, among them `powerpanel > pdu > slot > node, power`.

What the matcher follows, all of it read from Fluxion's traverser and checked here:

- **A slot's bundles are made at one vertex**, one that has a child of every type the
  slot lists. At the top of a request that vertex is searched for; lower down it is the
  vertex the slot's parent matched.
- **Selection is by id, not by position.** `low` and `high` score a vertex by its id and
  a bundle by the sum of its members, and keep the best k wherever they are. When ids
  rise along the walk of the graph (the benchmark graphs above) that is walk order and
  ids are not kept. When they repeat (cores 0 to 17 on socket 0 of every node), a run of
  children carries its first id, and the top of a request is chosen by threshold: "how
  many candidates under this subtree score below t" has one answer per subtree and is
  remembered, a binary search finds the t that gives k, and ties go to the first met.
- **A pool held exclusively is taken whole**: a slot that asks for 1 GB where memory
  comes in 2 GB vertices gets one vertex.
- **A count range takes as many as there are**, up to its maximum, in its steps.
- **Refused as Fluxion refuses them**: two siblings of one type, a negative or
  unbounded duration.
- **Slots side by side are alternatives** ("a task is 8 cores and a GPU, or 10
  cores"), as Fluxion's flexible traverser reads them (`pkg/fold/or.go`). At a vertex,
  the mix of slots that makes the most bundles out of what its children hold is found;
  where two slots lead to the same number, the one written first is made first. The
  bundles are made in that order, each from the best children left. How many are kept
  is the count of the slot written last, and the ones kept are the best by score.
- **`xor_slot` siblings are exactly one of them**: the request is read once for each,
  in the order written, and the first reading that fits is taken (at most 1,000
  readings, as in Fluxion).
- **A vertex marked down in the graph file is never given to a job**, but a request
  that needs it still counts as one that could be met.

## More than one subsystem

A graph file can hold several hierarchies over the same vertices. A node sits under a
rack in containment, under a switch in a network subsystem, under a power unit in a
power subsystem, and under every package installed on it in a software subsystem.
Fluxion matches a request in one of them (`-S CA`, `-S PA`). foldmatch does that too
(`-subsystem power`), and it can also ask the others while it matches in one:

```json
{"resources": [{"type": "slot", "count": 2, "with": [{"type": "node", "count": 1}]}],
 "attributes": {"system": {"requires": {
   "network":  [{"type": "switch", "properties": ["fabric=infiniband"], "with": [{"type": "node"}]}],
   "software": [{"type": "package", "name": "gromacs", "with": [{"type": "node"}]}]}}}}
```

Two nodes, matched in containment as always, that are also under an InfiniBand switch
in `network` and under the gromacs package in `software`.

The `requires` block is [fluxq](https://github.com/converged-computing/fluxq)'s: one
list per subsystem, written in the jobspec's own resource vocabulary (`type`, `with`;
`count` is read and ignored, and `name` and `properties` are added here). It sits
under `attributes.system`, so the same jobspec can be given to Fluxion, which ignores
it there. fluxq writes it as a top-level key; that is read too, so fluxq's jobspecs
load as they are, but Fluxion refuses a jobspec with a fifth top-level key ("Top
mapping in jobspec must have exactly four entries").

A subsystem comes from one of two places:

- **the graph file itself**, as edges with another `subsystem` name over the same
  vertices (flux-sched's `power.json`);
- **its own file**, one per subsystem, as fluxq registers them:
  `-with software=alpha.software.json`. A vertex of that file is the same vertex as
  one of the tree when its type and name are the same. A file that shares nothing
  with the tree describes the cluster as a whole ("lammps built with kokkos is
  here"), and a request then fits everywhere or nowhere.

How it works (`pkg/fold/subsystem.go`):

- **Each subsystem answers one question: which shared vertices fit this pattern?** A
  pattern is a small tree of type, name and properties. What fits is what the ends of
  the pattern match and everything under those. A subsystem speaks for every vertex of
  a type it shares with the tree, so a node no package points at is a node without it.
- **The answer is a state of the folded graph**: the graph with every shared vertex
  outside the set marked as taken. It is worked out once per pattern and remembered.
- **Answers are combined with `meet`**, the operation the schedule already uses for
  "free at both moments". Free now, free for the whole run, allowed by the network and
  allowed by the software are all the same kind of thing, and any number of them
  combine in any order.
- **Then the match runs as usual** on what is left, with reservations: a job that needs
  InfiniBand and gromacs waits for the nodes that have both.

A subsystem asked this way keeps no state of its own, so it does not have to be a tree
(a node has many packages).

### Something that is used up

Some of what another subsystem holds is a quantity: seats of a licence, space on a
shared file system, a power budget for the machine. In the tree a quantity is a leaf
(cores, memory). The same holds here: **a leaf of another subsystem that is not a vertex
of the tree is a pool**, and a pattern takes from it with `take`:

```json
"requires": {"licences": [{"type": "licence", "name": "matlab", "take": 1}],
             "power":    [{"type": "budget", "take": 6}]}
```

- **Pools are put under the root of the tree**, after its own children
  (`pkg/fold/pools.go`). They are then part of every state on the schedule. "Is a seat
  free from 2 pm to 4 pm" is answered by what answers it for cores, a job that needs a
  seat waits for one, its record holds the seat beside the cores, and cancelling gives
  both back.
- A pattern with a `take` takes; it does not narrow where the job runs. Where the
  pattern fits several pools, the first with enough is used.
- `take` on a vertex that is not a pool is refused. (`count` could not be used for
  this: fluxq writes `count: 1` on every pattern vertex to mean "there is one".)

What is not covered is a quantity tied to part of the machine, such as a power unit
that can carry fewer nodes than it feeds. We have no real case for it.

### Shapes with counts in another hierarchy: views

A mask says "only nodes under an InfiniBand switch". It cannot say "four nodes under
one switch" or "two switches with four nodes each". That is a shape with counts, and
a shape is matched by walking a tree. So the other hierarchy is made a tree to walk:

```bash
foldmatch bench -graph cluster.json -views containment,network -jobs jobs.txt ...
```

```json
{"resources": [{"type": "switch", "count": 2, "with": [{"type": "node", "count": 4,
     "with": [{"type": "slot", "count": 1, "with": [{"type": "core", "count": 8}]}]}]}],
 "attributes": {"system": {"subsystem": "network"}}}
```

- **A view is the whole machine walked along one hierarchy** (`pkg/fold/views.go`): the
  switches as the file has them and, where the network ends at a node, the node's own
  cores and memory from containment. It folds like any tree, and everything the
  matcher does in containment it does there.
- **A jobspec says which view it is written against** in
  `attributes.system.subsystem`; with nothing said it is the first view named.
- **A job placed in one view is held in all.** What it took is written down by vertex
  and taken in each other view, for the same span of time. A vertex one view has and
  another does not (a switch, seen from containment) is held there through what is
  under it. Each view keeps its own schedule, and they agree because every job is in
  all of them.
- The other hierarchies stay available as masks and pools in every view.
- A hierarchy in which a vertex has two parents (a node under every package installed
  on it) cannot be a view. It can still be asked as a mask.

Fluxion can load several subsystems at once (`-S C+PA`), but its traverser walks one
and the hooks for the others are empty in its stock policies, so there is nothing to
compare this against.

### What they cost

```bash
python3 bench/subsystems.py --graph /tmp/flux-4.json --jobs /tmp/corpus/mixed.txt --out /tmp/subsystems
```

The 2,636 real requests of the section above, each allowed to reserve, on the same two
graphs with three subsystems added (`bench/subsystems.py`: switches of 32 nodes, 30
software packages each on about 3 nodes in 10, and one power budget). Fastest of 5 and
of 3 runs, 2026-12-04:

| the stream | 162,063 vertices, 992 nodes | | 566,557 vertices, 3,848 nodes | |
|---|---|---|---|---|
| | all jobs | median | all jobs | median |
| as it is | 2.2 s | 204 us | 1.5 s | 226 us |
| every job needs one package (30 different masks) | 3.4 s | 378 us | 2.9 s | 460 us |
| the package, and a switch with a property | 4.5 s | 386 us | 3.8 s | 450 us |
| every job takes from the power budget | 7.3 s | 528 us | 2.9 s | 347 us |
| two views; 1,147 jobs written against the network | 3.4 s | 358 us | 2.7 s | 446 us |

- **A mask costs about as much again as the match.** Building one is not the cost: the
  slowest job of the stream, which includes building a mask, takes 55 ms against 42.
  The cost is that a masked state is a different state. What was remembered for a job
  that needs one package does not serve the next job, which needs another.
- **A pool costs nothing to look up and a lot to wait for.** The budget covers 6 nodes
  in 10. On the small graph 1,938 jobs wait for it instead of 316, and a job that
  waits tries the moments of the schedule in turn. On the large graph 543 wait and the
  stream costs what one mask costs.
- **Two views cost about half as much again**, and the graph file is read twice
  (1.5 s instead of 0.7 s to load, 5.1 s instead of 2.7 s). After the stream the two
  views hold the same amount of every resource at every moment of both schedules
  (`Views.Check`, run by the command line on every stream).
- These are costs with nothing to set them against: Fluxion has none of the three.

Checked by `TestSubsystemPools`, `TestViews` and `TestSubsystems` (three hierarchies in one file, two asked at once, with a
reservation, then two more from their own files), on fluxq's quickstart files (a job
that requires `lammps > kokkos` or `gromacs` is placed, one that requires
`gromacs > kokkos` is refused), and on flux-sched's `power.json`: two nodes in containment that the power subsystem
says are fed by `pdu2` come out as `rack2/node36` and `rack2/node37`.

## Against databases and a subgraph solver

```bash
python3 bench/db_race.py --graph /tmp/flux-4.json --jobs /tmp/corpus/mixed.txt
python3 bench/db_race.py --graph /tmp/flux-4.json --jobs /tmp/corpus/k8s.txt --engines sqlite duckdb ladybug vf2 --timeout 5
```

The same real requests on the same Flux-style graph (162,000 vertices), put to engines
that are not schedulers. Each holds the graph in its own form and is asked in its own
language (`bench/baselines/`):

| engine | how the question is put |
|---|---|
| SQLite, DuckDB | one row per resource unit, plus a table of free counts per node kept up to date on every allocation; a request is a filter on that table and an `UPDATE ... ORDER BY id LIMIT k` |
| the same, "scan" | without the kept counts: every request counts every node's free units with `GROUP BY` |
| LadybugDB | Cypher over the graph as it is: from each node to its free units, counted per type |
| VF2 (igraph) | subgraph isomorphism: the request as a star (a node and one leaf per unit) to be found in the graph by colour |

The task is narrower than the Fluxion races, because these engines keep no schedule:
every job asks for its resources now and holds them, a job that does not fit is simply
refused, and foldmatch runs with `-timeless`. Each job's time covers reading the
jobspec, deciding, updating the engine's state and naming the resources. One run each,
single-threaded, 2026-12-03.

| 2,636 real requests | same answers as foldmatch | same vertices | median | p95 | all jobs |
|---|---|---|---|---|---|
| foldmatch | | | 22 us | 138 us | 0.11 s |
| SQLite, kept counts | 2,636 of 2,636 | 2,179 of 2,179 | 50 us | 176 us | 0.19 s |
| DuckDB, kept counts | 2,636 | 2,179 | 3.2 ms | 6.1 ms | 9.6 s |
| DuckDB, scan | 2,636 | 2,179 | 5.4 ms | 8.9 ms | 16.0 s |
| SQLite, scan | 2,636 | 2,179 | 27.0 ms | 29.5 ms | 72.0 s |
| LadybugDB, Cypher | 2,636 | 2,179 | 52.9 ms | 80.5 ms | 120.8 s |

| 1,636 Kubernetes pods | same answers as foldmatch | same vertices | median | all jobs |
|---|---|---|---|---|
| foldmatch | | | 15 us | 0.04 s |
| SQLite, kept counts | 1,636 of 1,636 | 1,527 of 1,527 | 25 us | 0.06 s |
| DuckDB, kept counts | 1,636 | 1,527 | 3.3 ms | 5.1 s |
| LadybugDB, Cypher | 1,636 | 1,527 | 75.0 ms | 82.1 s |
| VF2, 5 s limit per pod | 1,554 | 391 | 7.3 ms | 473 s |

- **Five independent implementations give foldmatch's answers.** Every relational and
  Cypher engine places the same jobs on exactly the same vertices. That checks
  foldmatch's matching as much as it races it.
- **A purpose-built SQLite schema is close.** With the free counts kept by hand, SQLite
  answers in 0.19 s what foldmatch answers in 0.11 s. It is a strong baseline because
  this graph is flat below the node: "enough free units on one node" is one row lookup.
  It covers the two request forms of the corpora and nothing else: no deeper
  hierarchy, no time, no constraints, and the schema was written for this workload.
- **General engines pay per statement or per traversal.** DuckDB is 90 times slower
  than foldmatch here, LadybugDB's traversal 1,100 times.
- **VF2 ran out of time on 82 pods that do fit** and finished the rest in 7 ms each. It
  has no notion of "enough": the leaves of one colour are interchangeable, and it tries
  their orderings. It was only given the pods, since a request for several nodes or
  for bundles packed across nodes is not a single pattern.
- **Time is what foldmatch pays for.** With run times kept (as against Fluxion above),
  the same stream takes it 0.54 s instead of 0.13 s: real jobs have different run
  times, so the schedule holds hundreds of moments and a job is written into each one
  it spans.

## Limits

- **Policies.** Not `lonode`, `hinode`, `locality` or `variation`.
- **Constraints.** `hostlist` and `ranks` need the graph loaded with `-hosts`, and nodes
  then do not fold with each other.
- **The graph cannot change while running**: a vertex is down or up as the file says,
  and there is no attaching or removing a subgraph and no partial cancel.
- **A slot beside another resource** is placed; Fluxion refuses it.
- **Views are kept in step one vertex at a time.** A job placed in one view is written
  into the others vertex by vertex, which is not folded work.
- **Output** is containment paths, not R version 1 or JGF.
- **Pools.** See the rule that differs, above.
- **Siblings of one type with different patterns** (a 4-core socket and a 2-core socket
  under one node) are checked one at a time and may be refused when a different
  split would fit. Siblings with the same pattern, such as two slots of cores, are
  added up and handled exactly.
- **Cleanup forgets answers too.** A state that is dropped and later comes back is
  worked out again. The fourfold threshold is a guess that did well on one stream.
- **Reservation search** tries every later moment in turn. That has been fast in every
  test here, but its worst case grows with the number of moments in the schedule.
- **Fluxion's `first` heuristic is not reproduced.** foldmatch offers the fixed orders
  (`low`, `high`), not "emptiest subtree first".
- **Real workloads were timed once**, on two graph sizes, with every job submitted at
  time 0; there is no arrival process and no job ever finishes during the run.
- **A job is written into every moment it spans.** With many jobs of different run
  times the schedule has many moments, and that, not matching, is most of the cost on
  real workloads.
