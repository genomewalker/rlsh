package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"
)

// A zregexparse expression is an ordered graph of glob matches. Branches
// compete only until one component matches. There is no global backtracking.
type zrNode struct {
	next, alt                              *zrNode
	branch, action                         bool
	code, pattern, look, guard, completion string
	mode                                   byte
	rx, trailing                           *zMatcher
}

type zrParser struct{ args []string }

func (p *zrParser) peek() string {
	if len(p.args) == 0 {
		return ""
	}
	return p.args[0]
}
func (p *zrParser) take() string {
	a := p.args[0]
	p.args = p.args[1:]
	return a
}

func zrInvalid(s string) error { return fmt.Errorf("invalid regex : %s", s) }

// Keep a single open edge at the end of each sequence. A shared exit
// joins alternatives and a cycle implements greedy zero-or-more.
func (p *zrParser) expression(depth int) (*zrNode, **zrNode, error) {
	if depth > 128 {
		return nil, nil, errors.New("regex nesting too deep")
	}
	end := &zrNode{branch: true}
	var first *zrNode
	choice := &first
	for {
		var seq *zrNode
		tail := &seq
		for len(p.args) > 0 && p.peek() != "|" && p.peek() != ")" {
			a := p.take()
			n := &zrNode{}
			out := &n.next
			switch {
			case a == "(":
				var err error
				n, out, err = p.expression(depth + 1)
				if err != nil {
					return nil, nil, err
				}
				if len(p.args) == 0 {
					return nil, nil, errors.New("not enough regex arguments")
				}
				p.take()
			case strings.HasPrefix(a, "/"):
				if strings.HasSuffix(a, "/+") || strings.HasSuffix(a, "/-") {
					n.mode = a[len(a)-1]
					a = a[:len(a)-1]
				}
				if len(a) < 2 || !strings.HasSuffix(a, "/") {
					return nil, nil, zrInvalid(a)
				}
				n.pattern = a[1 : len(a)-1]
				if s := p.peek(); len(s) >= 2 && s[0] == '%' && s[len(s)-1] == '%' {
					n.look = p.take()[1 : len(s)-1]
				}
				if strings.HasPrefix(p.peek(), "-") {
					n.guard = p.take()[1:]
				}
				if strings.HasPrefix(p.peek(), ":") {
					n.completion = p.take()[1:]
				}
			case len(a) >= 2 && a[0] == '{' && a[len(a)-1] == '}':
				n.action = true
				n.code = a[1 : len(a)-1]
			default:
				return nil, nil, zrInvalid(a)
			}
			for !n.action && p.peek() == "#" {
				p.take()
				loop := &zrNode{branch: true, next: n}
				*out = loop
				n, out = loop, &loop.alt
			}
			*tail = n
			tail = out
		}
		*tail = end
		if p.peek() != "|" {
			*choice = seq
			break
		}
		p.take()
		split := &zrNode{branch: true, next: seq}
		*choice = split
		choice = &split.alt
	}
	return first, &end.next, nil
}

type zrAction struct {
	code string
	prev *zrAction
}
type zrPath struct {
	node    *zrNode
	actions *zrAction
}

// Collect transitions in expression order. Delay brace actions until
// their following match is accepted, or a terminal path is selected.
func zrChoices(root *zrNode) []zrPath {
	var result []zrPath
	seen := map[*zrNode]bool{}
	stack := []zrPath{{node: root}}
	for len(stack) > 0 {
		i := len(stack) - 1
		path := stack[i]
		stack = stack[:i]
		n := path.node
		if seen[n] {
			continue
		}
		seen[n] = true
		switch {
		case n == nil || (!n.branch && !n.action):
			result = append(result, path)
		case n.action:
			stack = append(stack, zrPath{n.next, &zrAction{n.code, path.actions}})
		default:
			if n.alt != nil {
				stack = append(stack, zrPath{n.alt, path.actions})
			}
			stack = append(stack, zrPath{n.next, path.actions})
		}
	}
	return result
}

func (n *zrNode) match(env wordEnv, s string, bytes bool, work *int) ([]int, error) {
	if n.pattern == "[]" {
		return nil, nil
	}
	if n.rx == nil {
		pattern := "(#b)((#B)" + n.pattern + ")" + n.look + "*"
		if bytes {
			pattern = matchBytes(pattern)
		}
		rx, err := env.compilePatternExpr(pattern, true, false, "^(?:", ")$")
		if err != nil {
			return nil, err
		}
		if rx.scoped != nil {
			// A scoped complement cannot supply the regexp capture that
			// normally identifies the consumed prefix. Test its boundary
			// explicitly, including the unconsumed lookahead.
			body, tail := n.pattern, n.look+"*"
			if bytes {
				body, tail = matchBytes(body), matchBytes(tail)
			}
			rx, err = env.compilePathPattern(body, true, false)
			if err != nil {
				return nil, err
			}
			trailing, err := env.compilePathPattern(tail, true, false)
			if err != nil {
				return nil, err
			}
			n.trailing = &trailing
		}
		n.rx = &rx
	}
	subject := s
	if bytes {
		subject = matchBytes(s)
	}
	var bounds []int
	if n.trailing == nil {
		bounds = n.rx.include.FindStringSubmatchIndex(subject)
	} else {
		for end := len(subject); ; {
			*work -= len(subject) + 1
			if *work < 0 {
				return nil, errors.New("pattern search too large")
			}
			if n.rx.matches(subject[:end]) && n.trailing.matches(subject[end:]) {
				bounds = []int{0, len(subject), 0, end}
				break
			}
			if end == 0 {
				break
			}
			_, size := utf8.DecodeLastRuneInString(subject[:end])
			end -= size
		}
	}
	// An unbalanced component can close the wrapper early and let
	// an alternative bypass the capture used to advance the cursor.
	if len(bounds) >= 4 && bounds[2] != 0 {
		return nil, errors.New("invalid consumption capture")
	}
	if len(bounds) < 4 || n.trailing == nil && !n.rx.allowed(subject) {
		return nil, nil
	}
	if len(subject) != len(s) {
		runeOffsets(subject, bounds)
	}
	return bounds, nil
}

func (m *machine) zrCode(code string) bool {
	if code == "" {
		return true
	}
	if err := m.runContextText([]string{"eval", "--", code}, "zregexparse"); err != nil {
		m.reportCommandError("zregexparse", err)
		return false
	}
	return m.status == 0
}
func (m *machine) zrActions(action *zrAction) {
	var codes []string
	for ; action != nil; action = action.prev {
		codes = append(codes, action.code)
	}
	for i := len(codes) - 1; i >= 0 && !m.stopList(); i-- {
		m.zrCode(codes[i])
	}
}

func (m *machine) zregexparse(args []string) int {
	fail := func(status int, err error) int { m.reportCommandError("zregexparse", err); return status }
	complete := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		a := args[0]
		args = args[1:]
		if a == "-" || a == "--" {
			break
		}
		for _, opt := range strings.TrimPrefix(a[1:], "-") {
			if opt != 'c' {
				return fail(1, fmt.Errorf("bad option: -%c", opt))
			}
			complete = true
		}
	}
	if len(args) < 3 {
		return fail(1, errors.New("not enough arguments"))
	}
	p := zrParser{args[3:]}
	root, _, err := p.expression(0)
	if err != nil {
		return fail(3, err)
	}
	if len(p.args) > 0 {
		return fail(3, zrInvalid(p.peek()))
	}
	env := m.initializerEnv()
	bytes := byteLocale(env)
	left, right := 0, 0
	positions := func() error {
		for i, v := range []int{left, right} {
			name := args[i]
			if !syntax.ValidName(name) {
				return fmt.Errorf("not an identifier: %s", name)
			}
			kind := m.types[name]
			if !env.Get(name).IsSet() {
				kind = integerKind(10)
			}
			if err := m.assign(name, strconv.Itoa(v), kind); err != nil {
				return err
			}
		}
		return nil
	}
	if err := positions(); err != nil {
		return fail(1, err)
	}
	s := args[2]
	var pending []string
	empty := map[*zrNode]bool{}
	work := 1 << 27
	for !m.stopList() {
		var terminal *zrPath
		advanced, hasPattern := false, false
		choices := zrChoices(root)
		work -= len(choices) * 32
		if work < 0 {
			return fail(3, errors.New("pattern search too large"))
		}
		for _, path := range choices {
			n := path.node
			if n == nil {
				terminal = &path
				continue
			}
			hasPattern = true
			if n.completion != "" {
				if len(pending) >= 1<<16 {
					return fail(3, errors.New("too many completion actions"))
				}
				pending = append(pending, n.completion)
			}
			if advanced || empty[n] {
				continue
			}
			work -= len(s) + 1
			if work < 0 {
				return fail(3, errors.New("pattern search too large"))
			}
			bounds, err := n.match(env, s, bytes, &work)
			if err != nil {
				return 3
			}
			if bounds == nil {
				continue
			}
			old := [][]string{m.arrays["match"], m.arrays["mbegin"], m.arrays["mend"]}
			if _, err := storeCapturesAt(env, s, bounds, false, false, 0); err != nil {
				return fail(1, err)
			}
			if !m.zrCode(n.guard) {
				if m.stopList() {
					return m.status
				}
				continue
			}
			if path.actions != nil {
				for i, key := range []string{"match", "mbegin", "mend"} {
					if err := m.setArray(key, old[i]); err != nil {
						return fail(1, err)
					}
				}
				m.zrActions(path.actions)
				if m.stopList() {
					return m.status
				}
				if _, err := storeCapturesAt(env, s, bounds, false, false, 0); err != nil {
					return fail(1, err)
				}
			}
			size := bounds[3]
			count := size
			if !bytes {
				count = utf8.RuneCountInString(s[:size])
			}
			right += count
			if size == 0 {
				empty[n] = true
			} else {
				clear(empty)
			}
			s = s[size:]
			if n.mode == '-' || n.mode != '+' && size > 0 {
				left = right
				pending = nil
			}
			if err := positions(); err != nil {
				return fail(1, err)
			}
			root = n.next
			advanced = true
			if n.mode == '-' || n.mode != '+' && size > 0 {
				break
			}
		}
		if advanced {
			continue
		}
		if !complete && s == "" && terminal != nil {
			m.zrActions(terminal.actions)
			return 0
		}
		for _, code := range pending {
			if m.stopList() {
				return m.status
			}
			m.zrCode(code)
		}
		if hasPattern {
			return 1
		}
		return 2
	}
	return m.status
}
