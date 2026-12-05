package fold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
)

// Views: one machine, walked along more than one hierarchy.
//
// A mask can say "only nodes under a switch with InfiniBand". It cannot say
// "four nodes under one switch" or "two switches with four nodes each",
// because that is a shape with counts, and a shape is matched by walking a
// tree. So the network is made a tree to walk: the switches as the file has
// them and, where the network ends at a node, the node's own cores and
// memory from containment (Options.Splice). That is a view. It folds like
// any tree and a request is written against it like against containment:
//
//	switch[2] > node[4] > slot > core[8]
//
// A machine has one view for each hierarchy requests are written against.
// The views are of the same vertices, so a job placed in one is held in all:
// what it took is written down by vertex and taken in every other view. That
// costs one step for each vertex the job holds and each other view, and
// nothing while matching. Each view keeps its own schedule, and the schedules
// agree because every job is in all of them.
type Views struct {
	names  []string
	by     map[string]*Graph
	owner  map[int64]*Graph
	Vertex int // vertices in the graph file
}

// LoadViews reads the graph file once for each named hierarchy. The first is
// the one a request is written against when it does not say.
func LoadViews(path string, opt Options, names []string) (*Views, error) {
	v := &Views{by: map[string]*Graph{}, owner: map[int64]*Graph{}}
	for _, name := range names {
		if name == "" {
			name = "containment"
		}
		if v.by[name] != nil {
			continue
		}
		g, n, err := LoadJGFWith(path, Options{Hosts: opt.Hosts, Subsystem: name, Splice: true})
		if err != nil {
			return nil, fmt.Errorf("view %s: %w", name, err)
		}
		v.names, v.by[name], v.Vertex = append(v.names, name), g, n
	}
	if len(v.names) == 0 {
		return nil, fmt.Errorf("no view named")
	}
	return v, nil
}

// Names lists the views, the default first.
func (v *Views) Names() []string { return v.names }

// View returns the graph of one view, or nil.
func (v *Views) View(name string) *Graph { return v.by[name] }

// AddSubsystem adds a subsystem from its own file to every view.
func (v *Views) AddSubsystem(name, path string) error {
	for _, view := range v.names {
		if err := v.by[view].AddSubsystem(name, path); err != nil {
			return err
		}
	}
	return nil
}

// Parse reads a jobspec in the view it is written against:
// attributes.system.subsystem, or the default view.
func (v *Views) Parse(blob []byte) (*Graph, *Request, error) {
	var doc struct {
		Attributes struct {
			System struct {
				Subsystem string `json:"subsystem"`
			} `json:"system"`
		} `json:"attributes"`
	}
	if err := json.Unmarshal(blob, &doc); err != nil {
		return nil, nil, err
	}
	name := doc.Attributes.System.Subsystem
	if name == "" {
		name = v.names[0]
	}
	g := v.by[name]
	if g == nil {
		return nil, nil, fmt.Errorf("the request is written against %q, which is not a view (%v)", name, v.names)
	}
	req, err := g.ParseJobspec(blob)
	return g, req, err
}

// Allocate is Graph.Allocate in the view the request was parsed in.
func (v *Views) Allocate(id int64, in *Graph, req *Request, now int64) bool {
	if !in.Allocate(id, req, now) {
		return false
	}
	v.spread(id, in)
	return true
}

// AllocateOrReserve is Graph.AllocateOrReserve in the view the request was parsed in.
func (v *Views) AllocateOrReserve(id int64, in *Graph, req *Request, now int64) (int64, bool) {
	at, ok := in.AllocateOrReserve(id, req, now)
	if ok {
		v.spread(id, in)
	}
	return at, ok
}

// spread takes in every other view what the job holds in the one it was placed in.
func (v *Views) spread(id int64, in *Graph) {
	j := in.jobs[id]
	for _, name := range v.names {
		if g := v.by[name]; g != in {
			g.record(id, in.held(j.recs, g), j.start, j.end)
		}
	}
	v.owner[id] = in
}

// Cancel releases the job in every view.
func (v *Views) Cancel(id int64) bool {
	ok := false
	for _, name := range v.names {
		ok = v.by[name].Cancel(id) || ok
	}
	delete(v.owner, id)
	return ok
}

// Resources writes what the job holds, as paths in the view it was placed in.
func (v *Views) Resources(id int64, out *bytes.Buffer) {
	if g := v.owner[id]; g != nil {
		g.Resources(id, out)
	}
}

// Empty reports whether every view is back in the state it was loaded in.
func (v *Views) Empty() bool {
	for _, name := range v.names {
		if !v.by[name].Empty() {
			return false
		}
	}
	return true
}

// vertexKey names a vertex in every view: its number in the graph file, or
// in the file of the named subsystem that was added.
type vertexKey struct {
	sub string
	idx int32
}

type heldItem struct {
	qty  int64
	excl bool
}

// keyAt names the vertex at a place in this view's walk.
func (g *Graph) keyAt(at int32) vertexKey {
	if int64(at) >= g.tree.Vertices {
		return g.poolKeys[int64(at)-g.tree.Vertices]
	}
	if g.fileOf == nil {
		g.fileOf = make([]int32, g.tree.Vertices)
		for i, v := range g.verts {
			if v.at >= 0 {
				g.fileOf[v.at] = int32(i)
			}
		}
	}
	return vertexKey{"", g.fileOf[at]}
}

// placeOf finds a vertex in this view: its place in the walk, or its place
// among the root's children when it is a pool here.
func (g *Graph) placeOf(key vertexKey) (at int32, pool, ok bool) {
	if key.sub != "" {
		ss := g.subs[key.sub]
		if ss == nil {
			return 0, false, false
		}
		at, ok = ss.pool[key.idx]
		return at, true, ok
	}
	if at = g.verts[key.idx].at; at >= 0 {
		return at, false, true
	}
	for _, ss := range g.subs {
		if ss.own {
			if at, ok = ss.pool[key.idx]; ok {
				return at, true, true
			}
		}
	}
	return 0, false, false
}

// held lists what a record of this view holds, by vertex, for another view.
// A vertex held exclusively here that the other view does not have (a switch,
// seen from containment) is held there through the vertices under it.
func (g *Graph) held(recs []Rec, other *Graph) map[vertexKey]heldItem {
	out := map[vertexKey]heldItem{}
	var whole func(n *Node, at int32)
	whole = func(n *Node, at int32) {
		key := g.keyAt(at)
		if _, _, ok := other.placeOf(key); ok {
			out[key] = heldItem{n.Cap, len(n.Kids) > 0}
			return
		}
		at++
		for _, run := range n.Kids {
			for c := int32(0); c < run.Count; c, at = c+1, at+int32(run.Node.Vertices) {
				whole(run.Node, at)
			}
		}
	}
	var walk func(recs []Rec, runs []Run, first int32)
	walk = func(recs []Rec, runs []Run, first int32) {
		for i := range recs {
			rec := &recs[i]
			var ord int32
			pos := first
			for _, run := range runs {
				size := int32(run.Node.Vertices)
				lo, hi := max(rec.Ord, ord), min(rec.Ord+rec.Span, ord+run.Count)
				for o := lo; o < hi; o++ {
					at := pos + (o-ord)*size
					switch {
					case len(run.Node.Kids) == 0:
						if rec.Qty > 0 {
							key := g.keyAt(at)
							item := out[key]
							item.qty = min(item.qty+rec.Qty, run.Node.Cap)
							out[key] = item
						}
					case rec.Excl:
						whole(run.Node, at)
					}
					if len(rec.Kids) > 0 {
						walk(rec.Kids, run.Node.Kids, at+1)
					}
				}
				ord += run.Count
				pos += run.Count * size
			}
		}
	}
	walk(recs, []Run{{g.Pristine, 1, 0}}, 0)
	return out
}

// record takes for a job what it holds in another view.
func (g *Graph) record(id int64, items map[vertexKey]heldItem, start, end int64) {
	type place struct {
		at  int32
		qty int64
	}
	var tree, pools []place
	for key, item := range items {
		at, pool, ok := g.placeOf(key)
		switch {
		case !ok:
		case pool:
			pools = append(pools, place{at, item.qty})
		default:
			tree = append(tree, place{at, item.qty})
		}
	}
	sort.Slice(tree, func(a, b int) bool { return tree[a].at < tree[b].at })
	sort.Slice(pools, func(a, b int) bool { return pools[a].at < pools[b].at })
	places, qty := make([]int32, len(tree)), make([]int64, len(tree))
	for i, p := range tree {
		places[i], qty[i] = p.at, p.qty
	}
	top := []Run{{g.Pristine, 1, 0}}
	recs := g.hold(top, 0, places, qty)
	if len(pools) > 0 {
		kids := make([]Rec, len(pools))
		for i, p := range pools {
			kids[i] = Rec{Ord: p.at, Span: 1, Qty: p.qty}
		}
		recs = append(recs, Rec{Ord: 0, Span: 1, Kids: kids})
	}
	g.change(recs, start, end, -1, nil, nil)
	g.jobs[id] = job{recs, start, end}
}

// Check reports an error when the views disagree on how much is taken at any
// moment of any of their schedules. It counts what is taken from pools of
// every type the views share.
func (v *Views) Check() error {
	moments := map[int64]bool{}
	for _, name := range v.names {
		for _, seg := range v.by[name].timeline {
			moments[seg.start] = true
		}
	}
	first := v.by[v.names[0]]
	for _, name := range v.names[1:] {
		g := v.by[name]
		a, b := first.takenCounter(g), g.takenCounter(first)
		for t := range moments {
			if x, y := a(first.Root(t)), b(g.Root(t)); x != y {
				return fmt.Errorf("at %d view %s has %d units taken and view %s has %d", t, v.names[0], x, name, y)
			}
		}
	}
	return nil
}

// takenCounter returns a function that counts the units taken from the pools
// under a state of g, of the types the other graph has too.
func (g *Graph) takenCounter(other *Graph) func(n *Node) int64 {
	shared := make([]bool, len(g.S.names))
	for id, name := range g.S.names {
		shared[id] = other.S.TypeID(name, false) >= 0
	}
	memo := map[int32]int64{}
	var count func(n *Node) int64
	count = func(n *Node) int64 {
		if !n.Used {
			return 0
		}
		if len(n.Kids) == 0 {
			if shared[n.Type] {
				return n.Cap - n.Free
			}
			return 0
		}
		if v, ok := memo[n.ID]; ok {
			return v
		}
		var sum int64
		for _, run := range n.Kids {
			sum += int64(run.Count) * count(run.Node)
		}
		memo[n.ID] = sum
		return sum
	}
	return count
}
