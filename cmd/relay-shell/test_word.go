package main

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// A unary-looking token can instead stand alone or be the left
// operand of a comparison. Bash consumes the next word (even ]]) as
// its argument. Only disambiguate at confirmed test word positions.
var possibleTestWord = regexp.MustCompile(`-[a-zA-Z](?:[ \t\n]|[&|)<>])`)
var startsComparison = regexp.MustCompile(`^(?:==?|!=|=~|[<>]|-eq|-ne|-le|-lt|-ge|-gt|-nt|-ot|-ef)[ \t\n]+`)

func testWordFollows(tail string) bool {
	if strings.HasPrefix(tail, "&&") || strings.HasPrefix(tail, "||") || strings.HasPrefix(tail, ")") || testEnd(tail) {
		return true
	}
	if loc := startsComparison.FindStringIndex(tail); loc != nil {
		// With no third word, e.g. [[ -n = ]], '=' is the argument.
		arg := tail[loc[1]:]
		return !testEnd(arg) && !strings.HasPrefix(arg, "&&") && !strings.HasPrefix(arg, "||") && !strings.HasPrefix(arg, ")")
	}
	return false
}

func testEnd(s string) bool {
	return strings.HasPrefix(s, "]]") && (len(s) == 2 || strings.ContainsAny(s[2:3], " \t\n;&|()<>"))
}

func (in *commandInput) maskTestWords() {
	if in.disabled["[["] || !strings.Contains(in.rest, "-") {
		return
	}
	start := in.source.Len() + 1 - len(in.rest)
	if start < 0 {
		return
	}
	// Probe all candidates on this line together. Parsing a separate
	// prefix for every token is quadratic and can miss later conditions.
	var probe []byte
	incomplete := -1
	for i := 0; i < len(in.rest); {
		loc := possibleTestWord.FindStringIndex(in.rest[i:])
		if loc == nil {
			break
		}
		at := i + loc[0]
		i = at + 2
		if !testWordFollows(strings.TrimLeft(in.rest[i:], " \t\n")) {
			continue
		}
		if probe == nil {
			in.wordCost += start + len(in.rest)
			if in.wordCost > 8*in.source.Len()+4096 || !strings.Contains(in.source.String(), "[[") {
				return
			}
			probe = append([]byte(in.testPrefix(start)), in.rest...)
		}
		probe[start+at] = '_'
		// An incomplete comparison may leave no tree to inspect. Supply
		// an operand in the disposable probe only, before a comment or EOL.
		tail := strings.TrimLeft(in.rest[i:], " \t")
		if loc := startsComparison.FindStringIndex(tail); loc != nil {
			if strings.IndexByte(tail[:loc[1]], '\n') >= 0 || strings.HasPrefix(tail[loc[1]:], "#") {
				incomplete = start + at
			}
		}
	}
	if probe == nil {
		return
	}
	// Prefer the entire probe. An apparent unfinished comparison can
	// occur inside quoted data before a real condition on the same line.
	f, parseErr := syntax.NewParser(syntax.RecoverErrors(64)).Parse(bytes.NewReader(probe), "")
	var line []byte
	mask := func(lit *syntax.Lit) {
		at := int(lit.Pos().Offset()) - start
		if at < 0 || at+2 > len(in.rest) || start+at+2 > len(probe) || in.rest[at] != '-' || probe[start+at] != '_' || lit.Value != string(probe[start+at:start+at+2]) {
			return
		}
		if line == nil {
			line = []byte(in.rest)
		}
		if in.testWords == nil {
			in.testWords = map[int]string{}
		}
		in.testWords[start+at] = in.rest[at : at+2]
		line[at] = '_'
	}
	visitTestTerms(f.Stmts, true, mask)
	// A trailing logical operator can discard the entire test tree.
	// Close the prefix in the disposable probe so a preceding -n or
	// similar word still reaches the real parser as a complete term.
	if e, ok := parseErr.(syntax.ParseError); ok && (e.Text == "&& must be followed by an expression" || e.Text == "|| must be followed by an expression") && int(e.Pos.Offset()) < len(probe) {
		prefix, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(string(probe[:e.Pos.Offset()])+" ]]"), "")
		visitTestTerms(prefix.Stmts, true, mask)
	}
	if parseErr != nil && incomplete >= 0 {
		// Complete only the prefix on a failed parse, retaining any
		// later terms already identified by the full probe.
		probe = append(probe[:incomplete+2], " = arg ]]"...)
		prefix, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(bytes.NewReader(probe), "")
		visitTestTerms(prefix.Stmts, true, mask)
	}
	if line != nil {
		in.rest = string(line)
	}
}

// Only bare terms and comparison subjects can be ambiguous. Leave
// unary arguments, comparison right operands and quoted data intact.
func visitTestTerms(list []*syntax.Stmt, subjects bool, visit func(*syntax.Lit)) {
	visitTestWords(list, subjects, func(w *syntax.Word) {
		if len(w.Parts) == 1 {
			if lit, ok := w.Parts[0].(*syntax.Lit); ok {
				visit(lit)
			}
		}
	})
}

func visitTestWords(list []*syntax.Stmt, subjects bool, visit func(*syntax.Word)) {
	term := func(expr syntax.TestExpr) {
		if w, ok := expr.(*syntax.Word); ok {
			visit(w)
		}
	}
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.TestClause:
			term(x.X)
		case *syntax.ParenTest:
			term(x.X)
		case *syntax.UnaryTest:
			if x.Op == syntax.TsNot {
				term(x.X)
			}
		case *syntax.BinaryTest:
			if x.Op == syntax.AndTest || x.Op == syntax.OrTest {
				term(x.X)
				term(x.Y)
			} else if subjects {
				term(x.X)
			}
		}
		return true
	})
}

// Only restore exact words at the same positions in the final tree.
func (in *commandInput) restoreTestWords(list []*syntax.Stmt) error {
	visitTestTerms(list, true, func(lit *syntax.Lit) {
		at := int(lit.Pos().Offset())
		if word := in.testWords[at]; word != "" && lit.Value == "_"+word[1:] {
			lit.Value = word
			delete(in.testWords, at)
		}
	})
	for _, word := range in.testWords {
		return fmt.Errorf("invalid conditional operand: %s", word)
	}
	return nil
}

// A standalone dash is a syntax error even in a short-circuited
// branch. As a comparison operand, unary argument or quoted word it
// remains data. Zsh reports the line of the following token.
func bareTestDash(src string, list []*syntax.Stmt) error {
	var err error
	visitTestTerms(list, false, func(lit *syntax.Lit) {
		if err != nil || lit.Value != "-" {
			return
		}
		at := int(lit.Pos().Offset())
		if at >= len(src) || src[at] != '-' {
			return
		}
		end := skipListSpace(src, at+1)
		for strings.HasPrefix(src[end:], "\\\n") {
			end = skipListSpace(src, end+2)
		}
		pos := syntax.NewPos(uint(end), 1+uint(strings.Count(src[:end], "\n")), uint(end-strings.LastIndexByte(src[:end], '\n')))
		err = syntax.ParseError{Pos: pos, Text: missingComparisonPrefix + "condition expected: -"}
	})
	return err
}

// Zsh resolves user-defined conditions at execution time. A prefix
// condition takes arguments up to the next logical operator. An infix
// condition takes exactly two operands. Neither expands its arguments
// when the operator is unknown.
type unknownTest struct {
	original       syntax.ParseError
	op, width, end int
}

type unknownTests map[int]unknownTest

var conditionName = regexp.MustCompile(`^-[a-zA-Z0-9_]+$`)

// Let the word parser request physical lines only while it is scanning
// an unfinished condition. Keep its input verbatim, including comments.
type testWordReader struct {
	in   *commandInput
	rest string
}

func (r *testWordReader) Read(p []byte) (int, error) {
	if r.rest == "" {
		if r.in.next == nil {
			return 0, io.EOF
		}
		n := r.in.source.Len()
		if err := r.in.readLine(); err != nil {
			return 0, err
		}
		r.rest = r.in.source.String()[n+1:] + "\n"
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

// A continued line can lead directly to a delimiter or a comment.
func conditionTail(src string, end int) string {
	for {
		end = skipListSpace(src, end)
		if !strings.HasPrefix(src[end:], "\\\n") {
			return src[end:]
		}
		end += 2
	}
}

func conditionBoundary(tail string) bool {
	return testEnd(tail) || strings.HasPrefix(tail, ")") || strings.HasPrefix(tail, "&&") || strings.HasPrefix(tail, "||")
}

func conditionPos(src string, at int) syntax.Pos {
	return syntax.NewPos(uint(at), uint(1+strings.Count(src[:at], "\n")), uint(at-strings.LastIndexByte(src[:at], '\n')))
}

func conditionNear(src string, at int, token string) error {
	return syntax.ParseError{Pos: conditionPos(src, at), Text: missingComparisonPrefix + nearToken(token)}
}

// A parenthesized pattern is one argument after a prefix condition's
// first operand, or on the right of an infix condition. Let Words handle
// quoted delimiters and substitutions. Only consume unquoted parentheses
// and pattern alternatives between complete words.
func conditionGroup(in *commandInput, start int) (int, error) {
	depth := 1
	for at := start + 1; ; {
		src := in.source.String()
		tail := conditionTail(src, at)
		at = len(src) - len(tail)
		if tail == "" {
			if in.next == nil || in.readLine() != nil {
				return 0, conditionNear(src, len(src), src[start:])
			}
			continue
		}
		switch tail[0] {
		case '(':
			depth++
			at++
		case ')':
			depth--
			at++
			if depth == 0 {
				if at == start+2 {
					return 0, nil
				}
				return at, nil
			}
		case '&':
			// A pipe is a pattern alternative, but && ends the
			// operand even before a closing parenthesis.
			if strings.HasPrefix(tail, "&&") {
				return at, nil
			}
			return 0, conditionNear(src, at, "&")
		case ';', '<', '>':
			return 0, conditionNear(src, at, diagnosticWord(tail))
		case '|':
			at++
		default:
			base := at
			r := &testWordReader{in, tail + "\n"}
			syntax.NewParser().Words(r, func(w *syntax.Word) bool {
				at = base + int(w.End().Offset())
				return true
			})
			if at <= base || at > in.source.Len() {
				return 0, nil
			}
		}
	}
}

func scanConditionWords(in *commandInput, from int, visit func(int, *syntax.Word, map[int]string) (bool, error)) error {
	// Words rejects a bare ]] in command position even in a nested
	// substitution. Replay only those tokens as same-width literals
	// and inspect the resulting word before deferring the condition.
	var closers map[int]string
	end := from
	for {
		src := in.source.String()
		input := src[from:]
		if len(closers) > 0 {
			buf := []byte(input)
			for i := range closers {
				if i >= from {
					copy(buf[i-from:], "__")
				}
			}
			input = string(buf)
		}
		r := &testWordReader{in, input + "\n"}
		var invalid error
		err := syntax.NewParser().Words(r, func(w *syntax.Word) bool {
			var more bool
			more, invalid = visit(from, w, closers)
			if more {
				end = from + int(w.End().Offset())
			}
			return more
		})

		if invalid != nil {
			return invalid
		}
		pe, ok := err.(syntax.ParseError)
		if !ok || pe.Text != rejectedTestCloser {
			return nil
		}
		at := from + int(pe.Pos.Offset())
		src = in.source.String()
		if at+2 > len(src) || src[at:at+2] != "]]" || closers[at] != "" {
			return nil
		}
		if closers == nil {
			closers = make(map[int]string)
		}
		closers[at] = "]]"
		if end > from {
			from = end
		}
	}
}

func (m unknownTests) mask(in *commandInput, e syntax.ParseError) (bool, error) {
	src := in.source.String()
	prefix := in.testPrefix(len(src))
	at := int(e.Pos.Offset())
	if !strings.Contains(prefix[:at], "[[") || !strings.Contains(src, "-") {
		return false, nil
	}
	term := previousTestTerm(prefix, at)
	switch term.(type) {
	case *syntax.Word, *syntax.UnaryTest:
	default:
		return false, nil
	}
	start := int(term.Pos().Offset())
	if start >= at || (src[start] != '-' && src[at] != '-') || m[start].end != 0 || src[start:at] != prefix[start:at] {
		return false, nil
	}
	// Use the word parser to keep quotes and substitutions intact.
	// Accept only whole words ending at a real test delimiter.
	var first, second string
	var mid, count, end int
	scan := func(from int) error {
		return scanConditionWords(in, from, func(base int, w *syntax.Word, closers map[int]string) (bool, error) {
			src = in.source.String()
			pos, stop := base+int(w.Pos().Offset()), base+int(w.End().Offset())
			if pos >= stop || stop > len(src) || (count == 0 && pos != start) || testEnd(src[pos:]) {
				return false, nil
			}
			if len(closers) > 0 {
				lhs := ""
				if count == 2 && !conditionName.MatchString(first) {
					lhs = first
				}
				if invalid := substitutionCloserError(src, w, base, closers, true, lhs); invalid != nil {
					return false, invalid
				}
			}
			switch count {
			case 0:
				first = src[pos:stop]
			case 1:
				second = src[pos:stop]
				mid = pos
			}
			if count == 0 || pos > end {
				count++
			}
			end = stop
			return !conditionBoundary(conditionTail(src, stop)), nil
		})
	}
	if invalid := scan(start); invalid != nil {
		return false, invalid
	}
	// A delimiter on the next line may have arrived after the
	// last word callback, including when Words stops on an operator.
	src = in.source.String()
	prefixOp := conditionName.MatchString(first)
	infixOp := len(second) > 2 && conditionName.MatchString(second)
	if tail := conditionTail(src, end); (prefixOp || infixOp) && strings.HasPrefix(tail, "(") {
		open := len(src) - len(tail)
		if open == end || (src[open-1] != ' ' && src[open-1] != '\t' && src[open-1] != '\n') {
			return false, nil
		}
		if (prefixOp || count > 2) && strings.HasPrefix(tail, "()") {
			return false, conditionNear(src, open, "()")
		}
		if count < 2 || count > 2 && !prefixOp {
			return false, conditionNear(src, open, "(")
		}
		count++
		// Adjacent pattern groups are part of the same word. A
		// space before another group instead starts an invalid token.
		for {
			var invalid error
			end, invalid = conditionGroup(in, open)
			if invalid != nil || end == 0 {
				return false, invalid
			}
			src = in.source.String()
			if !conditionBoundary(conditionTail(src, end)) {
				if invalid := scan(end); invalid != nil {
					return false, invalid
				}
				src = in.source.String()
			}
			tail = conditionTail(src, end)
			if !strings.HasPrefix(tail, "(") {
				break
			}
			open = len(src) - len(tail)
			if open != end {
				return false, conditionNear(src, open, "(")
			}
		}
	}
	if !conditionBoundary(conditionTail(src, end)) {
		return false, nil
	}
	if count < 2 || end <= at || in.testPrefix(end)[start:] != src[start:end] {
		return false, nil
	}
	// A user-defined infix operator takes exactly two operands.
	// Report extra arguments at the delimiter after reading complete
	// words, including any substitutions that span physical lines.
	if count > 3 && !prefixOp && infixOp && testEnd(conditionTail(src, end)) {
		closeAt := len(src) - len(conditionTail(src, end))
		pos := conditionPos(src, closeAt)
		return false, syntax.ParseError{Pos: pos, Text: missingComparisonPrefix + "condition expected: " + first}
	}
	op, name := start, first
	if count == 3 && infixOp {
		op, name = mid, second
	} else if !conditionName.MatchString(first) || (count >= 3 && len(second) <= 2 && strings.HasPrefix(second, "-")) {
		return false, nil
	}
	m[start] = unknownTest{e, op, len(name), end}
	return true, nil
}

func (m unknownTests) apply(buf []byte) {
	for start, t := range m {
		// A single quoted word preserves line numbers and byte offsets.
		buf[start], buf[t.end-1] = '\'', '\''
		for i := start + 1; i < t.end-1; i++ {
			if buf[i] != '\n' {
				buf[i] = '_'
			}
		}
	}
}

// Require a standalone word at the exact span in the final tree. Split
// the verbatim spelling into prefix, operator and suffix literals so a
// printed function retains its source and no operand is executable.
func (m unknownTests) restore(list []*syntax.Stmt, src string) error {
	visitTestWords(list, false, func(w *syntax.Word) {
		start := int(w.Pos().Offset())
		t, ok := m[start]
		if !ok || int(w.End().Offset()) != t.end || len(w.Parts) != 1 {
			return
		}
		if _, ok := w.Parts[0].(*syntax.SglQuoted); !ok {
			return
		}
		pos := func(i int) syntax.Pos {
			span := src[start:i]
			col := int(w.Pos().Col()) + len(span)
			if j := strings.LastIndexByte(span, '\n'); j >= 0 {
				col = len(span) - j
			}
			return syntax.NewPos(uint(i), w.Pos().Line()+uint(strings.Count(span, "\n")), uint(col))
		}
		lit := func(i, j int) *syntax.Lit { return &syntax.Lit{ValuePos: pos(i), ValueEnd: pos(j), Value: src[i:j]} }
		w.Parts = []syntax.WordPart{lit(start, t.op), lit(t.op, t.op+t.width), lit(t.op+t.width, t.end)}
		delete(m, start)
	})
	for _, t := range m {
		return t.original
	}
	return nil
}

func deferredTestOperator(w *syntax.Word) string {
	if len(w.Parts) == 3 {
		prefix, p := w.Parts[0].(*syntax.Lit)
		op, o := w.Parts[1].(*syntax.Lit)
		_, s := w.Parts[2].(*syntax.Lit)
		if p && o && s && (prefix.Value == "" || strings.HasSuffix(prefix.Value, " ") || strings.HasSuffix(prefix.Value, "\t") || strings.HasSuffix(prefix.Value, "\n")) && conditionName.MatchString(op.Value) {
			return op.Value
		}
	}
	return ""
}

const rejectedTestCloser = `"]]" can only be used to close a test`
const substitutionCloser = "test closer in substitution: "

func testSubstitutionCloser(src string, list []*syntax.Stmt, groups map[int]string) error {
	return substitutionCloserError(src, &syntax.File{Stmts: list}, 0, groups, false, "")
}

// Only the first token of a substitution directly inside a test
// inherits the test terminator. Check before executing any statements.
func substitutionCloserError(src string, root syntax.Node, base int, groups map[int]string, inTest bool, lhs string) error {
	var stack []syntax.Node
	var issue error
	syntax.Walk(root, func(n syntax.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if issue != nil {
			return false
		}
		stack = append(stack, n)
		sub, ok := n.(*syntax.CmdSubst)
		if !ok || sub.Backquotes {
			return true
		}
		left := base + int(sub.Left.Offset())
		if left >= len(src) || !strings.HasPrefix(src[left:], "$(") {
			return true
		}
		at := len(src) - len(strings.TrimLeft(src[left+2:], " \t"))
		if groups[at] != "]]" {
			return true
		}
		context := ""
		start := left
		inside := inTest
		operand := lhs
	parents:
		for i := len(stack) - 2; i >= 0; i-- {
			switch x := stack[i].(type) {
			case *syntax.CmdSubst:
				return true
			case *syntax.TestClause:
				inside = true
				break parents
			case *syntax.Word:
				start = base + int(x.Pos().Offset())
			case *syntax.DblQuoted:
				context = `unmatched "`
			case *syntax.ParamExp:
				context = "closing brace expected"
			case *syntax.BinaryTest:
				if x.Op != syntax.AndTest && x.Op != syntax.OrTest && x.Y.Pos().Offset() <= sub.Left.Offset() {
					operand = src[base+int(x.X.Pos().Offset()) : base+int(x.X.End().Offset())]
				}
			}
		}
		if inside {
			if context == "" {
				if operand != "" {
					context = "parse error: condition expected: " + operand
				} else {
					context = nearToken(src[start:])
				}
			}
			pos := conditionPos(src, at)
			issue = syntax.ParseError{Pos: pos, Text: substitutionCloser + context}
		}
		return true
	})
	return issue
}
