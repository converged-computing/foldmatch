package fold

import (
	"encoding/binary"
	"sort"
)

// Or-slots.
//
// Several slots side by side in a jobspec are alternatives: "a task is 8
// cores and a GPU, or 10 cores". Fluxion's flexible traverser reads them this
// way, and these are its rules.
//
//   - At a vertex, count what its children hold of every type any of the
//     slots asks for.
//   - Find the mix of slots that makes the most bundles out of those counts.
//     Where two slots lead to the same number, the one written first is made
//     first.
//   - Make the bundles in that order, each from the best children left.
//   - How many are kept is the count of the slot written last, and every
//     slot's count has to be reachable. The ones kept are the best by score.
//
// The group of slots is one request pattern (Req.Alts), and what it makes
// at a vertex is a list of bundles. Everything else in the matcher sees it as
// a slot whose bundles happen not to be alike.

// orBundle is one bundle of an or-group at a vertex: its score (lower is
// chosen first) and the record of what it holds.
type orBundle struct {
	score int64
	recs  []Rec
}

// pick is Count.pick for a request vertex: for an or-group, every slot's
// count has to be reachable too.
func (w Want) pick(have int64) int64 {
	for _, alt := range w.Req.Alts {
		if alt.N.pick(have) == 0 {
			return 0
		}
	}
	return w.N.pick(have)
}

// orGroup returns the or-group if that is what the siblings are.
func orGroup(kids []Want) *Req {
	if len(kids) == 1 && kids[0].Req.Alts != nil {
		return kids[0].Req
	}
	return nil
}

// orAt returns the bundles the or-group makes from the children in runs, best
// first.
func (s *Store) orAt(group *Req, runs []Run) []orBundle {
	// What is counted for a type is asked the way the slot that wants the
	// most of it asks.
	var types []int16
	asked := map[int16]Want{}
	for _, alt := range group.Alts {
		for _, m := range alt.Req.Kids {
			if prev, seen := asked[m.Req.Type]; !seen {
				types = append(types, m.Req.Type)
				asked[m.Req.Type] = m
			} else if prev.N.Min < m.N.Min {
				asked[m.Req.Type] = m
			}
		}
	}
	at := map[int16]int{}
	counts := make([]int64, len(types))
	for i, t := range types {
		at[t] = i
		counts[i] = s.available(asked[t].Req, runs, direct)
	}
	// most returns how many bundles the counts make, and which slot is made
	// first to get there (-1: none).
	type answer struct {
		made int
		alt  int
		left []int64
	}
	memo := map[string]answer{}
	var most func(counts []int64) answer
	most = func(counts []int64) answer {
		key := make([]byte, 0, 8*len(counts))
		for _, c := range counts {
			key = binary.AppendVarint(key, c)
		}
		if a, ok := memo[string(key)]; ok {
			return a
		}
		best := answer{0, -1, nil}
		for i, alt := range group.Alts {
			left := append([]int64(nil), counts...)
			fits := len(alt.Req.Kids) > 0
			for _, m := range alt.Req.Kids {
				per := m.N.pick(counts[at[m.Req.Type]])
				if per == 0 {
					fits = false
					break
				}
				left[at[m.Req.Type]] -= per
			}
			if !fits {
				continue
			}
			if rest := most(left).made; best.alt < 0 || best.made < rest+1 {
				best = answer{rest + 1, i, left}
			}
		}
		memo[string(key)] = best
		return best
	}
	var out []orBundle
	scratch := runs
	for step := most(counts); step.alt >= 0; step = most(step.left) {
		var b orBundle
		for _, m := range group.Alts[step.alt].Req.Kids {
			per := m.N.pick(counts[at[m.Req.Type]])
			next, recs, ok := s.allocRuns(m.Req, scratch, per, 1, direct)
			if !ok { // the counts promised more than whole vertices give
				return nil
			}
			scratch, b.recs = next, append(b.recs, recs...)
		}
		// Without ids the bundle made first is the best.
		b.score = int64(len(out))
		if s.IDs {
			b.score = 1
			for _, rec := range b.recs {
				var ord int32
				for _, run := range runs {
					lo, hi := max(rec.Ord, ord), min(rec.Ord+rec.Span, ord+run.Count)
					for o := lo; o < hi; o++ {
						b.score += int64(run.Base) - 1 + int64(o-ord) + 2
					}
					ord += run.Count
				}
			}
			if s.High {
				b.score = -b.score
			}
		}
		out = append(out, b)
		counts = step.left
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].score < out[b].score })
	return out
}

// orTake takes the k best bundles of the or-group from the children in runs.
func (s *Store) orTake(group *Req, runs []Run, k int64) ([]Run, []Rec, bool) {
	bundles := s.orAt(group, runs)
	if k <= 0 || k > int64(len(bundles)) {
		return nil, nil, false
	}
	var recs []Rec
	for _, b := range bundles[:k] {
		recs = append(recs, b.recs...)
	}
	return s.applyRuns(runs, recs, -1), recs, true
}
