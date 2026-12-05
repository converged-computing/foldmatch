package fold

import (
	"fmt"
	"sort"
)

// Pools of other subsystems.
//
// Most of what another subsystem says about a job is where it may run, and a
// mask says that. Some of it is a quantity that jobs use up: seats of a
// licence, space on a shared file system, a power budget for the whole
// machine. In the tree a quantity is a leaf (cores, memory), and the same
// holds here: a leaf of another subsystem that is not a vertex of the tree is
// a pool.
//
// Pools are put under the root of the tree, after its own children. They are
// then part of every state on the schedule, so "is a seat free from 2 pm to
// 4 pm" is answered by what already answers it for cores, a job's record
// holds the seats with the cores, and cancelling gives both back. The request
// names a pool with a pattern in the other subsystem and how much to take.

// Draw is one quantity a request takes: N units of the first of Pools
// (places among the root's children) that has them.
type Draw struct {
	Pools []int32
	N     int64
}

func (p *Pattern) counted() bool {
	if p.Take > 0 {
		return true
	}
	for i := range p.With {
		if p.With[i].counted() {
			return true
		}
	}
	return false
}

// graft puts the pools of every subsystem under the root of the tree. It
// starts the schedule again, so it is done before any job is placed.
func (g *Graph) graft() error {
	if g.tree == nil {
		g.tree = g.Pristine
		for _, run := range g.tree.Kids {
			g.treeKids += run.Count
		}
		g.treeNames = int32(len(g.Names))
	}
	runs := append([]Run(nil), g.tree.Kids...)
	names := g.Names
	if int(g.treeNames) <= len(names) {
		names = names[:g.treeNames:g.treeNames]
	}
	ord := g.treeKids
	g.poolKeys, g.fileOf = nil, nil
	for _, name := range g.Subsystems() {
		ss := g.subs[name]
		ss.pool = map[int32]int32{}
		if name == "containment" { // what containment ends in is the machine itself
			continue
		}
		for i, v := range ss.verts {
			if !ss.in[i] || len(ss.kids[i]) > 0 || v.at >= 0 || len(g.tree.Kids) == 0 {
				continue
			}
			typ := name + ":" + v.typ // never the name of a type of the tree
			if g.S.TypeID(typ, false) < 0 && len(g.S.names) >= 63 {
				return fmt.Errorf("subsystem %s: too many resource types", name)
			}
			run := Run{g.S.Leaf(typ, max(v.size, 1)), 1, 0}
			if g.S.IDs {
				run.Base = 1<<30 + ord
			}
			runs = append(runs, run)
			names = append(names, v.name)
			ss.pool[int32(i)] = ord
			if ss.own {
				g.poolKeys = append(g.poolKeys, vertexKey{"", int32(i)})
			} else {
				g.poolKeys = append(g.poolKeys, vertexKey{name, int32(i)})
			}
			ord++
		}
	}
	root := g.tree
	if ord > g.treeKids {
		root = g.S.intern(root.Type, root.Props, root.Cap, root.Free, runs)
		g.Names = names
	}
	g.Pristine, g.timeline, g.masks, g.down = root, []segment{{0, root}}, map[string]*Node{}, nil
	if len(g.downAt) > 0 {
		top := []Run{{root, 1, 0}}
		g.down = g.S.applyRuns(top, g.block(top, 0, g.downAt), -1)[0].Node
	}
	return nil
}

// draws adds to the request what the pattern takes in the named subsystem.
func (g *Graph) draws(req *Request, name string, p *Pattern) error {
	ss := g.subs[name]
	if ss == nil {
		_, err := g.Mask(name, nil)
		return err
	}
	found := map[*Pattern][]int32{}
	var order []*Pattern
	var bad error
	var collect func(i int32, p *Pattern)
	collect = func(i int32, p *Pattern) {
		if p.Take > 0 {
			ord, ok := ss.pool[i]
			if !ok {
				bad = fmt.Errorf("%s %s in subsystem %s is not a pool: only a leaf that is not in the tree can be taken from",
					ss.verts[i].typ, ss.verts[i].name, name)
				return
			}
			if _, seen := found[p]; !seen {
				order = append(order, p)
			}
			for _, have := range found[p] {
				if have == ord {
					return
				}
			}
			found[p] = append(found[p], ord)
		}
		for c := range p.With {
			for _, k := range ss.kids[i] {
				if g.matches(ss, k, &p.With[c]) {
					collect(k, &p.With[c])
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
			collect(i, p)
		}
		for _, k := range ss.kids[i] {
			walk(k)
		}
	}
	for _, r := range ss.roots {
		walk(r)
	}
	if bad != nil {
		return bad
	}
	var every func(p *Pattern)
	every = func(p *Pattern) {
		if p.Take > 0 {
			if len(found[p]) == 0 && req.noPool == "" {
				req.noPool = "subsystem " + name + " has no pool for " + p.Type + " " + p.Name
				if req.Invalid == "" {
					req.Invalid = req.noPool
				}
			}
			req.Draws = append(req.Draws, Draw{found[p], p.Take})
		}
		for c := range p.With {
			every(&p.With[c])
		}
	}
	every(p)
	return nil
}

// draw finds the draws in state and returns the record that takes them, or
// false when a pool does not have what is asked.
func (g *Graph) draw(draws []Draw, state *Node) ([]Rec, bool) {
	if len(draws) == 0 {
		return nil, true
	}
	free := func(at int32) int64 {
		var ord int32
		for _, run := range state.Kids {
			if at < ord+run.Count {
				return run.Node.Free
			}
			ord += run.Count
		}
		return 0
	}
	take := map[int32]int64{}
	for _, d := range draws {
		met := false
		for _, at := range d.Pools {
			if met = free(at)-take[at] >= d.N; met {
				take[at] += d.N
				break
			}
		}
		if !met {
			return nil, false
		}
	}
	kids := make([]Rec, 0, len(take))
	for at, n := range take {
		kids = append(kids, Rec{Ord: at, Span: 1, Qty: n})
	}
	sort.Slice(kids, func(a, b int) bool { return kids[a].Ord < kids[b].Ord })
	return []Rec{{Ord: 0, Span: 1, Kids: kids}}, true
}
