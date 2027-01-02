package main

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

func leadingGlobCase(s string, fold bool) (string, globCase) {
	mode := globExact
	if fold {
		mode = globFold
	}
	for {
		n := globCasePrefix(s)
		if n == 0 {
			break
		}
		mode = globCase(s[n-2])
		s = s[n:]
	}
	return s, mode
}

// A component consisting of literal text and exact-case flags uses a
// direct filesystem lookup. Zsh 5.9 uses the first literal run as its
// lookup key when a redundant (#I) separates two literal runs.
// A wildcard or a change of mode requires matching the entire pattern.
func exactCaseLiteral(s string, fold bool) (string, bool) {
	if !strings.Contains(s, "(#") {
		return "", false
	}
	s, mode := leadingGlobCase(s, fold)
	if mode != globExact || strings.ContainsAny(s, "\\*?[]^~|<>") {
		return "", false
	}
	name, _, _ := strings.Cut(s, "(")
	if name == "" || strings.ContainsAny(name, "#)") {
		return "", false
	}
	for s = s[len(name):]; len(s) > 0; {
		n := globCasePrefix(s)
		if n == 0 || globCase(s[n-2]) != globExact {
			return "", false
		}
		s = s[n:]
		i := strings.IndexAny(s, "(#)")
		if i < 0 {
			break
		}
		s = s[i:]
	}
	return name, true
}

// A nested exclusion tests the substring consumed by its own branch.
// Keep ordinary patterns on the regular expression path. For grouped
// exclusions, combine sets of possible end offsets so a later suffix
// can still use a shorter match.
func (env wordEnv) compileFilenamePattern(s string, extended, fold bool) (func(string) bool, error) {
	scopedFlags := (fold || strings.Contains(s, "|")) && strings.Contains(s, "(#")
	if !extended || !strings.Contains(s, "(") || (!strings.ContainsAny(s, "~^") && !scopedFlags) {
		m, err := env.compilePathPattern(s, extended, fold)
		return m.matches, err
	}
	// NO_CASE_GLOB sets the initial matching mode after leading flags.
	// An explicit switch inside the component can still turn it off.
	s, initial := leadingGlobCase(s, fold)
	mode := filenameCase{requested: initial, active: initial, initial: initial}
	if fold {
		mode.active = globFold
	}
	root, err := env.parseFilenameExpr(s, &mode, 0)
	if err != nil {
		return nil, err
	}
	return root.matches, nil
}

// When both ends are fixed, complement and alternation can test the
// subject directly. Peel literal neighbours before looking for splits.
// Shell parameters can be much larger than filesystem components.
func (n *filenameExpr) matches(name string) bool {
	switch n.op {
	case 0:
		return n.atom.matches(name)
	case '^':
		return !n.parts[0].matches(name)
	case '|':
		for _, part := range n.parts {
			if part.matches(name) {
				return true
			}
		}
		return false
	case '~':
		if !n.parts[0].matches(name) {
			return false
		}
		for _, part := range n.parts[1:] {
			if part.matches(name) {
				return false
			}
		}
		return true
	case '.':
		parts := n.parts
		for len(parts) > 1 {
			if lit, ok := parts[0].literal(); ok {
				if !strings.HasPrefix(name, lit) {
					return false
				}
				name, parts = name[len(lit):], parts[1:]
			} else if lit, ok := parts[len(parts)-1].literal(); ok {
				if !strings.HasSuffix(name, lit) {
					return false
				}
				name, parts = name[:len(name)-len(lit)], parts[:len(parts)-1]
			} else {
				break
			}
		}
		if len(parts) == 1 {
			return parts[0].matches(name)
		}
		n = &filenameExpr{op: '.', parts: parts}
	}
	run := filenameRun{name: name, memo: make(map[filenameStart][]bool)}
	return run.ends(n, 0)[len(name)]
}

func (n *filenameExpr) literal() (string, bool) {
	if n.op != 0 || n.atom.negate || len(n.atom.exclude) > 0 {
		return "", false
	}
	return n.atom.include.LiteralPrefix()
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
	// Keep the cache bounded even for long scalar patterns with many
	// possible split points. Uncached offsets remain valid candidates.
	if len(r.memo) < (8<<20)/(len(out)+64) {
		r.memo[key] = out
	}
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
	requested, active, initial, positive globCase
	switched, excluding                  bool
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
func (env wordEnv) parseFilenameExpr(s string, mode *filenameCase, level int) (*filenameExpr, error) {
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
			if depth == 0 && (!strings.HasPrefix(s[open:], "(#") || isGlobCaseFlag(s[open:i+1])) {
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
		child, err := env.parseFilenameExpr(part, mode, level+1)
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
		restore := false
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
			// All alternatives start in the entry mode. A case switch
			// in any branch restores the requested mode for the suffix.
			if n.op == '|' && mode.requested != entry.requested {
				restore = true
			}
			start = end + 1
		}
		if restore {
			mode.active = entry.requested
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
		m, err := env.compileCasePattern(s, true, mode.active, "^(?:", ")$")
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
		if flag := s[span[0]:span[1]]; isGlobCaseFlag(flag) {
			if want := globCase(flag[len(flag)-2]); want != mode.requested {
				mode.requested, mode.active = want, want
				mode.switched = true
			}
			start = span[1]
			continue
		}
		nested := *mode
		child, err := env.parseFilenameExpr(s[span[0]+1:span[1]-1], &nested, level+1)
		if err != nil {
			return nil, err
		}
		// A group restores the enclosing flag only when it changed.
		// The excluded part never contributes a switch to the suffix.
		if !strings.HasPrefix(s[span[1]:], "#") {
			if nested.requested != mode.requested {
				mode.active = mode.requested
			} else if !nested.excluding {
				mode.active = nested.active
			} else if !mode.excluding {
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
