package fold

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

type jgfDoc struct {
	Graph struct {
		Nodes []struct {
			ID       string `json:"id"`
			Metadata struct {
				Type       string            `json:"type"`
				Name       string            `json:"name"`
				Basename   string            `json:"basename"`
				Size       int64             `json:"size"`
				Rank       *int64            `json:"rank"`
				Status     int               `json:"status"`
				ID         *int64            `json:"id"`
				UniqID     *int64            `json:"uniq_id"`
				Properties map[string]string `json:"properties"`
				Paths      map[string]string `json:"paths"`
			} `json:"metadata"`
		} `json:"nodes"`
		Edges []struct {
			Source   string `json:"source"`
			Target   string `json:"target"`
			Metadata struct {
				Subsystem string `json:"subsystem"`
			} `json:"metadata"`
		} `json:"edges"`
	} `json:"graph"`
}

// LoadJGF reads an exact resource graph in JSON Graph Format (the file
// Fluxion loads) and folds it. Children keep the order of the file, so a
// child's ordinal identifies the vertex it came from.
func LoadJGF(path string) (*Graph, int, error) { return LoadJGFWith(path, Options{}) }

// Options say how a graph file is read.
type Options struct {
	// Hosts keeps every node's name and rank, so that constraints can name
	// hosts and ranks. That makes every node its own vertex: what is below
	// nodes still folds, nodes do not.
	Hosts bool
	// Subsystem is the hierarchy to match in: the edges of this subsystem make
	// the tree ("containment" when empty). A file can hold several over the
	// same vertices: a node sits under a rack in containment and under a
	// power distribution unit in power. As in Fluxion, a request is written
	// against one of them and walks that one.
	Subsystem string
	// Splice goes on down containment where the chosen hierarchy ends: a node
	// under a switch has no children in the network, so its cores and memory
	// are put there. The tree is then the whole machine walked along another
	// hierarchy, and a request can be written against it as against
	// containment: switch > node > slot > core.
	Splice bool
}

// LoadJGFWith is LoadJGF with options.
func LoadJGFWith(path string, opt Options) (*Graph, int, error) {
	hosts, subsystem := opt.Hosts, opt.Subsystem
	if subsystem == "" {
		subsystem = "containment"
	}
	blob, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	var doc jgfDoc
	if err := json.Unmarshal(blob, &doc); err != nil {
		return nil, 0, err
	}
	n := len(doc.Graph.Nodes)
	index := make(map[string]int32, n)
	for i, v := range doc.Graph.Nodes {
		index[v.ID] = int32(i)
	}
	kids := make([][]int32, n)
	hasParent := make([]bool, n)
	var contained [][]int32 // containment children, when spliced in
	if opt.Splice && subsystem != "containment" {
		contained = make([][]int32, n)
	}
	for _, e := range doc.Graph.Edges {
		a, ok1 := index[e.Source]
		b, ok2 := index[e.Target]
		if !ok1 || !ok2 {
			return nil, 0, fmt.Errorf("edge %s -> %s names a missing vertex", e.Source, e.Target)
		}
		of := e.Metadata.Subsystem
		if of == "" {
			of = "containment"
		}
		if of == "containment" && contained != nil {
			contained[a] = append(contained[a], b)
		}
		if of != subsystem {
			continue
		}
		kids[a] = append(kids[a], b)
		hasParent[b] = true
	}
	// under returns the children of a vertex in the walk: those of the chosen
	// hierarchy, and where it has none (and from there down) containment's.
	under := func(i int32, spliced bool) ([]int32, bool) {
		if !spliced && len(kids[i]) > 0 {
			return kids[i], false
		}
		if contained != nil {
			return contained[i], true
		}
		return nil, spliced
	}
	// A vertex that has paths but none in this subsystem belongs to another
	// one only (a power panel is not in containment): it is not part of this tree.
	root := -1
	for i := range hasParent {
		paths := doc.Graph.Nodes[i].Metadata.Paths
		if _, in := paths[subsystem]; len(paths) > 0 && !in {
			continue
		}
		if !hasParent[i] {
			if root >= 0 {
				return nil, 0, fmt.Errorf("more than one root: %s and %s",
					doc.Graph.Nodes[root].ID, doc.Graph.Nodes[i].ID)
			}
			root = i
		}
	}
	if root < 0 {
		return nil, 0, fmt.Errorf("no root vertex")
	}
	// Fluxion's defaults for what a vertex leaves out: the unique id is the
	// vertex's key in the file, the id is the unique id (for a node, the
	// number its name ends in), the name is the basename or type and the id.
	ids := make([]int64, n)
	for i, v := range doc.Graph.Nodes {
		m := v.Metadata
		switch {
		case m.ID != nil:
			ids[i] = *m.ID
			continue
		case m.UniqID != nil:
			ids[i] = *m.UniqID
		default:
			if ids[i], err = strconv.ParseInt(v.ID, 10, 64); err != nil {
				return nil, 0, fmt.Errorf("vertex %s has no id and its key is not a number", v.ID)
			}
		}
		if digits := len(m.Name) - len(strings.TrimRight(m.Name, "0123456789")); m.Type == "node" && digits > 0 {
			if num, err := strconv.ParseInt(m.Name[len(m.Name)-digits:], 10, 64); err == nil {
				ids[i] = num
			}
		}
	}
	s := NewStore()
	// Fluxion's low and high policies choose by id. If the ids of every type
	// rise along the walk, walk order is that order and ids are not kept.
	last := map[string]int64{}
	var rising func(i int32, spliced bool) bool
	rising = func(i int32, spliced bool) bool {
		v := doc.Graph.Nodes[i].Metadata
		if prev, seen := last[v.Type]; seen && ids[i] <= prev {
			return false
		}
		last[v.Type] = ids[i]
		ks, spliced := under(i, spliced)
		for _, k := range ks {
			if !rising(k, spliced) {
				return false
			}
		}
		return true
	}
	s.IDs = !rising(int32(root), false)
	for i := range ids {
		if s.IDs && (ids[i] < 0 || ids[i] >= math.MaxInt32) {
			return nil, 0, fmt.Errorf("vertex %s: id %d is out of range for choosing by id", doc.Graph.Nodes[i].ID, ids[i])
		}
	}
	names := make([]string, 0, n)
	verts := make([]fileVertex, n)
	for i, v := range doc.Graph.Nodes {
		name := v.Metadata.Name
		if name == "" { // Fluxion names a vertex after its basename (or type) and id
			name = v.Metadata.Basename
			if name == "" {
				name = v.Metadata.Type
			}
			name += strconv.FormatInt(ids[i], 10)
		}
		verts[i] = fileVertex{v.Metadata.Type, name, v.Metadata.Size, v.Metadata.Properties, -1}
	}
	var twice error
	var fold func(i int32, spliced bool) *Node
	fold = func(i int32, spliced bool) *Node {
		v := doc.Graph.Nodes[i]
		name := verts[i].name
		if verts[i].at >= 0 && twice == nil {
			twice = fmt.Errorf("%s %s has more than one parent in %s: a request cannot be written against it",
				v.Metadata.Type, name, subsystem)
		}
		verts[i].at = int32(len(names))
		names = append(names, name)
		size := v.Metadata.Size
		if size <= 0 {
			size = 1
		}
		ks, spliced := under(i, spliced)
		if len(ks) == 0 {
			return s.Leaf(v.Metadata.Type, size)
		}
		runs := make([]Run, 0, len(ks))
		for _, k := range ks {
			run := Run{Node: fold(k, spliced), Count: 1}
			if s.IDs {
				run.Base = int32(ids[k]) + 1
			}
			runs = append(runs, run)
		}
		if v.Metadata.Type != "node" || (len(v.Metadata.Properties) == 0 && !hosts) {
			return s.Inner(v.Metadata.Type, runs)
		}
		// Constraints are tested at node vertices, so only their properties
		// are part of a vertex's identity.
		props := make([]string, 0, len(v.Metadata.Properties))
		for name, value := range v.Metadata.Properties {
			if value == "" {
				props = append(props, name)
			} else {
				props = append(props, name+"="+value)
			}
		}
		if hosts {
			props = append(props, hostProp+name)
			if v.Metadata.Rank != nil {
				props = append(props, rankProp+strconv.FormatInt(*v.Metadata.Rank, 10))
			}
		}
		return s.InnerWith(v.Metadata.Type, props, runs)
	}
	g := NewGraph(s, fold(int32(root), false))
	if twice != nil {
		return nil, 0, twice
	}
	g.Names, g.Hosts, g.verts, g.subs = names, hosts, verts, map[string]*hierarchy{}
	var down []int32 // places in the walk of the vertices marked down (status 1)
	for i, v := range doc.Graph.Nodes {
		if v.Metadata.Status != 0 && verts[i].at >= 0 {
			down = append(down, verts[i].at)
		}
	}
	sort.Slice(down, func(a, b int) bool { return down[a] < down[b] })
	g.downAt = down
	// Every other subsystem of the file is kept as it is written, to be asked
	// which shared vertices fit a pattern (subsystem.go).
	for _, e := range doc.Graph.Edges {
		of := e.Metadata.Subsystem
		if of == "" {
			of = "containment"
		}
		if of == subsystem {
			continue
		}
		ss := g.subs[of]
		if ss == nil {
			ss = &hierarchy{verts: verts, kids: make([][]int32, n), in: make([]bool, n), own: true}
			g.subs[of] = ss
		}
		a, b := index[e.Source], index[e.Target]
		ss.kids[a] = append(ss.kids[a], b)
		ss.in[a], ss.in[b] = true, true
	}
	for _, ss := range g.subs {
		ss.findRoots()
	}
	if err := g.graft(); err != nil {
		return nil, 0, err
	}
	return g, n, nil
}

type jobspecDoc struct {
	Resources []jobspecVertex `json:"resources"`
	// Requires is fluxq's block: for each other subsystem, the patterns the
	// matched vertices must fit there. Fluxion refuses a jobspec with a fifth
	// top-level key, so the same block is also read from attributes.system.
	Requires   map[string][]Pattern `json:"requires"`
	Attributes struct {
		System struct {
			Duration    float64              `json:"duration"`
			Constraints json.RawMessage      `json:"constraints"`
			Requires    map[string][]Pattern `json:"requires"`
		} `json:"system"`
	} `json:"attributes"`
}

type jobspecVertex struct {
	Type      string          `json:"type"`
	Count     json.RawMessage `json:"count"`
	Exclusive bool            `json:"exclusive"`
	With      []jobspecVertex `json:"with"`
}

func (v jobspecVertex) spec() (Spec, error) {
	out := Spec{Type: v.Type, Count: 1, Exclusive: v.Exclusive}
	if len(v.Count) > 0 {
		var ranged struct {
			Min      int64  `json:"min"`
			Max      *int64 `json:"max"`
			Operator string `json:"operator"`
			Operand  int64  `json:"operand"`
		}
		if n, err := strconv.ParseInt(string(v.Count), 10, 64); err == nil {
			out.Count = n
		} else if err := json.Unmarshal(v.Count, &ranged); err == nil && ranged.Min > 0 {
			// A range takes as many as there are, up to its maximum. With no
			// maximum it is open, in steps of one.
			out.Count, out.Max, out.Op, out.Operand = ranged.Min, math.MaxUint32, '+', 1
			if ranged.Max != nil {
				if len(ranged.Operator) != 1 || *ranged.Max < ranged.Min {
					return out, fmt.Errorf("count %s of %s is not a valid range", v.Count, v.Type)
				}
				out.Max, out.Op, out.Operand = *ranged.Max, ranged.Operator[0], ranged.Operand
			}
		} else {
			return out, fmt.Errorf("count %s of %s is not a number or a range", v.Count, v.Type)
		}
	}
	for _, k := range v.With {
		kid, err := k.spec()
		if err != nil {
			return out, err
		}
		out.With = append(out.With, kid)
	}
	return out, nil
}

// ParseJobspec reads a jobspec written as JSON and builds its request: the
// resources, the duration and the RFC 31 constraint.
func (g *Graph) ParseJobspec(blob []byte) (*Request, error) {
	var doc jobspecDoc
	if err := json.Unmarshal(blob, &doc); err != nil {
		return nil, err
	}
	written := make([]Spec, 0, len(doc.Resources))
	for _, v := range doc.Resources {
		sp, err := v.spec()
		if err != nil {
			return nil, err
		}
		written = append(written, sp)
	}
	readings, ok := splitXor(written)
	if !ok {
		return nil, fmt.Errorf("xor_slot: more than %d ways to read the request", maxReadings)
	}
	specs := readings[0]
	var cons Constraint
	source := string(doc.Attributes.System.Constraints)
	if source != "" && source != "null" && source != "{}" {
		c, err := ParseConstraint(doc.Attributes.System.Constraints)
		if err != nil {
			return nil, err
		}
		if usesNames(c) && !g.Hosts {
			return nil, fmt.Errorf("constraint names hosts or ranks: load the graph with host names kept")
		}
		cons = c
	} else {
		source = ""
	}
	// Fluxion refuses a duration that is negative or too long to count in seconds.
	duration := doc.Attributes.System.Duration
	if duration < 0 || duration >= math.MaxInt64 {
		req := g.NewRequest(specs, 0, source, cons)
		req.Invalid = "duration out of range"
		return req, nil
	}
	req := g.NewRequest(specs, int64(duration), source, cons)
	for _, other := range readings[1:] {
		req.Else = append(req.Else, g.NewRequest(other, int64(duration), source, cons))
	}
	for _, requires := range []map[string][]Pattern{doc.Requires, doc.Attributes.System.Requires} {
		for name, patterns := range requires {
			if err := g.Require(req, name, patterns); err != nil {
				return nil, err
			}
			for _, other := range req.Else {
				other.Mask, other.Draws = req.Mask, req.Draws
				if other.Invalid == "" {
					other.Invalid = req.noPool
				}
			}
		}
	}
	return req, nil
}

// maxReadings is Fluxion's limit on the ways one request can be read.
const maxReadings = 1000

// splitXor returns every way to read siblings that hold xor_slot vertices, in
// the order Fluxion tries them. xor_slot siblings are alternatives: each
// reading has exactly one of them, as a slot, after the other siblings. It
// reports false when there are more than maxReadings.
func splitXor(siblings []Spec) ([][]Spec, bool) {
	base := [][]Spec{nil}
	var options []Spec
	for _, sp := range siblings {
		below, ok := splitXor(sp.With)
		if !ok {
			return nil, false
		}
		if sp.Type == "xor_slot" {
			for _, with := range below {
				option := sp
				option.Type, option.With = "slot", with
				if options = append(options, option); len(options) > maxReadings {
					return nil, false
				}
			}
			continue
		}
		var next [][]Spec
		for _, sofar := range base {
			for _, with := range below {
				one := sp
				one.With = with
				if next = append(next, append(sofar[:len(sofar):len(sofar)], one)); len(next) > maxReadings {
					return nil, false
				}
			}
		}
		base = next
	}
	if len(options) == 0 {
		return base, true
	}
	var out [][]Spec
	for _, sofar := range base {
		for _, option := range options {
			if out = append(out, append(sofar[:len(sofar):len(sofar)], option)); len(out) > maxReadings {
				return nil, false
			}
		}
	}
	return out, true
}
