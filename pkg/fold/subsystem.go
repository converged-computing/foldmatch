package fold

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// A graph file can hold several subsystems over the same vertices: a node is
// under a rack in containment, under a switch in a network subsystem and
// under every package installed on it in a software subsystem. A request is
// matched in one of them (the tree the graph was loaded in). The others are
// asked a simpler question: which of the vertices we share fit this pattern?
//
// Each answer is a set of vertices, and sets from any number of subsystems
// are combined by keeping what is in all of them. On the folded graph a set
// is a state: the graph with every shared vertex outside the set marked as
// taken. Combining two of them is the operation the schedule already uses to
// ask what is free at two moments (meet), and the match then runs as usual
// on what is left. A subsystem asked this way holds no state of its own, so
// it does not have to be a tree: a node can have many parents in it.

// Pattern is what a request asks of another subsystem: a vertex of this type
// (and name, and properties, when given) that has a child matching each of
// With. The vertices that fit are the ones the ends of the pattern match and
// everything under those.
type Pattern struct {
	Type       string    `json:"type"`
	Name       string    `json:"name"`
	Properties []string  `json:"properties"`
	With       []Pattern `json:"with"`
	// Take asks for this many units of the pool the pattern ends at, held
	// for as long as the job runs (pools.go). A pattern with a take holds
	// something; it does not narrow where the job may run.
	Take int64 `json:"take"`
}

// fileVertex is what a subsystem needs to know of a vertex of the file.
type fileVertex struct {
	typ, name string
	size      int64
	props     map[string]string
	// at is the vertex's place in the walk of the tree the graph was loaded
	// in, or -1 when it is not in that tree.
	at int32
}

// hierarchy is one more hierarchy over the file's vertices.
type hierarchy struct {
	verts []fileVertex
	kids  [][]int32
	roots []int32
	in    []bool // the vertex is part of this subsystem
	// pool gives, for a vertex that is a pool, its place among the children
	// of the root of the tree (pools.go).
	pool map[int32]int32
	own  bool // it came with the graph file, so its vertices are the file's
}

// findRoots sets the roots: the vertices of the subsystem nothing points at.
func (ss *hierarchy) findRoots() {
	child := make([]bool, len(ss.verts))
	for _, ks := range ss.kids {
		for _, k := range ks {
			child[k] = true
		}
	}
	for i := range child {
		if ss.in[i] && !child[i] {
			ss.roots = append(ss.roots, int32(i))
		}
	}
}

// AddSubsystem reads one more subsystem from its own graph file (as fluxq
// registers them: one file per subsystem of a cluster). A vertex of the file
// is the same vertex as one of the tree when type and name are the same and
// that name is used once in the tree. A file that shares nothing with the
// tree describes the cluster as a whole: "lammps built with kokkos is here".
func (g *Graph) AddSubsystem(name, path string) error {
	blob, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc jgfDoc
	if err := json.Unmarshal(blob, &doc); err != nil {
		return err
	}
	if g.places == nil {
		g.places = map[string]int32{}
		for _, v := range g.verts {
			if key := v.typ + "\x00" + v.name; v.at >= 0 {
				if _, twice := g.places[key]; twice {
					g.places[key] = -1
				} else {
					g.places[key] = v.at
				}
			}
		}
	}
	n := len(doc.Graph.Nodes)
	ss := &hierarchy{verts: make([]fileVertex, n), kids: make([][]int32, n), in: make([]bool, n)}
	index := make(map[string]int32, n)
	for i, v := range doc.Graph.Nodes {
		index[v.ID] = int32(i)
		id, _ := strconv.ParseInt(v.ID, 10, 64)
		if v.Metadata.ID != nil {
			id = *v.Metadata.ID
		}
		vertexName := v.Metadata.Name
		if vertexName == "" {
			vertexName = v.Metadata.Type + strconv.FormatInt(id, 10)
		}
		at, found := g.places[v.Metadata.Type+"\x00"+vertexName]
		if !found {
			at = -1
		}
		ss.verts[i], ss.in[i] = fileVertex{v.Metadata.Type, vertexName, v.Metadata.Size, v.Metadata.Properties, at}, true
	}
	for _, e := range doc.Graph.Edges {
		a, ok1 := index[e.Source]
		b, ok2 := index[e.Target]
		if !ok1 || !ok2 {
			return fmt.Errorf("edge %s -> %s names a missing vertex", e.Source, e.Target)
		}
		ss.kids[a] = append(ss.kids[a], b)
	}
	ss.findRoots()
	if len(g.jobs) > 0 {
		return fmt.Errorf("a subsystem can only be added while no job holds anything")
	}
	g.subs[name] = ss
	return g.graft()
}

func (v *fileVertex) fits(p *Pattern) bool {
	if v.typ != p.Type || (p.Name != "" && v.name != p.Name) {
		return false
	}
	for _, want := range p.Properties {
		name, value, valued := strings.Cut(want, "=")
		if got, ok := v.props[name]; !ok || (valued && got != value) {
			return false
		}
	}
	return true
}

// matches reports whether vertex i fits p together with its children.
func (g *Graph) matches(ss *hierarchy, i int32, p *Pattern) bool {
	if !ss.verts[i].fits(p) {
		return false
	}
	for c := range p.With {
		found := false
		for _, k := range ss.kids[i] {
			if found = g.matches(ss, k, &p.With[c]); found {
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// fitting marks the vertices of the subsystem that fit the pattern.
func (g *Graph) fitting(ss *hierarchy, p *Pattern) []bool {
	out := make([]bool, len(ss.verts))
	var under func(i int32)
	under = func(i int32) {
		if out[i] {
			return
		}
		out[i] = true
		for _, k := range ss.kids[i] {
			under(k)
		}
	}
	var ends func(i int32, p *Pattern)
	ends = func(i int32, p *Pattern) {
		if len(p.With) == 0 {
			under(i)
			return
		}
		for c := range p.With {
			for _, k := range ss.kids[i] {
				if g.matches(ss, k, &p.With[c]) {
					ends(k, &p.With[c])
				}
			}
		}
	}
	seen := make([]bool, len(ss.verts))
	var walk func(i int32)
	walk = func(i int32) {
		if seen[i] {
			return
		}
		seen[i] = true
		if g.matches(ss, i, p) {
			ends(i, p)
		}
		for _, k := range ss.kids[i] {
			walk(k)
		}
	}
	for _, r := range ss.roots {
		walk(r)
	}
	return out
}

// Subsystems lists the other subsystems the graph file holds.
func (g *Graph) Subsystems() []string {
	out := make([]string, 0, len(g.subs))
	for name := range g.subs {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// Mask returns the graph with every vertex taken that is of a type the named
// subsystem shares with it and that does not fit all of the patterns. Asked twice, it
// answers from memory.
func (g *Graph) Mask(name string, patterns []Pattern) (*Node, error) {
	ss := g.subs[name]
	if ss == nil {
		return nil, fmt.Errorf("the graph has no subsystem %q (it has %s)", name, strings.Join(g.Subsystems(), ", "))
	}
	text, _ := json.Marshal(patterns)
	key := name + "\x00" + string(text)
	if m, ok := g.masks[key]; ok {
		return m, nil
	}
	var blocked []int32 // places in the walk of the vertices to take
	fit := make([][]bool, len(patterns))
	for p := range patterns {
		fit[p] = g.fitting(ss, &patterns[p])
	}
	// The subsystem speaks for every vertex of a type it shares with the
	// tree: a node no package points at is a node without the package. It
	// speaks at its lowest shared vertices only. A network that hangs its
	// switches under the cluster shares the cluster too, and says nothing
	// about it.
	above := make([]int8, len(ss.verts)) // 1: a shared vertex is below this one, 2: none is
	var over func(i int32) bool
	over = func(i int32) bool {
		if above[i] == 0 {
			above[i] = 2
			for _, k := range ss.kids[i] {
				if ss.verts[k].at >= 0 || over(k) {
					above[i] = 1
					break
				}
			}
		}
		return above[i] == 1
	}
	shared := map[string]bool{}
	for i, v := range ss.verts {
		if ss.in[i] && v.at >= 0 && !over(int32(i)) {
			shared[v.typ] = true
		}
	}
	if len(shared) == 0 {
		// It shares nothing: it describes the whole cluster, and the request
		// fits everywhere or nowhere.
		for p := range fit {
			found := false
			for _, yes := range fit[p] {
				found = found || yes
			}
			if !found {
				blocked = []int32{0}
			}
		}
	}
	fits := map[int32]bool{} // places in the tree that fit every pattern
	for i, v := range ss.verts {
		all := v.at >= 0
		for p := range fit {
			all = all && fit[p][i]
		}
		if all {
			fits[v.at] = true
		}
	}
	for _, v := range g.verts {
		if shared[v.typ] && v.at >= 0 && !fits[v.at] {
			blocked = append(blocked, v.at)
		}
	}
	sort.Slice(blocked, func(a, b int) bool { return blocked[a] < blocked[b] })
	root := []Run{{g.Pristine, 1, 0}}
	m := g.S.applyRuns(root, g.block(root, 0, blocked), -1)[0].Node
	g.masks[key] = m
	return m, nil
}

// block writes the record that takes the vertices at the given places.
// first is the place of the first child in runs.
func (g *Graph) block(runs []Run, first int32, blocked []int32) []Rec {
	return g.hold(runs, first, blocked, nil)
}

// hold is block for part of a pool: qty, when given, says how much of each
// pool vertex is taken.
func (g *Graph) hold(runs []Run, first int32, blocked []int32, qty []int64) []Rec {
	var out []Rec
	var ord int32
	at := first
	for _, run := range runs {
		size := int32(run.Node.Vertices)
		for o := int32(0); o < run.Count; o, at = o+1, at+size {
			lo := sort.Search(len(blocked), func(i int) bool { return blocked[i] >= at })
			if lo == len(blocked) || blocked[lo] >= at+size {
				continue // nothing to take at or under this child
			}
			here := blocked[lo] == at
			if len(run.Node.Kids) == 0 {
				amount := run.Node.Cap
				if qty != nil {
					amount = qty[lo]
				}
				out = append(out, Rec{Ord: ord + o, Span: 1, Qty: amount})
				continue
			}
			kids := g.hold(run.Node.Kids, at+1, blocked, qty)
			if here || len(kids) > 0 {
				out = append(out, Rec{Ord: ord + o, Span: 1, Excl: here, Kids: kids})
			}
		}
		ord += run.Count
	}
	return out
}

// Require narrows the request to the vertices that fit the patterns in the
// named subsystem.
func (g *Graph) Require(req *Request, name string, all []Pattern) error {
	var patterns []Pattern
	for i := range all {
		if !all[i].counted() {
			patterns = append(patterns, all[i])
		} else if err := g.draws(req, name, &all[i]); err != nil {
			return err
		}
	}
	if len(patterns) == 0 {
		if g.subs[name] == nil {
			_, err := g.Mask(name, nil)
			return err
		}
		return nil
	}
	m, err := g.Mask(name, patterns)
	if err != nil {
		return err
	}
	if req.Mask == nil {
		req.Mask = m
	} else {
		req.Mask = g.S.meet(req.Mask, m)
		g.masks["\x00"+fmt.Sprint(req.Mask.ID)] = req.Mask // kept through cleanups
	}
	return nil
}
