package main

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/expand"

	"mvdan.cc/sh/v3/syntax"
)

type unknownMathFunction string

func (name unknownMathFunction) Error() string { return "unknown function: " + string(name) }

func mathCallError(s string) error {
	if i := strings.IndexByte(s, '('); i > 0 && syntax.ValidName(s[:i]) && callEnd(s, i) == len(s) {
		return unknownMathFunction(s[:i])
	}
	return nil
}

// An unknown function fails before its arguments are evaluated. Keep the
// argument list opaque, but never hide shell expansions or command boundaries.
const mathChars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_#.+-*/%&|^~<>() \t!=?:,[]"

func callEnd(s string, open int) int {
	return findCallEnd(s, open, false)
}

// Only source operands can contain shell expansions. Re-parsing stored
// numeric data must never create a parameter or command substitution.
func findCallEnd(s string, open int, source bool) int {
	depth := 0
	for i := open; i < len(s) && i-open < 4096; i++ {
		switch s[i] {
		case '$', '{', '}':
			if !source {
				return -1
			}
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		default:
			if !strings.ContainsRune(mathChars, rune(s[i])) {
				return -1
			}
		}
	}
	return -1
}

type mathCall struct {
	raw     string
	right   int // closing delimiter of the enclosing arithmetic expression
	missing int // group offset after a literal or parameter
	word    *syntax.Word
}
type mathCalls map[int]mathCall

// The Bash parser stops at the opening parenthesis, or reports the
// enclosing arithmetic command or incomplete ternary instead.
func (calls mathCalls) recover(src string, e syntax.ParseError) bool {
	at := int(e.Pos.Offset())
	switch e.Text {
	case "not a valid arithmetic operator: (":
		return calls.add(src, at, true)
	case "reached ( without matching (( with ))":
		if !strings.HasPrefix(src[at:], "((") {
			return false
		}
		at += 2
	case "reached ( without matching ( with )", "ternary operator missing : after ?":
		at++
	default:
		return false
	}
	return calls.scan(src, at, true)
}

func (calls mathCalls) scan(src string, at int, source bool) bool {
	found := false
	depth := 0
	for i := at; i < len(src) && i-at < 4096; i++ {
		if source && src[i] == '$' {
			// Scan across simple parameter names only. A substitution
			// has its own grammar and is not part of this scan.
			if i+1 == len(src) || src[i+1] == '(' {
				break
			}
			if src[i+1] == '{' {
				j := strings.IndexByte(src[i+2:], '}')
				if j < 0 || !syntax.ValidName(src[i+2:i+2+j]) {
					break
				}
				i += j + 2
			}
			continue
		}
		if !strings.ContainsRune(mathChars, rune(src[i])) {
			break
		}
		switch src[i] {
		case '(':
			if calls.add(src, i, source) {
				found = true
				i = findCallEnd(src, i, source) - 1
				continue
			}
			depth++
		case ')':
			if depth == 0 {
				return found
			}
			depth--
		}
	}
	return found
}

func (calls mathCalls) add(src string, open int, source bool) bool {
	if open >= len(src) || src[open] != '(' {
		return false
	}
	endName := open
	if source {
		for endName > 0 && (src[endName-1] == ' ' || src[endName-1] == '\t') {
			endName--
		}
	}
	braced := source && endName == open && open > 0 && src[open-1] == '}'
	start := endName
	if braced {
		start--
	}
	for start > 0 && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.", rune(src[start-1])) {
		start--
	}
	dynamic := source && endName == open && !braced && start > 0 && src[start-1] == '$'
	if braced {
		if start < 2 || src[start-2:start] != "${" {
			return false
		}
		start -= 2
		dynamic = true
	} else if dynamic {
		start--
	}
	if start == endName || start > 0 && src[start-1] == '$' || calls[start].raw != "" {
		return false
	}
	name := src[start:endName]
	end := findCallEnd(src, open, source)
	if end < 0 {
		return false
	}
	call := mathCall{raw: src[start:end]}
	if dynamic {
		// Only a group taken verbatim from the source can become
		// executable arithmetic when the leading parameter is empty.
		if callEnd(src, open) != end {
			return false
		}
		call.missing = open - start
	} else if !syntax.ValidName(name) || endName != open {
		// In source, f (1) and 2(1) are two operands. Keep the
		// diagnostic until execution, including in skipped branches.
		if !source || !syntax.ValidName(name) && numericLiteral(name) == nil || strings.ContainsAny(call.raw, "${}") {
			return false
		}
		call.missing = open - start
	}
	if strings.ContainsAny(call.raw, "${}") {
		call.word = sourceCall(call.raw)
		if call.word == nil {
			return false
		}
	}
	if dynamic {
		if len(call.word.Parts) != 2 {
			return false
		}
		if _, ok := call.word.Parts[0].(*syntax.ParamExp); !ok {
			return false
		}
		if group, ok := call.word.Parts[1].(*syntax.Lit); !ok || group.Value != src[open:end] {
			return false
		}
	}
	calls[start] = call
	return true
}

func (calls mathCalls) apply(buf []byte) {
	for at, s := range calls {
		copy(buf[at:], strings.Repeat("_", len(s.raw)))
	}
}

// Only a complete arithmetic operand may consume a placeholder.
func (calls mathCalls) restore(node syntax.Node, src string) {
	if len(calls) == 0 {
		return
	}
	// An inner arithmetic expansion has its own diagnostic boundary.
	bound := func(left, right syntax.Pos) {
		for at, call := range calls {
			if call.missing != 0 && int(left.Offset()) < at && at < int(right.Offset()) {
				call.right = int(right.Offset())
				calls[at] = call
			}
		}
	}
	restore := func(expr syntax.ArithmExpr) {
		w, ok := expr.(*syntax.Word)
		if !ok || len(w.Parts) != 1 {
			return
		}
		at := int(w.Pos().Offset())
		if call := calls[at]; call.raw != "" && w.Lit() == strings.Repeat("_", len(call.raw)) {
			if call.missing != 0 {
				// Keep the exact rejected suffix for Zsh's ten-byte excerpt.
				// Retain a little extra text for adjacent parameter groups
				// whose names may shrink during expansion.
				open, right := at+call.missing, call.right
				if right < at+len(call.raw) || right > len(src) {
					return
				}
				lit := w.Parts[0].(*syntax.Lit)
				if call.word != nil {
					w.Parts = call.word.Parts
					lit.ValueEnd = syntax.NewPos(uint(open), lit.ValueEnd.Line(), lit.ValueEnd.Col()-uint(len(call.raw)-call.missing))
				} else {
					lit.Value = call.raw[:call.missing]
				}
				w.Parts = append(w.Parts, &syntax.Lit{Value: src[open:min(right, open+64)], ValuePos: lit.ValueEnd, ValueEnd: lit.ValueEnd})
			} else if call.word != nil {
				w.Parts = call.word.Parts
			} else {
				w.Parts[0].(*syntax.Lit).Value = call.raw
			}
			delete(calls, at)
		}
	}
	// A standalone let expression can be just a single word.
	if w, ok := node.(*syntax.Word); ok {
		restore(w)
		return
	}
	syntax.Walk(node, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.ArithmCmd:
			bound(x.Left, x.Right)
			restore(x.X)
		case *syntax.ArithmExp:
			bound(x.Left, x.Right)
			restore(x.X)
		case *syntax.ParenArithm:
			restore(x.X)
		case *syntax.BinaryArithm:
			restore(x.X)
			restore(x.Y)
		case *syntax.UnaryArithm:
			restore(x.X)
		case *syntax.CStyleLoop:
			restore(x.Init)
			restore(x.Cond)
			restore(x.Post)
		}
		return len(calls) > 0
	})
}

// Recognize calls in a bounded arithmetic argument after shell expansion.
// A failed match leaves the caller's original parser and diagnostics intact.
func parseCallExpression(s string, assignments bool) syntax.ArithmExpr {
	if len(s) > 4096 || !strings.Contains(s, "(") || strings.Trim(s, mathChars) != "" {
		return nil
	}
	calls := mathCalls{}
	if !calls.scan(s, 0, false) {
		return nil
	}
	buf := []byte(s)
	calls.apply(buf)
	expr, err := parseZshArithmetic(string(buf), assignments)
	if err != nil || expr == nil || int(expr.End().Offset()) != len(s) {
		return nil
	}
	calls.restore(expr, s)
	if len(calls) != 0 {
		return nil
	}
	return expr
}

// Data passed to numeric conversions can select a branch, but cannot
// perform an assignment, increment or subscript expansion.
func (m *machine) readOnlyCall(s string) (formatValue, bool, error) {
	expr := parseCallExpression(s, false)
	if expr == nil {
		return formatValue{}, false, nil
	}
	n, err := (numericEvaluator{machine: m}).formatNode(expr, 0)
	return n, true, err
}

// Parse a source call as a word to keep expansion before arithmetic
// short-circuiting. Only the original source reaches this parser. Require a
// complete simple command for a substitution inside the argument list.
func sourceCall(raw string) *syntax.Word {
	if len(raw) > 4096 {
		return nil
	}
	w, err := syntax.NewParser().Document(strings.NewReader(raw))
	if err != nil || len(w.Parts) < 2 {
		return nil
	}
	valid := true
	syntax.Walk(w, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.ParamExp:
			valid = valid && x.Index == nil && x.Exp == nil && x.Repl == nil && x.Slice == nil && !x.Excl && !x.Length && !x.Width && (syntax.ValidName(x.Param.Value) || decimalToken(x.Param.Value))
		case *syntax.CmdSubst:
			if len(x.Stmts) != 1 || len(x.Stmts[0].Redirs) != 0 || x.Stmts[0].Background || x.Stmts[0].Negated {
				valid = false
				return false
			}
			_, simple := x.Stmts[0].Cmd.(*syntax.CallExpr)
			valid = valid && simple
		case *syntax.ProcSubst:
			valid = false
		}
		return valid
	})
	if !valid {
		return nil
	}
	return w
}

// Arguments are expanded once, even for an unselected call. The resulting
// data never becomes arithmetic source. Only the name is needed to diagnose it.
func expandCallArgs(cfg *expand.Config, w *syntax.Word) (syntax.ArithmExpr, bool, error) {
	if len(w.Parts) < 2 {
		return nil, false, nil
	}
	first, ok := w.Parts[0].(*syntax.Lit)
	if !ok {
		return nil, false, nil
	}
	name, _, ok := strings.Cut(first.Value, "(")
	if !ok || !syntax.ValidName(name) {
		return nil, false, nil
	}
	last, ok := w.Parts[len(w.Parts)-1].(*syntax.Lit)
	if !ok || !strings.HasSuffix(last.Value, ")") {
		return nil, false, nil
	}
	for _, part := range w.Parts {
		switch x := part.(type) {
		case *syntax.ArithmExp:
			if _, err := arithmeticText(cfg, x.X); err != nil {
				return nil, true, err
			}
		case *syntax.ParamExp, *syntax.CmdSubst:
			if _, err := expand.Literal(cfg, &syntax.Word{Parts: []syntax.WordPart{x}}); err != nil {
				return nil, true, err
			}
		}
	}
	return mathLiteral(name + "()"), true, nil
}

type missingMathOperator string

func (tail missingMathOperator) Error() string {
	return fmt.Sprintf("bad math expression: operator expected at %c%s'", 96, mathErrorTail(string(tail)))
}

func rejectedGroup(w *syntax.Word) error {
	// Only synthetic literals have no source position. Their diagnostic
	// text never enters the arithmetic parser.
	if len(w.Parts) == 1 && !w.Pos().IsValid() {
		if msg := w.Lit(); strings.HasPrefix(msg, "bad math expression: ") {
			if msg == errConditionalTarget.Error() {
				return errConditionalTarget
			}
			if msg == errConditionalColon.Error() {
				return errConditionalColon
			}
			return fmt.Errorf("%s", msg)
		}
	}
	if missingOperand(w) {
		if tail := w.Lit(); tail != "" {
			return fmt.Errorf("bad math expression: operand expected at %c%s'", 96, mathErrorTail(tail))
		}
		return fmt.Errorf("bad math expression: operand expected at end of string")
	}
	if len(w.Parts) == 2 {
		left, a := w.Parts[0].(*syntax.Lit)
		tail, b := w.Parts[1].(*syntax.Lit)
		if a && b && left.ValueEnd == tail.ValuePos && tail.ValuePos == tail.ValueEnd && strings.HasPrefix(tail.Value, "(") {
			return missingMathOperator(tail.Value)
		}
	}
	return nil
}

type groupParameter struct {
	size  uint
	value string
}
type groupExcerpts struct {
	tails      []*syntax.Lit
	parameters map[uint]groupParameter
}

// Use the original source offsets to substitute later call names into
// earlier diagnostics. Never expand a parameter again to print an error.
func (e groupExcerpts) finish() {
	for _, tail := range e.tails {
		var b strings.Builder
		for i := uint(0); i < uint(len(tail.Value)) && b.Len() <= 10; {
			if p, ok := e.parameters[tail.Pos().Offset()+i]; ok {
				b.WriteString(p.value[:min(len(p.value), 11)])
				i += p.size
			} else {
				b.WriteByte(tail.Value[i])
				i++
			}
		}
		tail.Value = b.String()
	}
}

// A leading parameter selects the meaning of the source group. Its
// value is data only, even when it contains operators or shell syntax.
func (e *groupExcerpts) parameterGroup(cfg *expand.Config, w *syntax.Word) (syntax.ArithmExpr, bool, error) {
	if len(w.Parts) != 3 {
		return nil, false, nil
	}
	param, ok := w.Parts[0].(*syntax.ParamExp)
	group, g := w.Parts[1].(*syntax.Lit)
	tail, t := w.Parts[2].(*syntax.Lit)
	if !ok || !g || !t || tail.ValuePos != tail.ValueEnd || !strings.HasPrefix(tail.Value, "(") || callEnd(group.Value, 0) != len(group.Value) {
		return nil, false, nil
	}
	value, err := expand.Literal(cfg, &syntax.Word{Parts: w.Parts[:1]})
	if err != nil {
		return nil, true, err
	}
	if e.parameters != nil {
		size := param.End().Offset() - param.Pos().Offset()
		e.parameters[tail.Pos().Offset()-size] = groupParameter{size, value}
	}
	if strings.TrimSpace(value) == "" {
		expr, err := parseZshArithmetic(group.Value, true)
		return expr, true, err
	}
	if syntax.ValidName(value) {
		return mathLiteral(value + "()"), true, nil
	}
	if strings.Contains(tail.Value, "$") {
		if e.parameters == nil {
			e.parameters = make(map[uint]groupParameter)
		}
		copyTail := *tail
		tail = &copyTail
		e.tails = append(e.tails, tail)
	}
	left := &syntax.Lit{Value: value, ValueEnd: tail.ValuePos}
	return &syntax.Word{Parts: []syntax.WordPart{left, tail}}, true, nil
}
