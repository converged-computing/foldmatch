package fold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The reference is the same matching rules on the exact tree: every vertex its
// own object, mutated in place, nothing shared and nothing remembered. Time is
// handled the plainest way there is: to look at a window, reset the tree and
// re-apply every job that overlaps it.
type vertex struct {
	typ       string
	props     []string
	cap, free int64
	kids      []*vertex
}

func (v *vertex) used() bool {
	if v.free < v.cap {
		return true
	}
	for _, k := range v.kids {
		if k.used() {
			return true
		}
	}
	return false
}

func (v *vertex) reset() {
	v.free = v.cap
	for _, k := range v.kids {
		k.reset()
	}
}

func (v *vertex) has(prop string) bool {
	for _, p := range v.props {
		if p == prop {
			return true
		}
	}
	return false
}

type ref struct {
	root *vertex
	high bool
	need string // property every matched node must have ("" for none)
}

type refDemand struct {
	spec        Spec
	per, shares int64
	excl        bool
}

// orSiblings reports whether slots stand side by side anywhere in the request.
func orSiblings(siblings []Spec) bool {
	slots := 0
	for _, sp := range siblings {
		if sp.Type == "slot" {
			slots++
		}
		if orSiblings(sp.With) {
			return true
		}
	}
	return slots > 1 && slots == len(siblings)
}

func anyTwins(siblings []Spec) bool {
	if twins(siblings) != "" {
		return true
	}
	for _, sp := range siblings {
		if anyTwins(sp.With) {
			return true
		}
	}
	return false
}

// samePattern reports whether two request vertices ask for the same thing,
// counts of the vertices themselves aside.
func samePattern(a, b Spec) bool {
	if a.Type != b.Type || a.Exclusive != b.Exclusive || len(a.With) != len(b.With) {
		return false
	}
	for i := range a.With {
		if a.With[i].Count != b.With[i].Count || !samePattern(a.With[i], b.With[i]) {
			return false
		}
	}
	return true
}

func refDemands(kids []Spec, excl bool) []refDemand {
	var out []refDemand
	add := func(d refDemand) {
		for i := range out {
			if out[i].excl == d.excl && out[i].per == d.per && samePattern(out[i].spec, d.spec) {
				out[i].shares += d.shares
				return
			}
		}
		out = append(out, d)
	}
	for _, k := range kids {
		if k.Type != "slot" {
			add(refDemand{k, k.Count, 1, excl || k.Exclusive})
			continue
		}
		for _, m := range k.With {
			add(refDemand{m, m.Count, k.Count, true})
		}
	}
	return out
}

// whole reports whether the demand takes pool vertices whole.
func (d refDemand) whole() bool { return d.excl && len(d.spec.With) == 0 }

// shares counts the bundles of d.per units the children can make, taking
// pool vertices whole when the demand holds them exclusively.
func (x *ref) shares(d refDemand, kids []*vertex) int64 {
	if !d.whole() {
		return x.availDirect(d.spec, d.excl, kids) / d.per
	}
	var made, open int64
	x.each(kids, func(kid *vertex) bool {
		if open += x.direct(d.spec, d.excl, kid); open >= d.per {
			made, open = made+1, 0
		}
		return false
	})
	return made
}

func (x *ref) availDirect(r Spec, excl bool, kids []*vertex) int64 {
	var n int64
	for _, k := range kids {
		n += x.direct(r, excl, k)
	}
	return n
}

// direct: how many units of r the vertex v itself is.
func (x *ref) direct(r Spec, excl bool, v *vertex) int64 {
	if v.typ != r.Type {
		return 0
	}
	if len(v.kids) == 0 {
		if len(r.With) != 0 || (excl && v.free != v.cap) {
			return 0
		}
		return v.free
	}
	if v.free == 0 || (excl && v.used()) || (v.typ == "node" && x.need != "" && !v.has(x.need)) {
		return 0
	}
	for _, d := range refDemands(r.With, excl) {
		if x.shares(d, v.kids) < d.shares {
			return 0
		}
	}
	return 1
}

// deep: units of r at any depth at or below v (top of a request).
func (x *ref) deep(r Spec, excl bool, v *vertex) int64 {
	if v.typ == r.Type {
		return x.direct(r, excl, v)
	}
	if v.free == 0 {
		return 0
	}
	var n int64
	for _, k := range v.kids {
		n += x.deep(r, excl, k)
	}
	return n
}

func refAnchorsHere(slot Spec, v *vertex) bool {
	for _, m := range slot.With {
		found := false
		for _, k := range v.kids {
			found = found || k.typ == m.Type
		}
		if !found {
			return false
		}
	}
	return len(slot.With) > 0
}

// anchored: bundles of a top-level slot at or below v.
func (x *ref) anchored(slot Spec, v *vertex) int64 {
	if v.free == 0 || len(v.kids) == 0 {
		return 0
	}
	if refAnchorsHere(slot, v) {
		one := slot
		one.Count = 1
		best := int64(-1)
		for _, d := range refDemands([]Spec{one}, false) {
			if got := x.shares(d, v.kids) / d.shares; best < 0 || got < best {
				best = got
			}
		}
		return max(best, 0)
	}
	var n int64
	for _, k := range v.kids {
		n += x.anchored(slot, k)
	}
	return n
}

type taken struct {
	v    *vertex
	qty  int64
	excl bool
}

// each calls f on the children in selection order until f says the need is met.
func (x *ref) each(kids []*vertex, f func(*vertex) bool) {
	for i := range kids {
		kid := kids[i]
		if x.high {
			kid = kids[len(kids)-1-i]
		}
		if f(kid) {
			return
		}
	}
}

func (x *ref) takeDemand(d refDemand, kids []*vertex, log *[]taken) {
	if !d.whole() {
		x.takeDirectKids(d.spec, d.excl, kids, d.per*d.shares, log)
		return
	}
	var made, open int64
	x.each(kids, func(kid *vertex) bool {
		if made == d.shares {
			return true
		}
		if u := x.direct(d.spec, d.excl, kid); u > 0 {
			x.takeDirect(d.spec, d.excl, kid, u, log)
			if open += u; open >= d.per {
				made, open = made+1, 0
			}
		}
		return made == d.shares
	})
}

func (x *ref) takeDirectKids(r Spec, excl bool, kids []*vertex, k int64, log *[]taken) {
	x.each(kids, func(kid *vertex) bool {
		if t := min(x.direct(r, excl, kid), k); t > 0 {
			x.takeDirect(r, excl, kid, t, log)
			k -= t
		}
		return k == 0
	})
}

func (x *ref) takeDirect(r Spec, excl bool, v *vertex, k int64, log *[]taken) {
	if len(v.kids) == 0 {
		v.free -= k
		*log = append(*log, taken{v, k, false})
		return
	}
	for _, d := range refDemands(r.With, excl) {
		x.takeDemand(d, v.kids, log)
	}
	if excl {
		v.free = 0
		*log = append(*log, taken{v, 0, true})
	}
}

func (x *ref) takeDeep(r Spec, excl bool, v *vertex, k int64, log *[]taken) {
	if v.typ == r.Type {
		x.takeDirect(r, excl, v, k, log)
		return
	}
	x.each(v.kids, func(kid *vertex) bool {
		if t := min(x.deep(r, excl, kid), k); t > 0 {
			x.takeDeep(r, excl, kid, t, log)
			k -= t
		}
		return k == 0
	})
}

func (x *ref) takeAnchored(slot Spec, v *vertex, k int64, log *[]taken) {
	if refAnchorsHere(slot, v) {
		some := slot
		some.Count = k
		for _, d := range refDemands([]Spec{some}, false) {
			x.takeDemand(d, v.kids, log)
		}
		return
	}
	x.each(v.kids, func(kid *vertex) bool {
		if t := min(x.anchored(slot, kid), k); t > 0 {
			x.takeAnchored(slot, kid, t, log)
			k -= t
		}
		return k == 0
	})
}

func undo(log []taken) {
	for _, t := range log {
		if t.excl {
			t.v.free = t.v.cap
		} else {
			t.v.free += t.qty
		}
	}
}

// allocate takes the top-level request vertices one after another, each from
// what the ones before it left, and takes nothing if any of them cannot be met.
func (x *ref) allocate(resources []Spec) ([]taken, bool) {
	var log []taken
	if anyTwins(resources) {
		return nil, false
	}
	for _, r := range resources {
		if r.Type == "slot" {
			if x.anchored(r, x.root) < r.Count {
				undo(log)
				return nil, false
			}
			x.takeAnchored(r, x.root, r.Count, &log)
			continue
		}
		if x.deep(r, r.Exclusive, x.root) < r.Count {
			undo(log)
			return nil, false
		}
		x.takeDeep(r, r.Exclusive, x.root, r.Count, &log)
	}
	return log, true
}

func apply(log []taken) {
	for _, t := range log {
		if t.excl {
			t.v.free = 0
		} else {
			t.v.free -= t.qty
		}
	}
}

type refJob struct {
	log        []taken
	start, end int64
}

// window sets the tree to what is free for the whole of [start, end): for
// each vertex, the least it has free at any moment in the window. Moments
// that matter are the window's start and each job start inside it.
func (x *ref) window(jobs map[int64]refJob, start, end int64) {
	moments := []int64{start}
	for _, j := range jobs {
		if j.start > start && j.start < end {
			moments = append(moments, j.start)
		}
	}
	least := map[*vertex]int64{}
	var note func(v *vertex)
	note = func(v *vertex) {
		if f, ok := least[v]; !ok || v.free < f {
			least[v] = v.free
		}
		for _, k := range v.kids {
			note(k)
		}
	}
	for _, m := range moments {
		x.root.reset()
		for _, j := range jobs {
			if j.start <= m && m < j.end {
				apply(j.log)
			}
		}
		note(x.root)
	}
	for v, f := range least {
		v.free = f
	}
}

// foldRef folds the reference tree, in its current state, into the store.
func foldRef(s *Store, v *vertex) *Node {
	runs := make([]Run, 0, len(v.kids))
	for _, k := range v.kids {
		runs = append(runs, Run{foldRef(s, k), 1, 0})
	}
	return s.intern(s.TypeID(v.typ, true), s.PropSet(v.props), v.cap, v.free, runs)
}

func randomCluster(rng *rand.Rand) *vertex {
	node := func(sockets, cores, gpus int, mem int64, fast bool) *vertex {
		n := &vertex{typ: "node", cap: 1, free: 1}
		if fast {
			n.props = []string{"fast"}
		}
		for i := 0; i < sockets; i++ {
			s := &vertex{typ: "socket", cap: 1, free: 1}
			for j := 0; j < cores; j++ {
				s.kids = append(s.kids, &vertex{typ: "core", cap: 1, free: 1})
			}
			for j := 0; j < gpus; j++ {
				s.kids = append(s.kids, &vertex{typ: "gpu", cap: 1, free: 1})
			}
			n.kids = append(n.kids, s)
		}
		n.kids = append(n.kids, &vertex{typ: "memory", cap: mem, free: mem})
		return n
	}
	kinds := [][4]int{{1, 4, 0, 16}, {2, 4, 0, 32}, {2, 8, 1, 64}, {1, 2, 2, 8}}
	cluster := &vertex{typ: "cluster", cap: 1, free: 1}
	for r := 0; r < 2+rng.Intn(3); r++ {
		rack := &vertex{typ: "rack", cap: 1, free: 1}
		for g := 0; g < 1+rng.Intn(3); g++ {
			k := kinds[rng.Intn(len(kinds))]
			fast := rng.Intn(2) == 0
			for i := 0; i < 1+rng.Intn(5); i++ {
				rack.kids = append(rack.kids, node(k[0], k[1], k[2], int64(k[3]), fast))
			}
		}
		cluster.kids = append(cluster.kids, rack)
	}
	return cluster
}

// randomJob draws a request of one of the forms the corpora and the
// benchmarks use, on a cluster > rack > node > (socket > (core, gpu), memory)
// graph. Some cannot be met by the rules (cores are not children of a node).
func randomJob(rng *rand.Rand) []Spec {
	n := func(k int) int64 { return int64(1 + rng.Intn(k)) }
	cores := []Spec{{Type: "core", Count: n(6)}}
	if rng.Intn(3) == 0 {
		cores = append(cores, Spec{Type: "gpu", Count: n(2)})
	}
	socket := Spec{Type: "socket", Count: n(2), With: []Spec{{Type: "core", Count: n(4)}}}
	memory := Spec{Type: "memory", Count: n(24)}
	slot := func(count int64, with ...Spec) Spec { return Spec{Type: "slot", Count: count, With: with} }
	switch rng.Intn(11) {
	case 0: // tasks anchored at sockets
		return []Spec{slot(n(3), cores...)}
	case 1:
		return []Spec{{Type: "node", Count: n(4), With: []Spec{slot(n(2), socket)}}}
	case 2:
		return []Spec{{Type: "node", Count: n(3), With: []Spec{slot(1, socket, memory)}}}
	case 3:
		return []Spec{{Type: "rack", Count: 1, With: []Spec{{Type: "node", Count: n(3), With: []Spec{slot(1, socket)}}}}}
	case 4:
		return []Spec{{Type: "node", Count: n(2), Exclusive: true, With: []Spec{slot(1, memory)}}}
	case 5: // whole nodes, anchored at racks
		return []Spec{slot(n(2), Spec{Type: "node", Count: n(2)})}
	case 6: // two roles that both ask for cores
		return []Spec{slot(n(2), cores...), slot(n(2), Spec{Type: "core", Count: n(3)})}
	case 7: // two slots on one node, both asking for memory
		return []Spec{{Type: "node", Count: n(2), With: []Spec{slot(1, socket, memory), slot(n(2), Spec{Type: "memory", Count: n(8)})}}}
	case 8: // sockets shared, cores below them
		return []Spec{{Type: "socket", Count: n(3), With: []Spec{slot(n(2), cores...)}}}
	case 9: // memory alone, anchored at nodes
		return []Spec{slot(n(3), memory)}
	default: // cannot be met: a node has no cores of its own
		return []Spec{{Type: "node", Count: 1, With: []Spec{slot(1, Spec{Type: "core", Count: n(2)})}}}
	}
}

// TestAgainstExactTree runs random streams of allocations, reservations and
// cancellations on the folded graph and on the exact tree, under both
// selection policies and with constraints, and requires the same verdict and
// start time every time and the same state at every moment after every step.
func TestAgainstExactTree(t *testing.T) {
	fast, err := ParseConstraint(json.RawMessage(`{"properties": ["fast"]}`))
	if err != nil {
		t.Fatal(err)
	}
	var placed, reserved, refused, cancelled int
	defer func() {
		t.Logf("placed now %d, reserved for later %d, refused %d, cancelled %d", placed, reserved, refused, cancelled)
		if placed < 1000 || reserved < 100 || refused < 100 || cancelled < 1000 {
			t.Errorf("the random streams did not exercise every outcome")
		}
	}()
	for seed := int64(0); seed < 60; seed++ {
		rng := rand.New(rand.NewSource(seed))
		x := &ref{root: randomCluster(rng), high: seed%2 == 1}
		s := NewStore()
		s.High = x.high
		g := NewGraph(s, foldRef(s, x.root))
		if seed%3 != 0 { // most seeds clean up after every change, the hardest case for the store
			g.SweepGrowth, g.sweepAt = 1, 0
		}
		jobs := map[int64]refJob{}
		var live []int64
		now := int64(0)
		for step := int64(0); step < 250; step++ {
			switch {
			case len(live) > 0 && rng.Intn(4) == 0:
				i := rng.Intn(len(live))
				id := live[i]
				live = append(live[:i], live[i+1:]...)
				delete(jobs, id)
				cancelled++
				if !g.Cancel(id) {
					t.Fatalf("seed %d step %d: cancel of job %d refused", seed, step, id)
				}
			default:
				spec := randomJob(rng)
				if orSiblings(spec) { // alternatives are tested on their own (TestOrSlots)
					continue
				}
				duration := int64(rng.Intn(4)) * 10 // 0 is "until cancelled"
				x.need = ""
				req := g.NewRequest(spec, duration, "", nil)
				if rng.Intn(4) == 0 {
					x.need = "fast"
					req = g.NewRequest(spec, duration, "fast", fast)
				}
				reserve := rng.Intn(2) == 0
				starts := []int64{now}
				if reserve {
					for _, j := range jobs {
						if j.end > now && j.end != Forever {
							starts = append(starts, j.end)
						}
					}
					sort.Slice(starts, func(a, b int) bool { return starts[a] < starts[b] })
				}
				var log []taken
				want, wantAt := false, int64(0)
				for _, start := range starts {
					x.window(jobs, start, end(start, duration))
					if log, want = x.allocate(spec); want {
						wantAt = start
						break
					}
				}
				var got bool
				var gotAt int64
				if reserve {
					gotAt, got = g.AllocateOrReserve(step, req, now)
				} else {
					got, gotAt = g.Allocate(step, req, now), now
				}
				if got != want || (want && gotAt != wantAt) {
					t.Fatalf("seed %d step %d: folded says %t at %d, exact says %t at %d for %+v",
						seed, step, got, gotAt, want, wantAt, spec)
				}
				switch {
				case !want:
					refused++
				case wantAt > now:
					reserved++
				default:
					placed++
				}
				if want {
					jobs[step] = refJob{log, wantAt, end(wantAt, duration)}
					live = append(live, step)
				}
			}
			if rng.Intn(5) == 0 {
				now += int64(rng.Intn(8))
			}
			for _, at := range []int64{now, now + 5, now + 10, now + 20, now + 35, now + 1000} {
				x.window(jobs, at, at+1)
				if g.Root(at) != foldRef(s, x.root) {
					t.Fatalf("seed %d step %d: folded state at time %d differs from the exact tree", seed, step, at)
				}
			}
		}
		for _, id := range live {
			g.Cancel(id)
		}
		if !g.Empty() {
			t.Fatalf("seed %d: graph did not return to its empty state after every job was cancelled", seed)
		}
	}
}

func TestFolding(t *testing.T) {
	s := NewStore()
	core := s.Leaf("core", 1)
	node := s.Inner("node", []Run{{core, 16, 0}})
	root := s.Inner("cluster", []Run{{node, 1000, 0}})
	if root.Vertices != 17001 {
		t.Fatalf("vertices = %d, want 17001", root.Vertices)
	}
	if s.Nodes() != 3 {
		t.Fatalf("distinct nodes = %d, want 3", s.Nodes())
	}
	g := NewGraph(s, root)
	job := []Spec{{Type: "node", Count: 400, With: []Spec{{Type: "slot", Count: 1, With: []Spec{{Type: "core", Count: 4}}}}}}
	if !g.Allocate(1, g.Request(job), 0) {
		t.Fatal("400 nodes of 4 cores refused on 1,000 free nodes")
	}
	kids := g.Root(0).Kids
	if len(kids) != 2 || kids[0].Count != 400 || kids[1].Count != 600 {
		t.Fatalf("root runs = %+v, want 400 used then 600 free", kids)
	}
	if s.Nodes() > 8 {
		t.Fatalf("allocating on 400 nodes made %d distinct nodes", s.Nodes())
	}
	big := []Spec{{Type: "node", Count: 1001, With: []Spec{{Type: "slot", Count: 1, With: []Spec{{Type: "core", Count: 1}}}}}}
	if g.Satisfiable(g.Request(big)) {
		t.Fatal("1,001 nodes reported satisfiable on 1,000")
	}
	if g.Satisfiable(g.Request([]Spec{{Type: "slot", Count: 1, With: []Spec{{Type: "fpga", Count: 1}}}})) {
		t.Fatal("unknown resource type reported satisfiable")
	}
}

func TestReserveAndResources(t *testing.T) {
	s := NewStore()
	node := s.Inner("node", []Run{{s.Leaf("core", 1), 4, 0}})
	g := NewGraph(s, s.Inner("cluster", []Run{{node, 2, 0}}))
	g.Names = []string{"cluster0", "node0", "core0", "core1", "core2", "core3", "node1", "core4", "core5", "core6", "core7"}
	whole := func(nodes int64) *Request {
		return g.NewRequest([]Spec{{Type: "node", Count: nodes, With: []Spec{
			{Type: "slot", Count: 1, With: []Spec{{Type: "core", Count: 4}}}}}}, 100, "", nil)
	}
	if at, ok := g.AllocateOrReserve(1, whole(2), 0); !ok || at != 0 {
		t.Fatalf("first job: start %d ok %t, want 0 true", at, ok)
	}
	if g.Allocate(2, whole(1), 0) {
		t.Fatal("second job allocated on a full cluster")
	}
	if at, ok := g.AllocateOrReserve(2, whole(1), 0); !ok || at != 100 {
		t.Fatalf("second job: start %d ok %t, want reserved at 100", at, ok)
	}
	if at, ok := g.AllocateOrReserve(3, whole(2), 0); !ok || at != 200 {
		t.Fatalf("third job: start %d ok %t, want reserved at 200", at, ok)
	}
	var out bytes.Buffer
	g.Resources(2, &out)
	want := "/cluster0/node0/core0[1]\n/cluster0/node0/core1[1]\n/cluster0/node0/core2[1]\n/cluster0/node0/core3[1]\n"
	if out.String() != want {
		t.Fatalf("resources of job 2:\n%swant:\n%s", out.String(), want)
	}
	g.Cancel(1)
	g.Cancel(3)
	g.Cancel(2)
	if !g.Empty() {
		t.Fatal("timeline did not return to one empty moment")
	}
}

func TestConstraintParsing(t *testing.T) {
	c, err := ParseConstraint(json.RawMessage(`{"or": [{"properties": ["gpu", "^old"]}, {"not": [{"properties": ["x86"]}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for props, want := range map[string]bool{"gpu": true, "gpu old x86": false, "arm": true, "x86": false} {
		set := map[string]bool{}
		for _, p := range strings.Fields(props) {
			set[p] = true
		}
		if c.holds(set) != want {
			t.Errorf("constraint on {%s} = %t, want %t", props, !want, want)
		}
	}
	if _, err := ParseConstraint(json.RawMessage(`{"nosuch": ["a"]}`)); err == nil {
		t.Error("an unknown constraint operator was accepted")
	}
	hosts, err := ParseConstraint(json.RawMessage(`{"or": [{"hostlist": ["node[08-10],login1"]}, {"ranks": ["3-4", 7]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for prop, want := range map[string]bool{hostProp + "node09": true, hostProp + "node10": true, hostProp + "login1": true,
		hostProp + "node11": false, rankProp + "4": true, rankProp + "7": true, rankProp + "5": false} {
		if hosts.holds(map[string]bool{prop: true}) != want {
			t.Errorf("host constraint on %q = %t, want %t", prop, !want, want)
		}
	}
	if !usesNames(hosts) || usesNames(c) {
		t.Error("usesNames is wrong about which constraint names hosts")
	}
}

// Shared subsystems as pools under the vertex that owns them: storage for the
// whole cluster, a power budget per rack, a local disk per node.
func TestSharedPools(t *testing.T) {
	s := NewStore()
	node := s.Inner("node", []Run{{s.Leaf("core", 1), 4, 0}, {s.Leaf("ssd", 200), 1, 0}})
	rack := s.Inner("rack", []Run{{s.Leaf("power", 10), 1, 0}, {node, 4, 0}})
	g := NewGraph(s, s.Inner("cluster", []Run{{s.Leaf("storage", 100), 1, 0}, {rack, 2, 0}}))
	task := Spec{Type: "slot", Count: 1, With: []Spec{{Type: "core", Count: 4}, {Type: "ssd", Count: 150}}}
	pool := func(typ string, n int64) Spec {
		return Spec{Type: "slot", Count: 1, With: []Spec{{Type: typ, Count: n}}}
	}

	// Cluster-wide storage beside one node: the second job has nodes but no storage.
	withStorage := g.NewRequest([]Spec{pool("storage", 60), {Type: "node", Count: 1, With: []Spec{task}}}, 100, "", nil)
	if !g.Allocate(1, withStorage, 0) {
		t.Fatal("first storage job did not fit")
	}
	if g.Allocate(2, withStorage, 0) {
		t.Fatal("second storage job fit with 40 of 100 storage left")
	}
	if at, ok := g.AllocateOrReserve(2, withStorage, 0); !ok || at != 100 {
		t.Fatalf("second storage job: start %d ok %t, want reserved at 100", at, ok)
	}

	// A rack's power budget: 6 of 10 per job, so one job a rack.
	powered := g.NewRequest([]Spec{{Type: "rack", Count: 1, With: []Spec{
		pool("power", 6), {Type: "node", Count: 1, With: []Spec{task}}}}}, 50, "", nil)
	for id := int64(3); id <= 4; id++ {
		if !g.Allocate(id, powered, 0) {
			t.Fatalf("power job %d did not fit", id)
		}
	}
	if g.Allocate(5, powered, 0) {
		t.Fatal("third power job fit with 4 of 10 power left in each rack")
	}
	if at, ok := g.AllocateOrReserve(5, powered, 0); !ok || at != 50 {
		t.Fatalf("third power job: start %d ok %t, want reserved at 50", at, ok)
	}
	for id := int64(1); id <= 5; id++ {
		g.Cancel(id)
	}
	if !g.Empty() {
		t.Fatal("timeline did not return to one empty moment")
	}
}

// TestChooseByID: when ids repeat across parents (cores 0-3 on the first
// socket of every node, 4-7 on the second), the best bundles are the ones
// with the lowest ids wherever they are, not the first ones met.
func TestChooseByID(t *testing.T) {
	s := NewStore()
	s.IDs = true
	core := s.Leaf("core", 1)
	socket0 := s.Inner("socket", []Run{{core, 4, 1}})
	socket1 := s.Inner("socket", []Run{{core, 4, 5}})
	node := s.Inner("node", []Run{{socket0, 1, 1}, {socket1, 1, 2}})
	g := NewGraph(s, s.Inner("cluster", []Run{{node, 2, 1}}))
	g.Names = []string{"c",
		"node0", "socket0", "core0", "core1", "core2", "core3", "socket1", "core4", "core5", "core6", "core7",
		"node1", "socket0", "core0", "core1", "core2", "core3", "socket1", "core4", "core5", "core6", "core7"}

	// Six slots of one core: cores 0, 1, 2 of the first socket of both nodes.
	slots := g.Request([]Spec{{Type: "slot", Count: 6, With: []Spec{{Type: "core", Count: 1}}}})
	if !g.Allocate(1, slots, 0) {
		t.Fatal("six cores do not fit")
	}
	var out bytes.Buffer
	g.Resources(1, &out)
	want := "/c/node0/socket0/core0[1]\n/c/node0/socket0/core1[1]\n/c/node0/socket0/core2[1]\n" +
		"/c/node1/socket0/core0[1]\n/c/node1/socket0/core1[1]\n/c/node1/socket0/core2[1]\n"
	if out.String() != want {
		t.Fatalf("got\n%swant\n%s", out.String(), want)
	}
	// Two sockets with a core each: of what is left, the first socket of each node.
	sockets := g.Request([]Spec{{Type: "socket", Count: 2, With: []Spec{
		{Type: "slot", Count: 1, With: []Spec{{Type: "core", Count: 1}}}}}})
	if !g.Allocate(2, sockets, 0) {
		t.Fatal("two sockets do not fit")
	}
	out.Reset()
	g.Resources(2, &out)
	if want := "/c/node0/socket0/core3[1]\n/c/node1/socket0/core3[1]\n"; out.String() != want {
		t.Fatalf("got\n%swant\n%s", out.String(), want)
	}
	// Seven more cores cannot be split evenly between equal ids. Which twin is
	// taken is not fixed, only how many.
	if !g.Allocate(3, g.Request([]Spec{{Type: "slot", Count: 7, With: []Spec{{Type: "core", Count: 1}}}}), 0) {
		t.Fatal("seven cores do not fit")
	}
	out.Reset()
	g.Resources(3, &out)
	if n := strings.Count(out.String(), "\n"); n != 7 {
		t.Fatalf("seven cores asked, %d given:\n%s", n, out.String())
	}
	if g.Allocate(4, g.Request([]Spec{{Type: "slot", Count: 2, With: []Spec{{Type: "core", Count: 1}}}}), 0) {
		t.Fatal("one core is left, two were given")
	}
	for id := int64(1); id <= 3; id++ {
		g.Cancel(id)
	}
	if !g.Empty() {
		t.Fatal("the graph is not empty after every job is cancelled")
	}
}

// TestSubsystems: a graph file with three hierarchies over the same nodes.
// The request is matched in containment; the network and the software
// subsystem each say which nodes fit, and only nodes in both answers are used.
func TestSubsystems(t *testing.T) {
	type meta = map[string]any
	var nodes, edges []meta
	add := func(id int, typ, name string, props map[string]string, paths ...string) {
		m := meta{"type": typ, "name": name, "id": id, "paths": meta{}}
		if props != nil {
			m["properties"] = props
		}
		for _, p := range paths {
			m["paths"].(meta)[p] = "/" + name
		}
		nodes = append(nodes, meta{"id": strconv.Itoa(len(nodes)), "metadata": m})
	}
	link := func(subsystem string, from, to int) {
		edges = append(edges, meta{"source": strconv.Itoa(from), "target": strconv.Itoa(to),
			"metadata": meta{"subsystem": subsystem}})
	}
	// Containment: a cluster (0), two racks (1, 2), three nodes each (3..8), two cores a node.
	add(0, "cluster", "c", nil, "containment")
	add(0, "rack", "rack0", nil, "containment")
	add(1, "rack", "rack1", nil, "containment")
	link("containment", 0, 1)
	link("containment", 0, 2)
	for n := 0; n < 6; n++ {
		add(n, "node", "node"+strconv.Itoa(n), nil, "containment", "network", "software")
		link("containment", 1+n/3, 3+n)
	}
	for n := 0; n < 6; n++ {
		for c := 0; c < 2; c++ {
			add(2*n+c, "core", "core"+strconv.Itoa(2*n+c), nil, "containment")
			link("containment", 3+n, len(nodes)-1)
		}
	}
	// Network cuts across the racks: nodes 0-3 on InfiniBand, 4-5 on Ethernet.
	add(0, "switch", "ib0", map[string]string{"fabric": "infiniband"}, "network")
	add(1, "switch", "eth0", map[string]string{"fabric": "ethernet"}, "network")
	ib, eth := len(nodes)-2, len(nodes)-1
	for n := 0; n < 6; n++ {
		if n < 4 {
			link("network", ib, 3+n)
		} else {
			link("network", eth, 3+n)
		}
	}
	// Software is not a tree: node3 and node4 have both packages.
	add(0, "package", "gromacs", nil, "software")
	add(1, "package", "lammps", nil, "software")
	gromacs, lammps := len(nodes)-2, len(nodes)-1
	for _, n := range []int{1, 3, 4} {
		link("software", gromacs, 3+n)
	}
	for _, n := range []int{3, 4, 5} {
		link("software", lammps, 3+n)
	}
	blob, err := json.Marshal(meta{"graph": meta{"nodes": nodes, "edges": edges}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "graph.json")
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		t.Fatal(err)
	}
	g, _, err := LoadJGF(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(g.Subsystems(), ","); got != "network,software" {
		t.Fatalf("subsystems %q", got)
	}

	job := func(nodes int, duration int, subsystems string) *Request {
		t.Helper()
		text := fmt.Sprintf(`{"resources": [{"type": "slot", "count": %d, "with": [{"type": "node", "count": 1,
			"with": [{"type": "core", "count": 2}]}]}],
			"attributes": {"system": {"duration": %d}}, "requires": %s}`, nodes, duration, subsystems)
		req, err := g.ParseJobspec([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	held := func(id int64) string {
		var out bytes.Buffer
		g.Resources(id, &out)
		var nodes []string // the nodes held, without their cores
		for _, line := range strings.Fields(out.String()) {
			if !strings.Contains(line, "core") {
				nodes = append(nodes, line)
			}
		}
		return strings.Join(nodes, " ")
	}
	const both = `{"network": [{"type": "switch", "properties": ["fabric=infiniband"], "with": [{"type": "node"}]}],
		"software": [{"type": "package", "name": "gromacs", "with": [{"type": "node"}]}]}`

	// InfiniBand is nodes 0-3, gromacs is nodes 1, 3, 4: both is nodes 1 and 3.
	if !g.Allocate(1, job(2, 10, both), 0) {
		t.Fatal("two nodes with InfiniBand and gromacs do not fit")
	}
	if got, want := held(1), "/c/rack0/node1[1] /c/rack1/node3[1]"; got != want {
		t.Fatalf("held %q, want %q", got, want)
	}
	if g.Satisfiable(job(3, 10, both)) {
		t.Fatal("three nodes have InfiniBand and gromacs; there are two")
	}
	// The same request again has to wait for the first to end.
	if at, ok := g.AllocateOrReserve(2, job(1, 10, both), 0); !ok || at != 10 {
		t.Fatalf("reserved at %d (%t), want 10", at, ok)
	}
	// One subsystem alone: lammps is nodes 3, 4, 5, and node3 is busy until 10.
	if !g.Allocate(3, job(2, 5, `{"software": [{"type": "package", "name": "lammps"}]}`), 0) {
		t.Fatal("two nodes with lammps do not fit")
	}
	if got, want := held(3), "/c/rack1/node4[1] /c/rack1/node5[1]"; got != want {
		t.Fatalf("held %q, want %q", got, want)
	}
	// No subsystem asked: the first free node.
	if !g.Allocate(4, job(1, 5, `{}`), 0) || held(4) != "/c/rack0/node0[1]" {
		t.Fatalf("a plain request held %q", held(4))
	}
	if _, err := g.ParseJobspec([]byte(`{"resources": [{"type": "node", "count": 1}],
		"attributes": {"system": {"requires": {"power": [{"type": "pdu"}]}}}}`)); err == nil {
		t.Fatal("a subsystem the graph does not have was accepted")
	}
	g.sweepAt = 0 // a cleanup must keep the masks
	g.sweep()
	for id := int64(1); id <= 4; id++ {
		g.Cancel(id)
	}
	if !g.Empty() {
		t.Fatal("the graph is not empty after every job is cancelled")
	}
	if !g.Allocate(5, job(2, 10, both), 0) || held(5) != "/c/rack0/node1[1] /c/rack1/node3[1]" {
		t.Fatalf("after cleanup and cancel the request held %q", held(5))
	}
	g.Cancel(5)

	// A subsystem in its own file, as fluxq registers them. This one shares
	// nothing with the tree: it says what the cluster as a whole has.
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	apps := write("apps.json", `{"graph": {"nodes": [
		{"id": "0", "metadata": {"type": "cluster", "name": "sw"}},
		{"id": "1", "metadata": {"type": "lammps", "name": "lammps1"}},
		{"id": "2", "metadata": {"type": "kokkos", "name": "kokkos2"}},
		{"id": "3", "metadata": {"type": "gromacs", "name": "gromacs3"}}],
		"edges": [{"source": "0", "target": "1"}, {"source": "1", "target": "2"}, {"source": "0", "target": "3"}]}}`)
	if err := g.AddSubsystem("apps", apps); err != nil {
		t.Fatal(err)
	}
	const kokkos = `[{"type": "lammps", "count": 1, "with": [{"type": "kokkos", "count": 1}]}]`
	if !g.Allocate(6, job(1, 5, `{"apps": `+kokkos+`}`), 0) || held(6) != "/c/rack0/node0[1]" {
		t.Fatalf("lammps with kokkos is on the cluster; the request held %q", held(6))
	}
	if g.Satisfiable(job(1, 5, `{"apps": [{"type": "gromacs", "with": [{"type": "kokkos"}]}]}`)) {
		t.Fatal("gromacs with kokkos is not on the cluster")
	}
	// And one that names nodes of the tree: the licence is on node2 only.
	licences := write("licences.json", `{"graph": {"nodes": [
		{"id": "0", "metadata": {"type": "licence", "name": "matlab"}},
		{"id": "1", "metadata": {"type": "node", "name": "node2"}}],
		"edges": [{"source": "0", "target": "1"}]}}`)
	g.Cancel(6) // a subsystem is added while nothing is held
	if err := g.AddSubsystem("licences", licences); err != nil {
		t.Fatal(err)
	}
	if !g.Allocate(7, job(1, 5, `{"licences": [{"type": "licence", "name": "matlab"}], "apps": `+kokkos+`}`), 0) ||
		held(7) != "/c/rack0/node2[1]" {
		t.Fatalf("the matlab licence is on node2; the request held %q", held(7))
	}
}

// Slots side by side are alternatives, read as Fluxion's flexible traverser
// reads them: the mix that makes the most bundles, the slot written first made
// first, as many kept as the last slot asks for.
func TestOrSlots(t *testing.T) {
	s := NewStore()
	socket := s.Inner("socket", []Run{{s.Leaf("core", 1), 18, 0}, {s.Leaf("gpu", 1), 1, 0}})
	g := NewGraph(s, s.Inner("cluster", []Run{{s.Inner("node", []Run{{socket, 2, 0}}), 1, 0}}))
	small := Spec{Type: "slot", Count: 1, With: []Spec{{Type: "core", Count: 8}, {Type: "gpu", Count: 1}}}
	big := Spec{Type: "slot", Count: 1, With: []Spec{{Type: "core", Count: 10}}}
	req := g.NewRequest([]Spec{{Type: "socket", Count: 1, With: []Spec{small, big}}}, 0, "", nil)
	if req.refused() {
		t.Fatalf("slots side by side were refused: %s", req.Invalid)
	}
	held := func(id int64) string {
		var out bytes.Buffer
		g.Resources(id, &out)
		return out.String()
	}
	// A socket makes two bundles (8 cores and the GPU, then 10 cores) and one
	// is kept: the first job gets the first, the second what is left of the
	// same socket, the third and fourth the same on the other socket.
	for id := int64(1); id <= 4; id++ {
		if !g.Allocate(id, req, 0) {
			t.Fatalf("job %d did not fit", id)
		}
	}
	if g.Allocate(5, req, 0) {
		t.Fatal("a fifth job fit on two sockets")
	}
	if a, b := strings.Count(held(1), "\n"), strings.Count(held(2), "\n"); a != 9 || b != 10 {
		t.Fatalf("jobs hold %d and %d vertices, want 9 (8 cores and a GPU) and 10 (cores)", a, b)
	}
	if strings.SplitN(held(1), "/", 5)[3] != strings.SplitN(held(2), "/", 5)[3] {
		t.Fatalf("the first two jobs are not on one socket:\n%s%s", held(1), held(2))
	}
	for id := int64(1); id <= 4; id++ {
		g.Cancel(id)
	}
	if !g.Empty() {
		t.Fatal("graph not empty after cancelling every job")
	}

	// At the top of a request the group is anchored like any slot. Each
	// socket makes two bundles, so four are there and three cannot be asked
	// for by a group whose slots each want five.
	two := g.NewRequest([]Spec{small, big}, 0, "", nil)
	if !g.Allocate(1, two, 0) || !g.Allocate(2, two, 0) {
		t.Fatal("anchored alternatives did not fit twice")
	}
	g.Cancel(1)
	g.Cancel(2)
	small.Count, big.Count = 5, 5
	if g.Allocate(1, g.NewRequest([]Spec{small, big}, 0, "", nil), 0) {
		t.Fatal("five bundles fit where four can be made")
	}

	// xor_slot: exactly one of the alternatives, the first that fits.
	job := `{"resources":[{"type":"socket","count":1,"with":[
		{"type":"xor_slot","count":1,"with":[{"type":"core","count":8},{"type":"gpu","count":2}]},
		{"type":"xor_slot","count":1,"with":[{"type":"core","count":10}]}]}]}`
	xor, err := g.ParseJobspec([]byte(job))
	if err != nil || len(xor.Else) != 1 {
		t.Fatalf("xor_slot jobspec: %v, %d other readings", err, len(xor.Else))
	}
	if !g.Allocate(1, xor, 0) || strings.Count(held(1), "\n") != 10 {
		t.Fatalf("the reading that fits (10 cores) was not taken:\n%s", held(1))
	}
}

// A vertex the file marks as down is never given to a job, but a request that
// needs it is still one that could be met.
func TestDownVertices(t *testing.T) {
	file := filepath.Join(t.TempDir(), "g.json")
	doc := `{"graph":{"nodes":[
	 {"id":"0","metadata":{"type":"cluster","name":"c0","paths":{"containment":"/c0"}}},
	 {"id":"1","metadata":{"type":"node","name":"n0","paths":{"containment":"/c0/n0"}}},
	 {"id":"2","metadata":{"type":"node","name":"n1","status":1,"paths":{"containment":"/c0/n1"}}},
	 {"id":"3","metadata":{"type":"core","name":"core0","paths":{"containment":"/c0/n0/core0"}}},
	 {"id":"4","metadata":{"type":"core","name":"core1","paths":{"containment":"/c0/n1/core1"}}}],
	 "edges":[{"source":"0","target":"1"},{"source":"0","target":"2"},{"source":"1","target":"3"},{"source":"2","target":"4"}]}}`
	if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	g, _, err := LoadJGF(file)
	if err != nil {
		t.Fatal(err)
	}
	one := g.Request([]Spec{{Type: "node", Count: 1, With: []Spec{{Type: "core", Count: 1}}}})
	both := g.Request([]Spec{{Type: "node", Count: 2, With: []Spec{{Type: "core", Count: 1}}}})
	if g.Allocate(1, both, 0) {
		t.Fatal("a job was placed on a node that is down")
	}
	if !g.Satisfiable(both) {
		t.Fatal("a request that needs the down node is not satisfiable")
	}
	if !g.Allocate(1, one, 0) || g.Allocate(2, one, 0) {
		t.Fatal("want exactly one job on the node that is up")
	}
	var out bytes.Buffer
	g.Resources(1, &out)
	if !strings.Contains(out.String(), "/c0/n0") {
		t.Fatalf("the job is not on n0:\n%s", out.String())
	}
}

// A leaf of another subsystem that is not in the tree is a pool: jobs take
// from it for as long as they run, and wait for it like for anything else.
func TestSubsystemPools(t *testing.T) {
	dir := t.TempDir()
	graph := filepath.Join(dir, "g.json")
	var nodes, edges []string
	nodes = append(nodes, `{"id":"0","metadata":{"type":"cluster","name":"c","paths":{"containment":"/c"}}}`)
	for i := 0; i < 4; i++ {
		nodes = append(nodes, fmt.Sprintf(`{"id":"%d","metadata":{"type":"node","name":"node%d","paths":{"containment":"/c/node%d"}}}`, i+1, i, i))
		edges = append(edges, fmt.Sprintf(`{"source":"0","target":"%d"}`, i+1))
	}
	// In the file itself: a power budget for the whole machine, in kW.
	nodes = append(nodes, `{"id":"9","metadata":{"type":"budget","name":"kw","size":10,"paths":{"power":"/kw"}}}`,
		`{"id":"8","metadata":{"type":"plant","name":"plant","paths":{"power":"/plant"}}}`)
	edges = append(edges, `{"source":"8","target":"9","metadata":{"subsystem":"power"}}`)
	doc := `{"graph":{"nodes":[` + strings.Join(nodes, ",") + `],"edges":[` + strings.Join(edges, ",") + `]}}`
	if err := os.WriteFile(graph, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	g, _, err := LoadJGF(graph)
	if err != nil {
		t.Fatal(err)
	}
	// In a file of its own: two seats of one licence, five of another.
	licences := filepath.Join(dir, "licences.json")
	if err := os.WriteFile(licences, []byte(`{"graph":{"nodes":[
		{"id":"0","metadata":{"type":"server","name":"flexlm"}},
		{"id":"1","metadata":{"type":"licence","name":"matlab","size":2}},
		{"id":"2","metadata":{"type":"licence","name":"ansys","size":5}}],
		"edges":[{"source":"0","target":"1"},{"source":"0","target":"2"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := g.AddSubsystem("licences", licences); err != nil {
		t.Fatal(err)
	}
	job := func(duration int, requires string) *Request {
		t.Helper()
		req, err := g.ParseJobspec([]byte(fmt.Sprintf(`{"resources":[{"type":"node","count":1}],
			"attributes":{"system":{"duration":%d,"requires":%s}}}`, duration, requires)))
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	held := func(id int64) string {
		var out bytes.Buffer
		g.Resources(id, &out)
		return strings.Join(strings.Fields(out.String()), " ")
	}
	matlab := job(10, `{"licences":[{"type":"licence","name":"matlab","take":1}]}`)
	if !g.Allocate(1, matlab, 0) || !g.Allocate(2, matlab, 0) {
		t.Fatal("two jobs with a matlab seat each do not fit")
	}
	if got, want := held(2), "/c/node1[1] /c/matlab[1]"; got != want {
		t.Fatalf("held %q, want %q", got, want)
	}
	// Two nodes are free but both seats are out until 10.
	if g.Allocate(3, matlab, 0) {
		t.Fatal("a third seat of two was given")
	}
	if at, ok := g.AllocateOrReserve(3, matlab, 0); !ok || at != 10 {
		t.Fatalf("the third job starts at %d (%t), want 10", at, ok)
	}
	// Another licence and the power budget are not touched by that.
	both := job(10, `{"licences":[{"type":"server","with":[{"type":"licence","name":"ansys","take":5}]}],
		"power":[{"type":"budget","take":6}]}`)
	if !g.Allocate(4, both, 0) {
		t.Fatal("five ansys seats and 6 kW do not fit")
	}
	if got, want := held(4), "/c/node2[1] /c/ansys[5] /c/kw[6]"; got != want {
		t.Fatalf("held %q, want %q", got, want)
	}
	if g.Allocate(5, job(10, `{"power":[{"type":"budget","take":6}]}`), 0) {
		t.Fatal("6 kW were given with 4 of 10 left")
	}
	if g.Satisfiable(job(10, `{"power":[{"type":"budget","take":11}]}`)) {
		t.Fatal("11 kW of 10 is satisfiable")
	}
	if g.Satisfiable(job(10, `{"licences":[{"type":"licence","name":"abaqus","take":1}]}`)) {
		t.Fatal("a licence the server does not have is satisfiable")
	}
	if _, err := g.ParseJobspec([]byte(`{"resources":[{"type":"node","count":1}],
		"attributes":{"system":{"requires":{"licences":[{"type":"server","take":1}]}}}}`)); err == nil {
		t.Fatal("taking from a vertex that is not a pool was accepted")
	}
	for id := int64(1); id <= 4; id++ {
		g.Cancel(id)
	}
	if !g.Empty() {
		t.Fatal("the graph is not empty after every job is cancelled")
	}
}

// One machine walked along two hierarchies: a request written against the
// network asks for nodes by switch, one written against containment by rack,
// and a job placed in either is held in both.
func TestViews(t *testing.T) {
	// Two racks of three nodes with four cores each. Three switches, each
	// with one node of each rack: switch i has node i and node i+3.
	var nodes, edges []string
	add := func(id int, typ, name string, paths string) {
		nodes = append(nodes, fmt.Sprintf(`{"id":"%d","metadata":{"type":"%s","name":"%s","paths":{%s}}}`, id, typ, name, paths))
	}
	edge := func(a, b int, subsystem string) {
		edges = append(edges, fmt.Sprintf(`{"source":"%d","target":"%d","metadata":{"subsystem":"%s"}}`, a, b, subsystem))
	}
	add(0, "cluster", "c", `"containment":"/c","network":"/c"`)
	id := 1
	for r := 0; r < 2; r++ {
		rack := id
		add(rack, "rack", fmt.Sprintf("rack%d", r), `"containment":"/c/rack"`)
		edge(0, rack, "containment")
		id++
		for n := 0; n < 3; n++ {
			node := id
			add(node, "node", fmt.Sprintf("node%d", r*3+n), `"containment":"/c/rack/node","network":"/c/switch/node"`)
			edge(rack, node, "containment")
			id++
			for c := 0; c < 4; c++ {
				add(id, "core", fmt.Sprintf("core%d", c), `"containment":"/c/rack/node/core"`)
				edge(node, id, "containment")
				id++
			}
		}
	}
	nodeID := func(n int) int { return 2 + (n/3)*16 + (n%3)*5 }
	for sw := 0; sw < 3; sw++ {
		add(id, "switch", fmt.Sprintf("switch%d", sw), `"network":"/c/switch"`)
		edge(0, id, "network")
		edge(id, nodeID(sw), "network")
		edge(id, nodeID(sw+3), "network")
		id++
	}
	file := filepath.Join(t.TempDir(), "g.json")
	doc := `{"graph":{"nodes":[` + strings.Join(nodes, ",") + `],"edges":[` + strings.Join(edges, ",") + `]}}`
	if err := os.WriteFile(file, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := LoadViews(file, Options{}, []string{"containment", "network"})
	if err != nil {
		t.Fatal(err)
	}
	job := func(subsystem, resources string) (*Graph, *Request) {
		t.Helper()
		g, req, err := v.Parse([]byte(fmt.Sprintf(`{"resources":%s,"attributes":{"system":{"duration":10,"subsystem":"%s"}}}`,
			resources, subsystem)))
		if err != nil {
			t.Fatal(err)
		}
		return g, req
	}
	held := func(id int64) string {
		var out bytes.Buffer
		v.Resources(id, &out)
		var nodes []string
		for _, line := range strings.Fields(out.String()) {
			if parts := strings.Split(line, "/"); len(parts) == 4 && strings.HasPrefix(parts[3], "node") {
				nodes = append(nodes, parts[2]+"/"+parts[3])
			}
		}
		return strings.Join(nodes, " ")
	}
	const twoPerSwitch = `[{"type":"switch","count":1,"with":[{"type":"node","count":2,"exclusive":true,
		"with":[{"type":"slot","count":1,"with":[{"type":"core","count":4}]}]}]}]`
	const oneNode = `[{"type":"node","count":1,"exclusive":true,"with":[{"type":"slot","count":1,"with":[{"type":"core","count":4}]}]}]`

	// Two nodes on one switch: node0 and node3, one from each rack.
	g, req := job("network", twoPerSwitch)
	if !v.Allocate(1, g, req, 0) || held(1) != "switch0/node0[1] switch0/node3[1]" {
		t.Fatalf("two nodes on one switch held %q", held(1))
	}
	// Containment sees them as taken: its first free node is node1.
	g, req = job("containment", oneNode)
	if !v.Allocate(2, g, req, 0) || held(2) != "rack0/node1[1]" {
		t.Fatalf("a node by rack held %q", held(2))
	}
	// And the network sees that one: switch1 has lost node1, so the next two
	// nodes on one switch are on switch2.
	g, req = job("network", twoPerSwitch)
	if !v.Allocate(3, g, req, 0) || held(3) != "switch2/node2[1] switch2/node5[1]" {
		t.Fatalf("two more nodes on one switch held %q", held(3))
	}
	// No switch has two free nodes now, until the first jobs end at 10.
	if v.Allocate(4, g, req, 0) {
		t.Fatal("two nodes on one switch fit where none has two free")
	}
	if at, ok := v.AllocateOrReserve(4, g, req, 0); !ok || at != 10 {
		t.Fatalf("reserved at %d (%t), want 10", at, ok)
	}
	// A whole rack, asked of containment, has to wait for the same moment,
	// and then the network job reserved there is in its way until 20.
	g, req = job("containment", `[{"type":"rack","count":1,"exclusive":true,"with":[{"type":"node","count":3,
		"with":[{"type":"slot","count":1,"with":[{"type":"core","count":4}]}]}]}]`)
	if at, ok := v.AllocateOrReserve(5, g, req, 0); !ok || at != 20 {
		t.Fatalf("a whole rack starts at %d (%t), want 20", at, ok)
	}
	// What is held is the same in both views at every moment.
	if err := v.Check(); err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 5; id++ {
		v.Cancel(id)
	}
	if !v.Empty() {
		t.Fatal("the views are not empty after every job is cancelled")
	}
	// The other hierarchy is still there to be asked as a mask. The network
	// shares the cluster vertex with containment, which must not make the
	// mask speak for the cluster.
	g, req, err = v.Parse([]byte(`{"resources":` + oneNode + `,"attributes":{"system":{"duration":10,
		"requires":{"network":[{"type":"switch","name":"switch1","with":[{"type":"node"}]}]}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Allocate(6, g, req, 0) || held(6) != "rack0/node1[1]" {
		t.Fatalf("a node on switch1, asked of containment, held %q", held(6))
	}
	v.Cancel(6)
	if _, _, err := v.Parse([]byte(`{"resources":[],"attributes":{"system":{"subsystem":"power"}}}`)); err == nil {
		t.Fatal("a request written against a hierarchy that is not a view was accepted")
	}
}
