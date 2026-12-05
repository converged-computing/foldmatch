// Package fold matches resource requests against a folded resource graph.
//
// A resource graph is a containment tree: site, zone, node, socket, core.
// Almost all of it is repetition. A thousand nodes of one machine type are a
// thousand copies of one subtree. fold stores each distinct subtree once
// (hash-consing) and writes the children of a vertex as runs: "this subtree,
// 1,000 times". The folded graph is a DAG whose size is the number of
// distinct subtrees, not the number of vertices.
//
// Nodes are immutable. An allocation does not edit the graph, it builds a new
// root that shares everything it did not touch, and the new subtrees are
// hash-consed too: a node with 4 of 16 cores taken is one state, however
// many nodes are in it. So the graph stays folded while jobs come and go.
//
// Because nodes are immutable and shared, every question about a node has
// one answer for ever: "how many units of this request fit under this
// subtree" is computed once per (request, node) pair and remembered. A match
// is then a walk over runs with table lookups, and its cost follows the
// number of distinct states, not the size of the machine.
package fold

import (
	"encoding/binary"
)

// Node is one distinct subtree in one allocation state. Never modified after
// Store.intern returns it.
type Node struct {
	ID   int32
	Type int16
	// Cap is the quantity the vertex holds when nothing is allocated: the
	// pool size of a leaf (cores 1, memory in GB), 1 for an inner vertex.
	Cap int64
	// Free is what is left: the remaining pool of a leaf; for an inner
	// vertex 1, or 0 once a job holds the vertex exclusively.
	Free int64
	// Used is true when anything at or below this vertex is allocated.
	Used bool
	Kids []Run
	// Props is the interned property set of the vertex (0 for none). Only
	// vertex types a constraint can test carry one; see Store.PropTypes.
	Props int32
	// Types is the set of resource types at or below this vertex.
	Types uint64
	// Vertices is how many vertices of the exact graph this subtree stands for.
	Vertices int64
}

// Run is Count consecutive children in the same state.
//
// Base is the id of the first child plus one, and the ids of the children
// count up from it; 0 means ids are not kept. Fluxion's low and high policies
// choose by id. When the ids of every type rise along the walk of the graph,
// walk order is id order and ids need not be kept at all. When they do not
// (cores numbered from 0 on every node), they are part of a vertex's
// identity: two sockets whose cores carry different ids are different nodes.
type Run struct {
	Node  *Node
	Count int32
	Base  int32
}

// part returns count children of the run starting at its child number off.
func (r Run) part(off, count int32) Run {
	if r.Base == 0 {
		return Run{r.Node, count, 0}
	}
	return Run{r.Node, count, r.Base + off}
}

// on returns the run with its children in another state.
func (r Run) on(n *Node) Run { return Run{n, r.Count, r.Base} }

// Store hash-conses nodes and holds the memo tables that hang off them.
type Store struct {
	byKey    map[string]*Node
	nextID   int32
	types    map[string]int16
	names    []string
	unitMemo map[uint64]int64   // (request, node) -> units available
	allocs   map[allocKey]*plan // (request, node, k) -> result of taking k units
	meets    map[uint64]*Node   // (node, node) -> state free in both

	// IDs is set when runs carry ids (see Run.Base) and selection is by id.
	IDs     bool
	belows  map[selKey]int64   // (request, node, mode, threshold) -> units scoring below it
	sels    map[selKey]*plan   // (request, node, mode, threshold, ties) -> result of taking them
	bundles map[uint64][]int64 // (slot, node) -> the scores of the bundles made at node
	buf     []byte

	propSets  map[string]int32 // sorted property list -> id
	propLists [][]string
	consByKey map[string]int32 // constraint expression -> id
	cons      []Constraint
	consMemo  map[uint64]bool // (constraint, property set) -> holds

	// High makes selection take the last fitting children first (Fluxion's
	// "high" policies) instead of the first. Set before any match.
	High bool

	// Sweeps counts cleanups; Peak is the most nodes the store has held.
	Sweeps int
	Peak   int

	// Counters for the paper's ablations.
	UnitEvals, UnitHits   int64
	AllocEvals, AllocHits int64
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{byKey: map[string]*Node{}, types: map[string]int16{},
		unitMemo: map[uint64]int64{}, allocs: map[allocKey]*plan{}, meets: map[uint64]*Node{},
		belows: map[selKey]int64{}, sels: map[selKey]*plan{}, bundles: map[uint64][]int64{},
		propSets: map[string]int32{"": 0}, propLists: [][]string{nil},
		consByKey: map[string]int32{}, cons: []Constraint{nil}, consMemo: map[uint64]bool{}}
}

// TypeID returns the index of a resource type name, adding it if create is set.
// It returns -1 for an unknown type when create is false.
func (s *Store) TypeID(name string, create bool) int16 {
	if id, ok := s.types[name]; ok {
		return id
	}
	if !create {
		return -1
	}
	if len(s.names) >= 64 {
		panic("fold: more than 64 resource types")
	}
	id := int16(len(s.names))
	s.types[name] = id
	s.names = append(s.names, name)
	return id
}

// TypeName returns the name of a type index.
func (s *Store) TypeName(id int16) string { return s.names[id] }

// Nodes returns how many distinct nodes the store holds.
func (s *Store) Nodes() int { return len(s.byKey) }

// normalize merges adjacent runs of the same node and drops empty ones.
func normalize(runs []Run) []Run {
	out := runs[:0:0]
	for _, r := range runs {
		if r.Count <= 0 {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Node == r.Node &&
			(r.Base == 0 && out[n-1].Base == 0 || r.Base != 0 && r.Base == out[n-1].Base+out[n-1].Count) {
			out[n-1].Count += r.Count
			continue
		}
		out = append(out, r)
	}
	return out
}

// intern returns the one node with this type, quantity and children.
func (s *Store) intern(typ int16, props int32, capacity, free int64, kids []Run) *Node {
	kids = normalize(kids)
	b := s.buf[:0]
	b = binary.AppendVarint(b, int64(typ))
	b = binary.AppendVarint(b, int64(props))
	b = binary.AppendVarint(b, capacity)
	b = binary.AppendVarint(b, free)
	for _, r := range kids {
		b = binary.AppendVarint(b, int64(r.Node.ID))
		b = binary.AppendVarint(b, int64(r.Count))
		b = binary.AppendVarint(b, int64(r.Base))
	}
	s.buf = b
	if n, ok := s.byKey[string(b)]; ok {
		return n
	}
	n := &Node{ID: s.nextID, Type: typ, Props: props, Cap: capacity, Free: free, Kids: kids,
		Used: free < capacity, Types: 1 << uint(typ), Vertices: 1}
	for _, r := range kids {
		n.Used = n.Used || r.Node.Used
		n.Types |= r.Node.Types
		n.Vertices += int64(r.Count) * r.Node.Vertices
	}
	s.byKey[string(b)] = n
	s.nextID++
	if len(s.byKey) > s.Peak {
		s.Peak = len(s.byKey)
	}
	return n
}

// Leaf returns a pool vertex of the given size with nothing allocated.
func (s *Store) Leaf(typ string, size int64) *Node {
	return s.intern(s.TypeID(typ, true), 0, size, size, nil)
}

// Inner returns an inner vertex over the given children, nothing allocated at it.
func (s *Store) Inner(typ string, kids []Run) *Node {
	return s.intern(s.TypeID(typ, true), 0, 1, 1, kids)
}

// InnerWith is Inner for a vertex that carries properties a constraint can test.
func (s *Store) InnerWith(typ string, props []string, kids []Run) *Node {
	return s.intern(s.TypeID(typ, true), s.PropSet(props), 1, 1, kids)
}

// with returns n with a new quantity and children: the same vertex in another state.
func (s *Store) with(n *Node, free int64, kids []Run) *Node {
	return s.intern(n.Type, n.Props, n.Cap, free, kids)
}

// Sweep drops every node that cannot be reached from roots, and every
// remembered answer about a dropped node. A node only has to exist while a
// state that is still in use contains it; the rest is history. Sweep must not
// be called in the middle of a match, when new nodes are not yet part of any
// root.
func (s *Store) Sweep(roots []*Node) {
	live := make(map[int32]bool, len(s.byKey)/2)
	var mark func(n *Node)
	mark = func(n *Node) {
		if live[n.ID] {
			return
		}
		live[n.ID] = true
		for _, run := range n.Kids {
			mark(run.Node)
		}
	}
	for _, r := range roots {
		mark(r)
	}
	for key, n := range s.byKey {
		if !live[n.ID] {
			delete(s.byKey, key)
		}
	}
	for key := range s.unitMemo {
		if !live[int32(uint32(key))] {
			delete(s.unitMemo, key)
		}
	}
	// A remembered result is kept only if the node it produced is still in
	// use; otherwise the same state could later exist as two objects.
	for key, p := range s.allocs {
		if !live[key.node] || (p != nil && !live[p.node.ID]) {
			delete(s.allocs, key)
		}
	}
	for key := range s.belows {
		if !live[key.node] {
			delete(s.belows, key)
		}
	}
	for key, p := range s.sels {
		if !live[key.node] || (p != nil && !live[p.node.ID]) {
			delete(s.sels, key)
		}
	}
	for key := range s.bundles {
		if !live[int32(uint32(key))] {
			delete(s.bundles, key)
		}
	}
	for key, n := range s.meets {
		if !live[int32(uint32(key>>32))] || !live[int32(uint32(key))] || !live[n.ID] {
			delete(s.meets, key)
		}
	}
	s.Sweeps++
}
