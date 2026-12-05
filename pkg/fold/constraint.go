package fold

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Constraint is an RFC 31 constraint: a test on the properties of a vertex.
// As in Fluxion, a job's constraint is tested at node vertices.
type Constraint interface {
	holds(props map[string]bool) bool
}

type propertyTest struct{ names []string } // all must hold; "^name" means absent
// nameTest holds for a node that is one of the named hosts or ranks. The
// names are the properties a graph loaded with Options.Hosts gives every node.
type nameTest struct{ names []string }

func (t nameTest) holds(props map[string]bool) bool {
	for _, name := range t.names {
		if props[name] {
			return true
		}
	}
	return false
}

const (
	hostProp = "\x01host\x01"
	rankProp = "\x01rank\x01"
)

// usesNames reports whether the constraint tests host names or ranks.
func usesNames(c Constraint) bool {
	switch c := c.(type) {
	case nameTest:
		return true
	case allOf:
		for _, sub := range c {
			if usesNames(sub) {
				return true
			}
		}
	case anyOf:
		for _, sub := range c {
			if usesNames(sub) {
				return true
			}
		}
	case not:
		return usesNames(c.c)
	}
	return false
}

// expand writes out a host list or id set: "node[0-2,7]" is node0, node1,
// node2 and node7; "3-5" is 3, 4 and 5; commas outside brackets separate.
func expand(text string) ([]string, error) {
	var out []string
	depth, start := 0, 0
	for i := 0; i <= len(text); i++ {
		if i < len(text) && text[i] == '[' {
			depth++
		} else if i < len(text) && text[i] == ']' {
			depth--
		}
		if i < len(text) && (text[i] != ',' || depth > 0) {
			continue
		}
		item := strings.TrimSpace(text[start:i])
		start = i + 1
		open, shut := strings.Index(item, "["), strings.LastIndex(item, "]")
		prefix, ranges, suffix := "", item, ""
		if open >= 0 && shut > open {
			prefix, ranges, suffix = item[:open], item[open+1:shut], item[shut+1:]
		} else if _, err := strconv.Atoi(strings.ReplaceAll(item, "-", "")); err != nil || item == "" {
			if item != "" {
				out = append(out, item) // a plain host name
			}
			continue
		}
		for _, r := range strings.Split(ranges, ",") {
			lo, hi, isRange := strings.Cut(strings.TrimSpace(r), "-")
			if !isRange {
				hi = lo
			}
			a, err1 := strconv.Atoi(lo)
			b, err2 := strconv.Atoi(hi)
			if err1 != nil || err2 != nil || b < a || b-a > 1<<20 {
				return nil, fmt.Errorf("constraint: cannot read %q", item)
			}
			for n := a; n <= b; n++ {
				out = append(out, prefix+fmt.Sprintf("%0*d", len(lo), n)+suffix)
			}
		}
	}
	return out, nil
}

type allOf []Constraint
type anyOf []Constraint
type not struct{ c Constraint }

func (t propertyTest) holds(props map[string]bool) bool {
	for _, name := range t.names {
		if want := !strings.HasPrefix(name, "^"); props[strings.TrimPrefix(name, "^")] != want {
			return false
		}
	}
	return true
}

func (a allOf) holds(props map[string]bool) bool {
	for _, c := range a {
		if !c.holds(props) {
			return false
		}
	}
	return true
}

func (a anyOf) holds(props map[string]bool) bool {
	for _, c := range a {
		if c.holds(props) {
			return true
		}
	}
	return false
}

func (n not) holds(props map[string]bool) bool { return !n.c.holds(props) }

// ParseConstraint reads an RFC 31 constraint object: {"properties": [...]},
// {"and": [...]}, {"or": [...]}, {"not": [...]}, {"hostlist": [...]},
// {"ranks": [...]}. Other operators are refused, not ignored.
func ParseConstraint(blob json.RawMessage) (Constraint, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(blob, &obj); err != nil {
		return nil, fmt.Errorf("constraint: %v", err)
	}
	var parts allOf
	for op, arg := range obj {
		switch op {
		case "properties":
			var names []string
			if err := json.Unmarshal(arg, &names); err != nil {
				return nil, fmt.Errorf("constraint properties: %v", err)
			}
			parts = append(parts, propertyTest{names})
		case "hostlist", "ranks":
			var items []json.RawMessage
			if err := json.Unmarshal(arg, &items); err != nil {
				return nil, fmt.Errorf("constraint %s: %v", op, err)
			}
			prop := hostProp
			if op == "ranks" {
				prop = rankProp
			}
			var test nameTest
			for _, item := range items {
				names, err := expand(strings.Trim(string(item), `"`))
				if err != nil {
					return nil, err
				}
				for _, name := range names {
					if op == "ranks" { // ranks are numbers: 007 is 7
						name = strings.TrimLeft(name, "0")
						if name == "" {
							name = "0"
						}
					}
					test.names = append(test.names, prop+name)
				}
			}
			parts = append(parts, test)
		case "and", "or", "not":
			var items []json.RawMessage
			if err := json.Unmarshal(arg, &items); err != nil {
				return nil, fmt.Errorf("constraint %s: %v", op, err)
			}
			var subs []Constraint
			for _, item := range items {
				c, err := ParseConstraint(item)
				if err != nil {
					return nil, err
				}
				subs = append(subs, c)
			}
			switch op {
			case "and":
				parts = append(parts, allOf(subs))
			case "or":
				parts = append(parts, anyOf(subs))
			default:
				parts = append(parts, not{allOf(subs)})
			}
		default:
			return nil, fmt.Errorf("constraint operator %q is not supported", op)
		}
	}
	if len(parts) == 1 {
		return parts[0], nil
	}
	return parts, nil
}

// PropSet interns a set of property names. A property written name=value is
// stored under both "name" and "name=value", so a constraint can ask for either.
func (s *Store) PropSet(props []string) int32 {
	if len(props) == 0 {
		return 0
	}
	set := map[string]bool{}
	for _, p := range props {
		set[p] = true
		if i := strings.Index(p, "="); i > 0 {
			set[p[:i]] = true
		}
	}
	list := make([]string, 0, len(set))
	for p := range set {
		list = append(list, p)
	}
	sort.Strings(list)
	key := strings.Join(list, "\x00")
	if id, ok := s.propSets[key]; ok {
		return id
	}
	id := int32(len(s.propLists))
	s.propSets[key] = id
	s.propLists = append(s.propLists, list)
	return id
}

// constraintID interns a constraint by its source text. 0 is "no constraint".
func (s *Store) constraintID(source string, c Constraint) int32 {
	if c == nil {
		return 0
	}
	if id, ok := s.consByKey[source]; ok {
		return id
	}
	id := int32(len(s.cons))
	s.consByKey[source] = id
	s.cons = append(s.cons, c)
	return id
}

// allows reports whether a vertex with this property set meets the constraint.
func (s *Store) allows(cons, props int32) bool {
	if cons == 0 {
		return true
	}
	key := uint64(uint32(cons))<<32 | uint64(uint32(props))
	if v, ok := s.consMemo[key]; ok {
		return v
	}
	set := make(map[string]bool, len(s.propLists[props]))
	for _, p := range s.propLists[props] {
		set[p] = true
	}
	v := s.cons[cons].holds(set)
	s.consMemo[key] = v
	return v
}
