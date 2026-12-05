package fold

import (
	"math"
	"sort"
)

// Req is one vertex of a request tree (a jobspec's resources section)
// without its count: the pattern one matched vertex has to satisfy. Patterns
// are hash-consed like nodes, so equal subtrees of different jobs share
// answers, and so do "4 cores" and "16 cores", which ask for different
// amounts of the same thing.
type Req struct {
	ID   int32
	Type int16
	// Slot marks the virtual vertex that bundles the resources of one task
	// slot. Everything below a slot is held exclusively.
	Slot bool
	Excl bool
	// Cons is the interned constraint the matched vertex must meet (0: none).
	Cons int32
	Kids []Want
	// Alts is set for an or-group: slots written side by side, of which any
	// mix may be made (or.go). It has no Kids of its own.
	Alts []Want
}

// Want is a pattern and how many units of it are asked for.
type Want struct {
	Req *Req
	N   Count
}

// Count is how many units a request vertex asks for: exactly Min, or as many
// as there are from Min up to Max in steps (Min, Min+Operand, ... for '+';
// Min, Min*Operand, ... for '*'; Min, Min^Operand, ... for '^').
type Count struct {
	Min, Max int64
	Op       byte
	Operand  int64
}

// Exactly is the count of a request vertex that asks for n units.
func Exactly(n int64) Count { return Count{n, n, '+', 1} }

// pick returns how many units to take when have are there: the largest
// allowed count that fits, or 0 when not even Min does. It is Fluxion's
// calc_count.
func (c Count) pick(have int64) int64 {
	if c.Min > c.Max || c.Min > have {
		return 0
	}
	top := min(have, c.Max)
	switch c.Op {
	case '+':
		return top - (top-c.Min)%max(c.Operand, 1)
	case '*':
		n := c.Min
		for c.Operand > 1 && n*c.Operand <= top {
			n *= c.Operand
		}
		return n
	case '^':
		n := c.Min
		for c.Operand > 1 && n > 1 {
			next := n
			for i := int64(1); i < c.Operand && next <= top; i++ {
				next *= n
			}
			if next > top {
				break
			}
			n = next
		}
		return n
	}
	return c.Min
}

// Rec records where a job's resources came from, as ordinals into the run
// lists, so the job can be released later whatever has happened around it.
// It applies to Span consecutive children starting at Ord.
type Rec struct {
	Ord, Span int32
	Qty       int64 // taken from a pool vertex
	Excl      bool  // the vertex is held exclusively
	Kids      []Rec
}

// The matching rules are Fluxion's.
//
//   - A request vertex below another matches among the direct children of
//     the vertex its parent matched. `node > slot > core` finds cores that are
//     children of the node, not cores under a socket under the node.
//   - A slot is virtual. Below a matched vertex, its bundles are made of that
//     vertex's direct children. At the top of a request it is anchored: each
//     bundle is made of the direct children of one vertex, somewhere in the
//     graph. A task's cores and memory are never gathered from two nodes.
//   - A request vertex at the top of a request matches at any depth.
//
// So there are three ways to ask how much of a pattern a subtree holds, and
// each is remembered separately.
const (
	direct   = iota // the vertex itself is the candidate
	deep            // any vertex at or below (top of a request, not a slot)
	anchored        // bundles of a top-level slot at or below
)

type allocKey struct {
	req, node int32
	k         int64
	mode      int8
}

// selKey names a question asked while choosing by id: about one request
// pattern under one node, for one threshold and number of ties.
type selKey struct {
	req, node int32
	mode      int8
	t, tie    int64
}

type plan struct {
	node *Node
	rec  Rec
}

// demand is what sibling request vertices ask of the children of the vertex
// they sit under: shares bundles of per units each. A plain request vertex is
// one share. A slot is virtual: N slots ask for N shares of each member.
type demand struct {
	req         *Req
	per, shares int64
}

func addDemand(out []demand, r *Req, per, shares int64) []demand {
	for i := range out {
		if out[i].req == r && out[i].per == per {
			out[i].shares += shares
			return out
		}
	}
	return append(out, demand{r, per, shares})
}

// bundlesAt returns what one bundle of the slot asks of the children in runs,
// and how many bundles they can make. A member with a count range takes as
// much as the children hold, as in Fluxion.
func (s *Store) bundlesAt(slot *Req, runs []Run) ([]demand, int64) {
	var out []demand
	for _, m := range slot.Kids {
		per := m.N.pick(s.available(m.Req, runs, direct))
		if per == 0 {
			return nil, 0
		}
		out = addDemand(out, m.Req, per, 1)
	}
	best := int64(-1)
	for _, d := range out {
		if got := s.shares(d.req, runs, d.per) / d.shares; best < 0 || got < best {
			best = got
		}
	}
	return out, max(best, 0)
}

// demandsAt returns what sibling request vertices ask of the children in
// runs, or false when one of them cannot be met there.
func (s *Store) demandsAt(kids []Want, runs []Run) ([]demand, bool) {
	out := make([]demand, 0, len(kids))
	for _, w := range kids {
		if !w.Req.Slot {
			per := w.N.pick(s.available(w.Req, runs, direct))
			if per == 0 {
				return nil, false
			}
			out = addDemand(out, w.Req, per, 1)
			continue
		}
		members, bundles := s.bundlesAt(w.Req, runs)
		n := w.N.pick(bundles)
		if n == 0 {
			return nil, false
		}
		for _, d := range members {
			out = addDemand(out, d.req, d.per, d.shares*n)
		}
	}
	return out, true
}

// granular reports whether r takes pool vertices whole. Fluxion gives a job
// that holds a pool exclusively the whole vertex: a slot that asks for 1 GB
// where memory comes in 2 GB vertices gets one vertex, and a slot that asks
// for 3 GB gets two.
func granular(r *Req) bool { return r.Excl && !r.Slot && len(r.Kids) == 0 }

// pack makes shares of per units out of whole vertices of u units, at most
// left vertices and at most want shares. open is what the share being filled
// already holds. It returns the vertices used, the shares finished and what
// the share left open holds.
func pack(u, left, per, open, want int64) (taken, made, rest int64) {
	if want <= 0 {
		return 0, 0, open
	}
	if open > 0 {
		need := (per - open + u - 1) / u
		if need > left {
			return left, 0, open + left*u
		}
		taken, made = need, 1
	}
	each := (per + u - 1) / u
	more := min(want-made, (left-taken)/each)
	taken, made = taken+more*each, made+more
	if made < want && taken < left {
		rest = (left - taken) * u
		taken = left
	}
	return taken, made, rest
}

// order returns the runs in the order children are chosen from: by id when
// ids are kept, as they stand otherwise, and from the far end under High.
func (s *Store) order(runs []Run) []int {
	idx := make([]int, len(runs))
	for i := range idx {
		idx[i] = i
	}
	if s.IDs {
		sort.SliceStable(idx, func(a, b int) bool { return runs[idx[a]].Base < runs[idx[b]].Base })
	}
	if s.High {
		for i, j := 0, len(idx)-1; i < j; i, j = i+1, j-1 {
			idx[i], idx[j] = idx[j], idx[i]
		}
	}
	return idx
}

// fits reports whether the inner vertex n can be one unit of r, leaving its
// children aside: not held by another job, untouched if r wants it to itself,
// and meeting r's constraint.
func (s *Store) fits(r *Req, n *Node) bool {
	return n.Free > 0 && !(r.Excl && n.Used) && s.allows(r.Cons, n.Props)
}

// units returns how many units of r the subtree n holds, in the given mode:
// quantity for a pool, vertices that satisfy r otherwise, bundles for a slot.
func (s *Store) units(r *Req, n *Node, mode int8) int64 {
	if mode == direct && n.Type != r.Type {
		return 0
	}
	if mode == deep && n.Type == r.Type {
		mode = direct
	}
	key := uint64(uint32(r.ID))<<34 | uint64(mode)<<32 | uint64(uint32(n.ID))
	if v, ok := s.unitMemo[key]; ok {
		s.UnitHits++
		return v
	}
	s.UnitEvals++
	var v int64
	switch mode {
	case direct:
		if len(n.Kids) == 0 {
			switch {
			case len(r.Kids) != 0:
			case !r.Excl:
				v = n.Free
			case n.Free == n.Cap:
				v = n.Cap
			}
		} else if s.fits(r, n) && s.satisfies(r.Kids, n.Kids) {
			v = 1
		}
	case deep:
		if n.Free > 0 && n.Types&(1<<uint(r.Type)) != 0 {
			v = s.available(r, n.Kids, deep)
		}
	case anchored:
		switch {
		case n.Free == 0 || len(n.Kids) == 0:
		case anchorsHere(r, n) && r.Alts != nil:
			v = int64(len(s.orAt(r, n.Kids)))
		case anchorsHere(r, n):
			_, v = s.bundlesAt(r, n.Kids)
		default:
			v = s.available(r, n.Kids, anchored)
		}
	}
	s.unitMemo[key] = v
	return v
}

// anchorsHere reports whether a top-level slot's bundles are made at n: n has
// a direct child of every type the bundle asks for (Fluxion's slot_match).
// Below such a vertex the search does not go on.
func anchorsHere(slot *Req, n *Node) bool {
	for _, alt := range slot.Alts { // an or-group is made where any of its slots is
		if anchorsHere(alt.Req, n) {
			return true
		}
	}
	for _, m := range slot.Kids {
		found := false
		for _, run := range n.Kids {
			if run.Node.Type == m.Req.Type {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return len(slot.Kids) > 0
}

func (s *Store) available(r *Req, runs []Run, mode int8) int64 {
	var v int64
	for _, run := range runs {
		v += int64(run.Count) * s.units(r, run.Node, mode)
	}
	return v
}

// shares returns how many shares of per units of r the children in runs can
// make.
func (s *Store) shares(r *Req, runs []Run, per int64) int64 {
	if !granular(r) {
		return s.available(r, runs, direct) / per
	}
	var made, open int64
	for _, i := range s.order(runs) {
		if u := s.units(r, runs[i].Node, direct); u > 0 {
			var m int64
			_, m, open = pack(u, int64(runs[i].Count), per, open, math.MaxInt64)
			made += m
		}
	}
	return made
}

// satisfies reports whether the children in runs can meet what kids ask of
// the vertex above them.
func (s *Store) satisfies(kids []Want, runs []Run) bool {
	if group := orGroup(kids); group != nil {
		return kids[0].pick(int64(len(s.orAt(group, runs)))) > 0
	}
	ds, ok := s.demandsAt(kids, runs)
	for _, d := range ds {
		if s.shares(d.req, runs, d.per) < d.shares {
			return false
		}
	}
	return ok
}

// take takes k units of r from the subtree n, in the given mode, and returns
// the new subtree and the record of what was taken, or nil when k units are
// not there. The result depends only on (r, n, k, mode), so it is computed once.
func (s *Store) take(r *Req, n *Node, k int64, mode int8) *plan {
	if mode == direct && n.Type != r.Type {
		return nil
	}
	if mode == deep && n.Type == r.Type {
		mode = direct
	}
	key := allocKey{r.ID, n.ID, k, mode}
	if p, ok := s.allocs[key]; ok {
		s.AllocHits++
		return p
	}
	s.AllocEvals++
	var p *plan
	switch {
	case mode == direct && len(n.Kids) == 0:
		switch {
		case len(r.Kids) != 0:
		case !r.Excl:
			if n.Free >= k {
				p = &plan{s.with(n, n.Free-k, nil), Rec{Qty: k}}
			}
		case n.Free == n.Cap && k <= n.Cap:
			p = &plan{s.with(n, 0, nil), Rec{Qty: n.Cap}}
		}
	case mode == direct:
		if k == 1 && s.fits(r, n) {
			if kids, recs, ok := s.allocDemands(r.Kids, n.Kids); ok {
				free := n.Free
				if r.Excl {
					free = 0
				}
				p = &plan{s.with(n, free, kids), Rec{Excl: r.Excl, Kids: recs}}
			}
		}
	case n.Free == 0:
	case mode == anchored && anchorsHere(r, n) && r.Alts != nil:
		if kids, recs, ok := s.orTake(r, n.Kids, k); ok {
			p = &plan{s.with(n, n.Free, kids), Rec{Kids: recs}}
		}
	case mode == anchored && anchorsHere(r, n):
		kids, ok := n.Kids, true
		var all, recs []Rec
		members, _ := s.bundlesAt(r, n.Kids)
		for _, d := range members {
			if kids, recs, ok = s.allocRuns(d.req, kids, d.per, d.shares*k, direct); !ok {
				break
			}
			all = append(all, recs...)
		}
		if ok {
			p = &plan{s.with(n, n.Free, kids), Rec{Kids: all}}
		}
	default:
		if kids, recs, ok := s.allocRuns(r, n.Kids, k, 1, mode); ok {
			p = &plan{s.with(n, n.Free, kids), Rec{Kids: recs}}
		}
	}
	s.allocs[key] = p
	return p
}

// allocRuns takes shares bundles of per units of r from a run list: from the
// first children that fit, or the last under the High policy. Children in one
// run are identical, so however many of them are drained, the drained state
// is built once and written back as one run.
func (s *Store) allocRuns(r *Req, runs []Run, per, shares int64, mode int8) ([]Run, []Rec, bool) {
	if s.IDs && mode != direct {
		return s.allocBest(r, runs, per*shares, mode)
	}
	whole := mode == direct && granular(r)
	k, want, open := per*shares, shares, int64(0)
	pieces := make([][3]Run, len(runs))
	var recs []Rec
	starts := make([]int32, len(runs))
	var ord int32
	for i, run := range runs {
		starts[i] = ord
		ord += run.Count
	}
	for _, i := range s.order(runs) {
		run := runs[i]
		u := int64(0)
		if (whole && want > 0) || (!whole && k > 0) {
			u = s.units(r, run.Node, mode)
		}
		if u == 0 {
			pieces[i][0] = run
			continue
		}
		var full, partial int64
		if whole {
			var made int64
			full, made, open = pack(u, int64(run.Count), per, open, want)
			want -= made
		} else {
			full = min(k/u, int64(run.Count))
			k -= full * u
			if k > 0 && full < int64(run.Count) {
				partial, k = k, 0
			}
		}
		var fullPlan, partPlan *plan
		var one int32
		if full > 0 {
			if fullPlan = s.take(r, run.Node, u, mode); fullPlan == nil {
				return nil, nil, false
			}
		}
		if partial > 0 {
			if partPlan = s.take(r, run.Node, partial, mode); partPlan == nil {
				return nil, nil, false
			}
			one = 1
		}
		n, left := int32(full), run.Count-int32(full)-one
		// Lay the three pieces out by ordinal: taken children first, or last.
		at := starts[i]
		if s.High {
			pieces[i][0] = run.part(0, left)
			if partPlan != nil {
				pieces[i][1] = run.part(left, 1).on(partPlan.node)
				recs = append(recs, Rec{at + left, 1, partPlan.rec.Qty, partPlan.rec.Excl, partPlan.rec.Kids})
			}
			if fullPlan != nil {
				pieces[i][2] = run.part(left+one, n).on(fullPlan.node)
				recs = append(recs, Rec{at + left + one, n, fullPlan.rec.Qty, fullPlan.rec.Excl, fullPlan.rec.Kids})
			}
			continue
		}
		if fullPlan != nil {
			pieces[i][0] = run.part(0, n).on(fullPlan.node)
			recs = append(recs, Rec{at, n, fullPlan.rec.Qty, fullPlan.rec.Excl, fullPlan.rec.Kids})
		}
		if partPlan != nil {
			pieces[i][1] = run.part(n, 1).on(partPlan.node)
			recs = append(recs, Rec{at + n, 1, partPlan.rec.Qty, partPlan.rec.Excl, partPlan.rec.Kids})
		}
		pieces[i][2] = run.part(n+one, left)
	}
	if (whole && want != 0) || (!whole && k != 0) {
		return nil, nil, false
	}
	out := make([]Run, 0, len(runs)+2)
	for i := range pieces {
		out = append(out, pieces[i][0], pieces[i][1], pieces[i][2])
	}
	return normalize(out), recs, true
}

// allocDemands takes what kids ask for from the children of the vertex they
// sit under.
func (s *Store) allocDemands(kids []Want, runs []Run) ([]Run, []Rec, bool) {
	if group := orGroup(kids); group != nil {
		return s.orTake(group, runs, kids[0].pick(int64(len(s.orAt(group, runs)))))
	}
	var all []Rec
	ds, ok := s.demandsAt(kids, runs)
	if !ok {
		return nil, nil, false
	}
	for _, d := range ds {
		next, recs, ok := s.allocRuns(d.req, runs, d.per, d.shares, direct)
		if !ok {
			return nil, nil, false
		}
		runs, all = next, append(all, recs...)
	}
	return runs, all, true
}

// allocTop takes the top level of a request from the whole graph: a slot is
// anchored, anything else matches at any depth. It returns the record of what
// was taken and the graph with it taken.
func (s *Store) allocTop(roots []Want, root *Node) ([]Rec, *Node, bool) {
	runs := []Run{{root, 1, 0}}
	if s.IDs {
		runs[0].Base = 1
	}
	var all []Rec
	for _, w := range roots {
		mode := int8(deep)
		if w.Req.Slot {
			mode = anchored
		}
		count := w.pick(s.available(w.Req, runs, mode))
		next, recs, ok := s.allocRuns(w.Req, runs, count, 1, mode)
		if !ok || count == 0 {
			return nil, nil, false
		}
		runs, all = next, append(all, recs...)
	}
	return all, runs[0].Node, true
}

// Choosing by id.
//
// Fluxion's low and high policies give every vertex a score from its id and
// every slot bundle the sum of its members' scores, and keep the best k
// candidates wherever they are in the graph. When the candidates sit under
// one vertex that is the order of its children, and allocRuns does it. When
// they are spread over the graph (the top of a request), the best k are the
// ones that score below some threshold, plus some of the ones that score
// exactly the threshold. "How many candidates under this subtree score below
// t" has one answer per subtree, so it is remembered like everything else,
// and equal subtrees still share the work.

// score is the rank of the vertex with this id: lower is chosen first.
func (s *Store) score(id int64) int64 {
	if s.High {
		return -(id + 2)
	}
	return id + 2
}

// span returns which children of the run score below t (n of them, from child
// number lo) and which child scores exactly t (-1 for none).
func (s *Store) span(run Run, t int64) (lo, n, eq int32) {
	first, count := int64(run.Base)-1, int64(run.Count)
	var cnt, at int64
	if s.High {
		at = -t - 2 - first
		cnt = min(max(count-1-at, 0), count)
		lo = int32(count - cnt)
	} else {
		at = t - 2 - first
		cnt = min(max(at, 0), count)
	}
	eq = -1
	if at >= 0 && at < count {
		eq = int32(at)
	}
	return lo, int32(cnt), eq
}

// bundleScores returns the scores of the bundles of slot r made at n, best
// first.
func (s *Store) bundleScores(r *Req, n *Node) []int64 {
	key := uint64(uint32(r.ID))<<32 | uint64(uint32(n.ID))
	if v, ok := s.bundles[key]; ok {
		return v
	}
	if r.Alts != nil {
		made := s.orAt(r, n.Kids)
		out := make([]int64, len(made))
		for i := range made {
			out[i] = made[i].score
		}
		s.bundles[key] = out
		return out
	}
	out := make([]int64, s.units(r, n, anchored))
	members, _ := s.bundlesAt(r, n.Kids)
	for _, d := range members {
		var j, open, done int64
		for _, i := range s.order(n.Kids) {
			run := n.Kids[i]
			u := s.units(d.req, run.Node, direct)
			for c := int32(0); u > 0 && c < run.Count && j < int64(len(out)); c++ {
				off := c
				if s.High {
					off = run.Count - 1 - c
				}
				out[j] += int64(run.Base) - 1 + int64(off) + 2
				if open += u; open >= d.per {
					open = 0
					if done++; done%d.shares == 0 {
						j++
					}
				}
			}
		}
	}
	for j := range out {
		if out[j]++; s.High {
			out[j] = -out[j]
		}
	}
	s.bundles[key] = out
	return out
}

// below returns how many units of r under n score below t.
func (s *Store) below(r *Req, n *Node, mode int8, t int64) int64 {
	if n.Free == 0 || len(n.Kids) == 0 {
		return 0
	}
	if mode == deep && n.Types&(1<<uint(r.Type)) == 0 {
		return 0
	}
	if mode == anchored && anchorsHere(r, n) {
		scores := s.bundleScores(r, n)
		return int64(sort.Search(len(scores), func(i int) bool { return scores[i] >= t }))
	}
	key := selKey{r.ID, n.ID, mode, t, 0}
	if v, ok := s.belows[key]; ok {
		return v
	}
	v := s.belowRuns(r, n.Kids, mode, t)
	s.belows[key] = v
	return v
}

func (s *Store) belowRuns(r *Req, runs []Run, mode int8, t int64) int64 {
	var v int64
	for _, run := range runs {
		if mode == deep && run.Node.Type == r.Type {
			_, n, _ := s.span(run, t)
			v += int64(n) * s.units(r, run.Node, direct)
		} else {
			v += int64(run.Count) * s.below(r, run.Node, mode, t)
		}
	}
	return v
}

// allocBest takes the k best units of r from anywhere under runs.
func (s *Store) allocBest(r *Req, runs []Run, k int64, mode int8) ([]Run, []Rec, bool) {
	const limit = int64(1) << 50
	if k <= 0 || s.belowRuns(r, runs, mode, limit) < k {
		return nil, nil, k == 0
	}
	lo, hi := -limit, limit // the least x with k units scoring below x
	for lo < hi {
		if mid := (lo + hi) >> 1; s.belowRuns(r, runs, mode, mid) >= k {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	t := lo - 1
	ties := k - s.belowRuns(r, runs, mode, t)
	out, recs, ok := s.chooseRuns(r, runs, mode, t, &ties)
	return out, recs, ok && ties == 0
}

// chooseRuns takes every unit of r under runs that scores below t, and *ties
// of the ones that score exactly t, the first met.
func (s *Store) chooseRuns(r *Req, runs []Run, mode int8, t int64, ties *int64) ([]Run, []Rec, bool) {
	out := make([]Run, 0, len(runs)+3)
	var recs []Rec
	var ord int32
	put := func(run Run, off, count int32, p *plan) {
		if count <= 0 {
			return
		}
		if p == nil {
			out = append(out, run.part(off, count))
			return
		}
		out = append(out, run.part(off, count).on(p.node))
		recs = append(recs, Rec{ord + off, count, p.rec.Qty, p.rec.Excl, p.rec.Kids})
	}
	for _, run := range runs {
		if mode == deep && run.Node.Type == r.Type {
			u := s.units(r, run.Node, direct)
			lo, n, eq := s.span(run, t)
			var fullPlan, tiePlan *plan
			if u > 0 && n > 0 {
				if fullPlan = s.take(r, run.Node, u, direct); fullPlan == nil {
					return nil, nil, false
				}
			}
			if u > 0 && eq >= 0 && *ties > 0 {
				q := min(*ties, u)
				if tiePlan = s.take(r, run.Node, q, direct); tiePlan == nil {
					return nil, nil, false
				}
				*ties -= q
			}
			if u == 0 {
				n = 0
			}
			if tiePlan == nil {
				put(run, 0, lo, nil)
				put(run, lo, n, fullPlan)
				put(run, lo+n, run.Count-lo-n, nil)
			} else if s.High { // the tie is the child just before the ones below t
				put(run, 0, eq, nil)
				put(run, eq, 1, tiePlan)
				put(run, eq+1, n, fullPlan)
			} else { // and just after them otherwise
				put(run, 0, n, fullPlan)
				put(run, eq, 1, tiePlan)
				put(run, eq+1, run.Count-eq-1, nil)
			}
			ord += run.Count
			continue
		}
		under := s.below(r, run.Node, mode, t)
		equal := s.below(r, run.Node, mode, t+1) - under
		var all, some int64 // children that take every tie they hold, and what the next one takes
		if equal > 0 && *ties > 0 {
			all = min(int64(run.Count), *ties/equal)
			*ties -= all * equal
			if all < int64(run.Count) && *ties > 0 {
				some, *ties = *ties, 0
			}
		}
		var off int32
		for _, piece := range [3]struct {
			count int32
			tie   int64
		}{{int32(all), equal}, {int32(min(some, 1)), some}, {run.Count, 0}} {
			count := min(piece.count, run.Count-off)
			if count <= 0 {
				continue
			}
			var p *plan
			if under > 0 || piece.tie > 0 {
				if p = s.choose(r, run.Node, mode, t, piece.tie); p == nil {
					return nil, nil, false
				}
			}
			put(run, off, count, p)
			off += count
		}
		ord += run.Count
	}
	return normalize(out), recs, true
}

// choose takes from the subtree n every unit of r that scores below t and
// ties of the ones that score exactly t.
func (s *Store) choose(r *Req, n *Node, mode int8, t, ties int64) *plan {
	if mode == anchored && anchorsHere(r, n) {
		return s.take(r, n, s.below(r, n, mode, t)+ties, anchored)
	}
	key := selKey{r.ID, n.ID, mode, t, ties}
	if p, ok := s.sels[key]; ok {
		return p
	}
	var p *plan
	left := ties
	if kids, recs, ok := s.chooseRuns(r, n.Kids, mode, t, &left); ok && left == 0 {
		p = &plan{s.with(n, n.Free, kids), Rec{Kids: recs}}
	}
	s.sels[key] = p
	return p
}

// apply returns n with what rec describes taken (sign -1) or given back (+1).
func (s *Store) apply(n *Node, rec *Rec, sign int64) *Node {
	if len(n.Kids) == 0 {
		return s.with(n, n.Free+sign*rec.Qty, nil)
	}
	free := n.Free
	if rec.Excl {
		free = 0
		if sign > 0 {
			free = n.Cap
		}
	}
	return s.with(n, free, s.applyRuns(n.Kids, rec.Kids, sign))
}

func (s *Store) applyRuns(runs []Run, recs []Rec, sign int64) []Run {
	for i := range recs {
		rec := &recs[i]
		lo, hi := rec.Ord, rec.Ord+rec.Span
		out := make([]Run, 0, len(runs)+2)
		var ord int32
		for _, run := range runs {
			a, b := ord, ord+run.Count
			ord = b
			if b <= lo || a >= hi {
				out = append(out, run)
				continue
			}
			from, to := max(a, lo), min(b, hi)
			out = append(out, run.part(0, from-a), run.part(from-a, to-from).on(s.apply(run.Node, rec, sign)),
				run.part(to-a, b-to))
		}
		runs = normalize(out)
	}
	return runs
}

// meet returns the state in which a resource is free only if it is free in
// both a and b: what a job that spans both moments can use. a and b are two
// states of the same vertex, so their children line up by ordinal.
func (s *Store) meet(a, b *Node) *Node {
	if a == b || !b.Used {
		return a
	}
	if !a.Used {
		return b
	}
	key := uint64(uint32(a.ID))<<32 | uint64(uint32(b.ID))
	if a.ID > b.ID {
		key = uint64(uint32(b.ID))<<32 | uint64(uint32(a.ID))
	}
	if n, ok := s.meets[key]; ok {
		return n
	}
	var kids []Run
	i, j := 0, 0
	var ai, bj int32 // children of the current runs already paired
	for i < len(a.Kids) && j < len(b.Kids) {
		n := min(a.Kids[i].Count-ai, b.Kids[j].Count-bj)
		kids = append(kids, a.Kids[i].part(ai, n).on(s.meet(a.Kids[i].Node, b.Kids[j].Node)))
		if ai += n; ai == a.Kids[i].Count {
			i, ai = i+1, 0
		}
		if bj += n; bj == b.Kids[j].Count {
			j, bj = j+1, 0
		}
	}
	n := s.with(a, min(a.Free, b.Free), kids)
	s.meets[key] = n
	return n
}
