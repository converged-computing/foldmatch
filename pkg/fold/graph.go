package fold

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Forever is the end time of a job with no duration.
const Forever = math.MaxInt64

// Request is a parsed jobspec: its top-level resources, how long it runs, and
// whether it names a resource type the graph does not have at all.
type Request struct {
	Roots    []Want
	Duration int64 // seconds; 0 means until cancelled
	Unknown  string
	// Invalid says why the request can never be matched as written. Fluxion
	// refuses a request in which two siblings ask for the same type.
	Invalid string
	// Mask, when set, is the graph with every vertex taken that another
	// subsystem rules out for this request (Graph.Require).
	Mask *Node
	// Draws is what the request takes from pools of other subsystems.
	Draws  []Draw
	noPool string // why a draw can never be met, kept for the other readings
	// Else holds the other ways to read the request, tried in order after
	// this one: a jobspec with xor_slot siblings asks for exactly one of them.
	Else []*Request
	self []*Request // the request alone, as a list
}

func (r *Request) refusedAlone() bool { return r.Unknown != "" || r.Invalid != "" }

// refused reports whether no reading of the request can ever be matched.
func (r *Request) refused() bool {
	for _, v := range r.Else {
		if !v.refusedAlone() {
			return false
		}
	}
	return r.refusedAlone()
}

// readings returns the request and its other readings, in the order tried.
func (r *Request) readings() []*Request {
	if len(r.Else) == 0 {
		if r.self == nil {
			r.self = []*Request{r}
		}
		return r.self
	}
	return append([]*Request{r}, r.Else...)
}

func (sp Spec) count() Count {
	if sp.Max == 0 {
		return Exactly(sp.Count)
	}
	return Count{sp.Count, sp.Max, sp.Op, sp.Operand}
}

// twins returns a type two of the sibling request vertices share, or "".
func twins(siblings []Spec) string {
	for i, a := range siblings {
		for _, b := range siblings[:i] {
			if a.Type == b.Type {
				return a.Type
			}
		}
	}
	return ""
}

// Spec is a request vertex as written in a jobspec.
type Spec struct {
	Type  string
	Count int64
	// Max, Op and Operand make the count a range from Count up (see Count).
	// Max 0 asks for exactly Count.
	Max       int64
	Op        byte
	Operand   int64
	Exclusive bool
	With      []Spec
}

type segment struct {
	start int64
	root  *Node
}

type job struct {
	recs       []Rec
	start, end int64
}

// Graph is a folded resource graph with jobs allocated on it over time. Its
// timeline is a list of moments at which the state changes; between two
// moments the state is one root, and equal neighbours are merged.
type Graph struct {
	S        *Store
	Pristine *Node
	// Names holds each vertex's name by preorder position in the exact graph,
	// so an allocation can be written out as paths. Nil when not loaded.
	Names []string
	// NodeExclusive gives a job every node it touches to itself (Fluxion's
	// lonodex, hinodex and firstnodex policies).
	NodeExclusive bool
	// Hosts is set when nodes carry their name and rank (Options.Hosts).
	Hosts bool

	// SweepGrowth sets when stored states are cleaned up: once the store has
	// grown to this many times its size after the last cleanup. 0 never cleans.
	SweepGrowth float64
	sweepAt     int

	// The other subsystems of the file, what they need to know of each
	// vertex, and the masks already worked out.
	subs  map[string]*hierarchy
	verts []fileVertex
	masks map[string]*Node
	// down is the graph with every vertex taken that the file marks as down
	// (nil when all are up). A job is never placed on them, but a request
	// that needs them can still be satisfied one day, as in Fluxion.
	down   *Node
	downAt []int32 // their places in the walk
	// The tree as loaded, before pools of other subsystems were put under its
	// root (pools.go): the root, how many children it has and how many names.
	tree                *Node
	treeKids, treeNames int32
	poolKeys            []vertexKey // the pools, in the order they were put there
	fileOf              []int32     // the file vertex at each place of the walk
	// places finds a vertex of the tree by type and name (-1: the name is used twice).
	places map[string]int32

	timeline []segment
	reqByKey map[string]*Req
	jobs     map[int64]job
}

// NewGraph wraps a root built in store s, with nothing allocated.
func NewGraph(s *Store, root *Node) *Graph {
	return &Graph{S: s, Pristine: root, timeline: []segment{{0, root}}, SweepGrowth: 4, sweepAt: sweepFloor,
		reqByKey: map[string]*Req{}, jobs: map[int64]job{}, masks: map[string]*Node{}}
}

// sweepFloor is the store size below which cleaning up is not worth the walk.
const sweepFloor = 1 << 15

// sweep cleans up the store when it has grown enough since the last time.
// The states in use are the empty graph and the roots on the schedule.
func (g *Graph) sweep() {
	if g.SweepGrowth <= 0 || g.S.Nodes() < g.sweepAt {
		return
	}
	roots := make([]*Node, 0, len(g.timeline)+1)
	roots = append(roots, g.Pristine)
	for _, m := range g.masks {
		roots = append(roots, m)
	}
	if g.down != nil {
		roots = append(roots, g.down)
	}
	for _, seg := range g.timeline {
		roots = append(roots, seg.root)
	}
	g.S.Sweep(roots)
	g.sweepAt = max(sweepFloor, int(float64(g.S.Nodes())*g.SweepGrowth))
}

// Root returns the state at time t.
func (g *Graph) Root(t int64) *Node { return g.timeline[g.at(t)].root }

// Segments returns how many distinct moments the timeline holds.
func (g *Graph) Segments() int { return len(g.timeline) }

// Jobs returns how many jobs hold resources or a reservation.
func (g *Graph) Jobs() int { return len(g.jobs) }

// at returns the index of the segment that contains time t.
func (g *Graph) at(t int64) int {
	lo, hi := 0, len(g.timeline)
	for hi-lo > 1 {
		if mid := (lo + hi) / 2; g.timeline[mid].start <= t {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// during returns what is free for the whole of [start, end).
func (g *Graph) during(start, end int64) *Node {
	i := g.at(start)
	state := g.timeline[i].root
	for i++; i < len(g.timeline) && g.timeline[i].start < end; i++ {
		state = g.S.meet(state, g.timeline[i].root)
	}
	return state
}

// cut makes t a moment of the timeline and returns its index.
func (g *Graph) cut(t int64) int {
	i := g.at(t)
	if g.timeline[i].start == t {
		return i
	}
	g.timeline = append(g.timeline, segment{})
	copy(g.timeline[i+2:], g.timeline[i+1:])
	g.timeline[i+1] = segment{t, g.timeline[i].root}
	return i + 1
}

// change takes (sign -1) or gives back (+1) recs over [start, end). When the
// caller already holds the result for one state (the match built it: was
// with recs taken is now), that state is not worked out a second time.
func (g *Graph) change(recs []Rec, start, end, sign int64, was, now *Node) {
	i := g.cut(start)
	if end != Forever {
		g.cut(end)
	}
	for ; i < len(g.timeline) && g.timeline[i].start < end; i++ {
		if was != nil && g.timeline[i].root == was {
			g.timeline[i].root = now
			continue
		}
		g.timeline[i].root = g.S.applyRuns([]Run{{g.timeline[i].root, 1, 0}}, recs, sign)[0].Node
	}
	merged := g.timeline[:1]
	for _, seg := range g.timeline[1:] {
		if seg.root != merged[len(merged)-1].root {
			merged = append(merged, seg)
		}
	}
	g.timeline = merged
	g.sweep()
}

func end(start, duration int64) int64 {
	if duration <= 0 || start > Forever-duration {
		return Forever
	}
	return start + duration
}

// place matches the request against what is free for its whole run from
// start and, if it fits, records the job there.
func (g *Graph) place(id int64, req *Request, start int64) bool {
	stop := end(start, req.Duration)
	window := g.during(start, stop)
	free := window
	if g.down != nil { // what is down is not there to be taken
		free = g.S.meet(free, g.down)
	}
	if req.Mask != nil {
		free = g.S.meet(free, req.Mask)
	}
	var recs []Rec
	var taken *Node
	held, ok := g.draw(req.Draws, free)
	if !ok {
		return false
	}
	ok = false
	for _, reading := range req.readings() {
		if reading.refusedAlone() {
			continue
		}
		if recs, taken, ok = g.S.allocTop(reading.Roots, free); ok {
			break
		}
	}
	if !ok {
		return false
	}
	if free != window || held != nil { // taken is not the whole story: work the states out from the record
		window, taken = nil, nil
	}
	recs = append(recs, held...)
	g.change(recs, start, stop, -1, window, taken)
	g.jobs[id] = job{recs, start, stop}
	return true
}

// Allocate gives the job its resources from time now for its duration, or
// reports that they are not free then.
func (g *Graph) Allocate(id int64, req *Request, now int64) bool {
	return !req.refused() && g.place(id, req, now)
}

// AllocateOrReserve gives the job its resources at now if they are free and
// otherwise at the earliest later time they are, and returns that time. It
// returns false when no time works. The earliest start is always now or a
// moment at which some job ends, so only those are tried.
func (g *Graph) AllocateOrReserve(id int64, req *Request, now int64) (int64, bool) {
	if req.refused() {
		return 0, false
	}
	for i, start := g.at(now), now; ; {
		if g.place(id, req, start) {
			return start, true
		}
		if i++; i >= len(g.timeline) {
			return 0, false
		}
		start = g.timeline[i].start
	}
}

// Satisfiable reports whether the request could ever be met on the empty graph.
func (g *Graph) Satisfiable(req *Request) bool {
	if req.refused() {
		return false
	}
	free := g.Pristine
	if req.Mask != nil {
		free = req.Mask
	}
	if _, ok := g.draw(req.Draws, free); !ok {
		return false
	}
	for _, reading := range req.readings() {
		if reading.refusedAlone() {
			continue
		}
		if _, _, ok := g.S.allocTop(reading.Roots, free); ok {
			return true
		}
	}
	return false
}

// Cancel releases a job's resources or reservation. It returns false for an
// unknown job.
func (g *Graph) Cancel(id int64) bool {
	j, ok := g.jobs[id]
	if !ok {
		return false
	}
	g.change(j.recs, j.start, j.end, +1, nil, nil)
	delete(g.jobs, id)
	return true
}

// Empty reports whether the graph is back in the state it was loaded in.
func (g *Graph) Empty() bool {
	return len(g.timeline) == 1 && g.timeline[0].root == g.Pristine
}

// Resources writes the job's resource set, one line per vertex it holds:
// the containment path and the quantity. It needs Names.
func (g *Graph) Resources(id int64, out *bytes.Buffer) {
	j, ok := g.jobs[id]
	if !ok {
		return
	}
	g.write(out, j.recs, []Run{{g.Pristine, 1, 0}}, 0, "")
}

// write walks a record beside the empty graph, whose runs give each child's
// preorder position: first is the position of the first child in runs.
func (g *Graph) write(out *bytes.Buffer, recs []Rec, runs []Run, first int32, prefix string) {
	for i := range recs {
		rec := &recs[i]
		var ord, pos int32 = 0, first
		for _, run := range runs {
			size := int32(run.Node.Vertices)
			lo, hi := max(rec.Ord, ord), min(rec.Ord+rec.Span, ord+run.Count)
			for o := lo; o < hi; o++ {
				at := pos + (o-ord)*size
				path := prefix + "/" + g.name(at)
				if rec.Qty > 0 || rec.Excl || len(rec.Kids) == 0 {
					out.WriteString(path)
					out.WriteByte('[')
					out.WriteString(strconv.FormatInt(max(rec.Qty, 1), 10))
					out.WriteString("]\n")
				}
				if len(rec.Kids) > 0 {
					g.write(out, rec.Kids, run.Node.Kids, at+1, path)
				}
			}
			ord += run.Count
			pos += run.Count * size
		}
	}
}

func (g *Graph) name(position int32) string {
	if int(position) < len(g.Names) {
		return g.Names[position]
	}
	return strconv.Itoa(int(position))
}

// Request builds the hash-consed request for a jobspec's resources.
func (g *Graph) Request(resources []Spec) *Request {
	return g.NewRequest(resources, 0, "", nil)
}

// NewRequest builds the request for a jobspec: its resources, its duration
// in seconds and its constraint (source is the constraint's text, used to
// recognise the same constraint in another job).
func (g *Graph) NewRequest(resources []Spec, duration int64, source string, c Constraint) *Request {
	out := &Request{Duration: duration}
	cons := g.S.constraintID(source, c)
	out.Roots = g.wants(resources, false, cons, out)
	return out
}

// wants builds what sibling request vertices ask for. Fluxion's rules for
// siblings: no two of the same type, except that slots with no other sibling
// are alternatives (an or-group, see or.go).
func (g *Graph) wants(siblings []Spec, excl bool, cons int32, owner *Request) []Want {
	slots := 0
	for _, sp := range siblings {
		if sp.Type == "slot" {
			slots++
		}
	}
	// Fluxion also refuses a slot beside a sibling of another kind. That is a
	// limit of its traverser, not a rule, and it is not kept here.
	invalid := ""
	if t := twins(siblings); t != "" && (t != "slot" || slots < len(siblings)) {
		invalid = "two siblings ask for " + t
	}
	if invalid != "" && owner.Invalid == "" {
		owner.Invalid = invalid
	}
	out := make([]Want, 0, len(siblings))
	for _, sp := range siblings {
		out = append(out, Want{g.req(sp, excl, cons, owner), sp.count()})
	}
	if slots < 2 || invalid != "" {
		return out
	}
	var key strings.Builder
	key.WriteString("or")
	for _, w := range out {
		fmt.Fprintf(&key, "|%d*%d-%d%c%d", w.Req.ID, w.N.Min, w.N.Max, w.N.Op, w.N.Operand)
	}
	group, ok := g.reqByKey[key.String()]
	if !ok {
		group = &Req{ID: int32(len(g.reqByKey)), Type: -1, Slot: true, Excl: true, Alts: out}
		g.reqByKey[key.String()] = group
	}
	return []Want{{group, out[len(out)-1].N}}
}

func (g *Graph) req(sp Spec, excl bool, cons int32, owner *Request) *Req {
	slot := sp.Type == "slot"
	typ := int16(-1)
	if !slot {
		if typ = g.S.TypeID(sp.Type, false); typ < 0 {
			if owner.Unknown == "" {
				owner.Unknown = sp.Type
			}
			typ = 63 // never present: more than 63 types panics on load
		}
	}
	excl = excl || sp.Exclusive || (sp.Type == "node" && g.NodeExclusive)
	mine := int32(0)
	if sp.Type == "node" { // RFC 31 constraints are tested at node vertices, as in Fluxion
		mine = cons
	}
	kids := g.wants(sp.With, excl || slot, cons, owner)
	var key strings.Builder
	fmt.Fprintf(&key, "%d|%t|%t|%d", typ, slot, excl, mine)
	for _, w := range kids {
		fmt.Fprintf(&key, "|%d*%d-%d%c%d", w.Req.ID, w.N.Min, w.N.Max, w.N.Op, w.N.Operand)
	}
	if r, ok := g.reqByKey[key.String()]; ok {
		return r
	}
	r := &Req{ID: int32(len(g.reqByKey)), Type: typ, Slot: slot, Excl: excl, Cons: mine, Kids: kids}
	g.reqByKey[key.String()] = r
	return r
}
