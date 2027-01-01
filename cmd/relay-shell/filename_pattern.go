package main

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// A nested exclusion tests the substring consumed by its own branch.
// Keep ordinary patterns on the regular expression path. For grouped
// exclusions, combine sets of possible end offsets so a later suffix
// can still use a shorter match.
func compileFilenamePattern(s string, extended, fold bool) (func(string) bool, error) {
	scopedFlags := (fold || strings.Contains(s, "|")) && strings.Contains(s, "(#")
	if !extended || !strings.Contains(s, "(") || (!strings.ContainsAny(s, "~^") && !scopedFlags) {
		m, err := compilePathPattern(s, extended, fold)
		return m.matches, err
	}
	// NO_CASE_GLOB sets the initial matching mode after leading flags.
	// An explicit switch inside the component can still turn it off.
	initial := fold
	for strings.HasPrefix(s, "(#i)") || strings.HasPrefix(s, "(#I)") {
		initial = s[2] == 'i'
		s = s[4:]
	}
	mode := filenameCase{requested: initial, active: initial || fold, initial: initial}
	root, err := parseFilenameExpr(s, &mode, 0)
	if err != nil {
		return nil, err
	}
	return func(name string) bool {
		run := filenameRun{name: name, memo: make(map[filenameStart][]bool)}
		return run.ends(root, 0)[len(name)]
	}, nil
}

type filenameExpr struct {
	op    byte
	parts []*filenameExpr
	atom  zMatcher
}
type filenameStart struct {
	expr   *filenameExpr
	offset int
}
type filenameRun struct {
	name string
	memo map[filenameStart][]bool
}

func (r filenameRun) ends(n *filenameExpr, start int) []bool {
	key := filenameStart{n, start}
	if cached := r.memo[key]; cached != nil {
		return cached
	}
	out := make([]bool, len(r.name)+1)
	union := func(a, b []bool) {
		for i, ok := range b {
			if ok {
				a[i] = true
			}
		}
	}
	switch n.op {
	case '|':
		for _, part := range n.parts {
			union(out, r.ends(part, start))
		}
	case '~':
		copy(out, r.ends(n.parts[0], start))
		for _, part := range n.parts[1:] {
			for i, ok := range r.ends(part, start) {
				if ok {
					out[i] = false
				}
			}
		}
	case '^':
		excluded := r.ends(n.parts[0], start)
		for i := start; i <= len(r.name); i = nextFilenameOffset(r.name, i) {
			out[i] = !excluded[i]
		}
	case '*', '+':
		out[start] = n.op == '*'
		union(out, r.ends(n.parts[0], start))
		// A repetition can only advance, even if its body matches empty.
		for i := start + 1; i < len(out); i++ {
			if out[i] {
				union(out, r.ends(n.parts[0], i))
			}
		}
	case '.':
		out[start] = true
		for _, part := range n.parts {
			next := make([]bool, len(out))
			for i, ok := range out {
				if ok {
					union(next, r.ends(part, i))
				}
			}
			out = next
		}
	default:
		for i := start; i <= len(r.name); i = nextFilenameOffset(r.name, i) {
			out[i] = n.atom.matches(r.name[start:i])
		}
	}
	r.memo[key] = out
	return out
}

func nextFilenameOffset(name string, i int) int {
	if i == len(name) {
		return i + 1
	}
	_, size := utf8.DecodeRuneInString(name[i:])
	return i + size
}

// Zsh emits a case switch only when the requested flag changes. The
// first exclusion starts matching in the component's initial mode, even
// when the preceding branch ended in a different mode. Later exclusions
// share switches made by earlier exclusions.
type filenameCase struct {
	requested, active   bool
	initial, switched   bool
	excluding, positive bool
}

func (m *filenameCase) exclude() {
	if m.excluding {
		return
	}
	m.positive = m.active
	if m.switched {
		m.active = m.initial
	}
	m.excluding = true
}

// Split alternatives before exclusions. Quoted operators and bracket
// expressions remain in their original regex atoms.
func parseFilenameExpr(s string, mode *filenameCase, level int) (*filenameExpr, error) {
	if level > 128 {
		return nil, fmt.Errorf("glob pattern nested too deeply")
	}
	var groups [][2]int
	var bars, tildes []int
	depth, open := 0, 0
	caret := -1
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '[':
			end := globClassEnd(s[i:])
			if end < 0 {
				return nil, fmt.Errorf("invalid glob class")
			}
			i += end
		case '(':
			if depth == 0 {
				open = i
			}
			depth++
		case ')':
			if depth == 0 {
				return nil, fmt.Errorf("unmatched glob parenthesis")
			}
			depth--
			if depth == 0 && (!strings.HasPrefix(s[open:], "(#") || s[open:i+1] == "(#i)" || s[open:i+1] == "(#I)") {
				groups = append(groups, [2]int{open, i + 1})
			}
		case '|':
			if depth == 0 {
				bars = append(bars, i)
			}
		case '^':
			if depth == 0 && caret < 0 {
				caret = i
			}
		case '~':
			if depth == 0 && i+1 < len(s) && s[i+1] != '|' {
				tildes = append(tildes, i)
			}
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("unmatched glob parenthesis")
	}
	n := new(filenameExpr)
	add := func(part string) error {
		child, err := parseFilenameExpr(part, mode, level+1)
		if err == nil {
			n.parts = append(n.parts, child)
		}
		return err
	}
	if len(bars) > 0 || len(tildes) > 0 {
		n.op = '|'
		cuts := bars
		if len(cuts) == 0 {
			n.op = '~'
			cuts = tildes
		}
		start := 0
		entry := *mode
		var positive filenameCase
		for i, end := range append(cuts, len(s)) {
			if n.op == '|' {
				*mode = entry
			} else if i == 1 {
				positive = *mode
				mode.exclude()
			}
			if err := add(s[start:end]); err != nil {
				return nil, err
			}
			start = end + 1
		}
		if n.op == '~' {
			*mode = positive
		}
		return n, nil
	}
	// Complement binds to the rest of the branch, including groups.
	if caret > 0 {
		n.op = '.'
		if err := add(s[:caret]); err != nil {
			return nil, err
		}
		return n, add(s[caret:])
	}
	if caret == 0 {
		n.op = '^'
		mode.exclude()
		return n, add(s[1:])
	}
	if len(groups) == 0 {
		m, err := compilePathPattern(s, true, mode.active)
		n.atom = m
		return n, err
	}
	n.op = '.'
	start := 0
	for _, span := range groups {
		if span[0] > start {
			if err := add(s[start:span[0]]); err != nil {
				return nil, err
			}
		}
		// A flag applies to subsequent atoms and nested groups in this
		// branch. Returning from a group restores the enclosing setting.
		if flag := s[span[0]:span[1]]; flag == "(#i)" || flag == "(#I)" {
			if want := flag == "(#i)"; want != mode.requested {
				mode.requested, mode.active = want, want
				mode.switched = true
			}
			start = span[1]
			continue
		}
		nested := *mode
		child, err := parseFilenameExpr(s[span[0]+1:span[1]-1], &nested, level+1)
		if err != nil {
			return nil, err
		}
		// A group restores the enclosing flag only when it changed.
		// The excluded part never contributes a switch to the suffix.
		if !strings.HasPrefix(s[span[1]:], "#") {
			if nested.requested != mode.requested {
				mode.active = mode.requested
			} else if nested.excluding && !mode.excluding {
				mode.active = nested.positive
			}
		}
		start = span[1]
		if strings.HasPrefix(s[start:], "#") {
			start++
			op := byte('*')
			if strings.HasPrefix(s[start:], "#") {
				op = '+'
				start++
			}
			child = &filenameExpr{op: op, parts: []*filenameExpr{child}}
		}
		n.parts = append(n.parts, child)
	}
	if start < len(s) {
		if err := add(s[start:]); err != nil {
			return nil, err
		}
	}
	if len(n.parts) == 1 {
		return n.parts[0], nil
	}
	return n, nil
}
