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
	missing int // offset of a group without an operator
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
	start := endName
	for start > 0 && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.", rune(src[start-1])) {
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
	if !syntax.ValidName(name) || endName != open {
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
				// Each part is a literal, never a new expression to parse.
				open, right := at+call.missing, call.right
				if right < at+len(call.raw) || right > len(src) {
					return
				}
				lit := w.Parts[0].(*syntax.Lit)
				lit.Value = call.raw[:call.missing]
				w.Parts = append(w.Parts, &syntax.Lit{Value: src[open:min(right, open+11)], ValuePos: lit.ValueEnd, ValueEnd: lit.ValueEnd})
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
// short-circuiting. Accept simple parameters and nested numeric expansions
// only. In particular this recovery cannot introduce a command substitution.
func sourceCall(raw string) *syntax.Word {
	if len(raw) > 4096 || strings.Contains(strings.ReplaceAll(raw, "$((", ""), "$(") {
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
		case *syntax.CmdSubst, *syntax.ProcSubst:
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
		case *syntax.ParamExp:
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
	if len(w.Parts) == 2 {
		left, a := w.Parts[0].(*syntax.Lit)
		tail, b := w.Parts[1].(*syntax.Lit)
		if a && b && left.ValueEnd == tail.ValuePos && tail.ValuePos == tail.ValueEnd && strings.HasPrefix(tail.Value, "(") {
			return missingMathOperator(tail.Value)
		}
	}
	return nil
}
