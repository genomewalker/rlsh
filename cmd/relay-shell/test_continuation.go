package main

import (
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Zsh allows a line break after a test operator. The Bash parser
// allows it before the operator instead. Exchange only whitespace and
// the operator, keeping operand offsets and subsequent lines intact.
type testBreak struct {
	word     bool
	original syntax.ParseError
	invalid  error
	op       string
	lines    int
	end      int
}

func (b testBreak) apply(buf []byte) {
	start := int(b.original.Pos.Offset()) - 1
	if b.word {
		for i := start + 1 + len(b.op); i < b.end; i++ {
			if buf[i] != '\n' {
				buf[i] = ' '
			}
		}
		return
	}
	copy(buf[start:b.end], strings.Repeat("\n", b.lines)+b.op+strings.Repeat(" ", b.end-start-b.lines-len(b.op)))
}

func testOperator(n syntax.Node) (*syntax.Pos, string) {
	switch x := n.(type) {
	case *syntax.BinaryTest:
		return &x.OpPos, x.Op.String()
	case *syntax.UnaryTest:
		return &x.OpPos, x.Op.String()
	}
	return nil, ""
}

func (in *commandInput) testContinuation(e syntax.ParseError, prev []testBreak) (testBreak, bool) {
	src := in.source.String()
	op := strings.TrimSuffix(e.Text, " must be followed by a word")
	at := int(e.Pos.Offset())
	end := at + len(op)
	// The parser reports the -a file test by its canonical name.
	if op == "-e" && end <= len(src) && src[at:end] == "-a" {
		op = "-a"
	}
	if at < 1 || end > len(src) || src[at:end] != op || !strings.ContainsAny(src[at-1:at], " \t") || !strings.Contains(src[:at], "[[") {
		return testBreak{}, false
	}
	// A later pattern repair may revisit an operator already moved.
	// Never consume another operand or overlap an earlier repair.
	if len(prev) > 0 && prev[len(prev)-1].end > at {
		return testBreak{}, false
	}
	rest := strings.TrimLeft(src[end:], " \t")
	if strings.HasPrefix(rest, "(") {
		binary, found := probeTestOperator(in.testPrefix(end), at, op)
		if found {
			if invalid := testGroupOperand(binary, op, src, len(src)-len(rest)); invalid != nil {
				return testBreak{invalid: invalid}, true
			}
		}
		return testBreak{}, false
	}
	if rest != "" && rest[0] != '\n' && rest[0] != '#' && rest != "\\" && !strings.HasPrefix(rest, "\\\n") {
		return testBreak{}, false
	}
	// The same parser error occurs on a dangling redirect. Verify a
	// test node at this exact offset before asking for any more input.
	binary, found := probeTestOperator(in.testPrefix(end), at, op)
	if !found {
		return testBreak{}, false
	}
	// Removing a backslash-newline must not join an operand to =~.
	// In that case the joined word is not a test operator at all.
	joined := op == "=~"
scan:
	for {
		for end < len(src) && strings.ContainsAny(src[end:end+1], " \t\n") {
			joined = false
			end++
		}
		// At a word boundary an unquoted # starts a comment, even
		// if the comment itself contains a test terminator. Keep
		// the original source for diagnostics and replay only the gap.
		if end < len(src) {
			switch {
			case src[end] == '\\' && end+1 == len(src):
				// Wait for the physical newline before skipping the pair.
			case strings.HasPrefix(src[end:], "\\\n"):
				end += 2
				continue
			case joined:
				pos := syntax.NewPos(uint(end), e.Pos.Line()+uint(strings.Count(src[at:end], "\n")), 1)
				msg := missingOperandMessage(binary, op, src, at, "parse error near `]]'")
				return testBreak{invalid: syntax.ParseError{Pos: pos, Text: missingComparisonPrefix + msg}}, true
			case src[end] == '#':
				if i := strings.IndexByte(src[end:], '\n'); i >= 0 {
					end += i + 1
					continue
				}
				end = len(src)
			default:
				break scan
			}
		}
		err := io.EOF
		if in.next != nil {
			err = in.readLine()
		}
		if err != nil {
			if err != io.EOF {
				return testBreak{invalid: err}, true
			}
			// A bare unary or ordering operator at EOF uses the
			// ordinary trailing-token diagnostic.
			if (binary == nil || op == "<" || op == ">") && strings.TrimLeft(src[at+len(op):], " \t") == "" {
				return testBreak{}, false
			}
			msg := missingOperandMessage(binary, op, src, at, "parse error near `\\n'")
			return testBreak{invalid: syntax.ParseError{Pos: e.Pos, Text: missingOperandEOFPref + msg}}, true
		}
		src = in.source.String()
	}
	br := testBreak{original: e, op: op, lines: strings.Count(src[at:end], "\n"), end: end}
	// A second terminator can otherwise make the parser accept the
	// first as the operand, and run commands following an invalid test.
	tail := src[end:]
	if binary == nil && strings.HasPrefix(op, "-") && testWordFollows(tail) {
		br.word = true
		return br, true
	}
	if invalid := testGroupOperand(binary, op, src, end); invalid != nil {
		br.invalid = invalid
	} else if testEnd(tail) {
		pos := syntax.NewPos(uint(end), e.Pos.Line()+uint(br.lines), uint(end-strings.LastIndexByte(src[:end], '\n')))
		msg := missingOperandMessage(binary, op, src, at, "parse error near `]]'")
		br.invalid = syntax.ParseError{Pos: pos, Text: missingComparisonPrefix + msg}
	}
	return br, true
}

// The probe isn't executable input. Require the same operator in the
// completed command and restore its source location for diagnostics.
func restoreBreaks(list []*syntax.Stmt, breaks []testBreak) error {
	byPos := map[int]testBreak{}
	for _, b := range breaks {
		if b.word {
			continue
		}
		byPos[int(b.original.Pos.Offset())+b.lines-1] = b
	}
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		pos, op := testOperator(n)
		if pos != nil {
			at := int(pos.Offset())
			if b, ok := byPos[at]; ok && (b.op == op || b.op == "-a" && op == "-e") {
				*pos = b.original.Pos
				delete(byPos, at)
			}
		}
		return true
	})
	for _, b := range byPos {
		return b.original
	}
	return nil
}

// Use a neutral operand to identify the operator even if its actual
// operand hasn't been read. A unary operator has no binary node.
func probeTestOperator(prefix string, at int, op string) (binary *syntax.BinaryTest, found bool) {
	f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(prefix+" arg ]]"), "")
	syntax.Walk(f, func(n syntax.Node) bool {
		pos, name := testOperator(n)
		if group, ok := n.(*syntax.ParenTest); ok {
			pos, name = &group.Lparen, "("
		}
		if pos != nil && int(pos.Offset()) == at && (name == op || op == "-a" && name == "-e") {
			found = true
			binary, _ = n.(*syntax.BinaryTest)
		}
		return !found
	})
	return binary, found
}

// New lines can follow a replay of earlier syntax repairs. The raw
// source alone no longer describes the prefix that the parser accepted.
func (in *commandInput) testPrefix(end int) string {
	if len(in.testWords) > 0 {
		buf := []byte(in.source.String()[:end])
		copy(buf, in.replayed)
		for at := range in.testWords {
			if at < end {
				buf[at] = '_'
			}
		}
		return string(buf)
	}
	if end <= len(in.replayed) {
		return in.replayed[:end]
	}
	return in.replayed + in.source.String()[len(in.replayed):end]
}

// The Bash parser treats # after =~ as a regex and can execute a
// substitution or a fallback command inside the comment. Hide it before
// parsing, but only at a confirmed regex operator. Preserve byte offsets.
func (in *commandInput) maskRegexComments() {
	if in.disabled["[["] || !strings.Contains(in.rest, "=~") || !strings.ContainsAny(in.rest, "#\\") {
		return
	}
	start := in.source.Len() + 1 - len(in.rest)
	if start < 0 {
		return
	}
	for i := 0; i < len(in.rest); {
		j := strings.Index(in.rest[i:], "=~")
		if j < 0 {
			break
		}
		at := i + j
		i = at + 2
		for i < len(in.rest) && (in.rest[i] == ' ' || in.rest[i] == '\t') {
			i++
		}
		if !regexGap(in.rest, at+2, i) {
			continue
		}
		// Limit prefix parses on repeated literal text. The completed
		// tree is checked below even after this budget is exhausted.
		in.regexCost += start + at + 2
		if in.regexCost > 8*in.source.Len()+4096 || !strings.Contains(in.source.String(), "[[") {
			return
		}
		prefix := in.testPrefix(start) + in.rest[:at+2]
		if _, ok := probeTestOperator(prefix, start+at, "=~"); !ok {
			continue
		}
		n := strings.IndexByte(in.rest[i:], '\n')
		if n < 0 {
			n = len(in.rest) - i
		}
		in.rest = in.rest[:i] + strings.Repeat(" ", n) + in.rest[i+n:]
		i += n
	}
}

func regexGap(src string, end, i int) bool {
	return i < len(src) && (i > end && src[i] == '#' || strings.HasPrefix(src[i:], "\\\n"))
}

// A failed or skipped prefix probe must never expose comment text to
// evaluation. Retry via the normal continuation path at the AST operator.
func (in *commandInput) unmaskedRegexComment(list []*syntax.Stmt) error {
	src := in.testPrefix(in.source.Len())
	var err error
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		if b, ok := n.(*syntax.BinaryTest); ok && b.Op == syntax.TsReMatch {
			end := int(b.OpPos.Offset()) + 2
			i := end
			for i < len(src) && (src[i] == ' ' || src[i] == '\t') {
				i++
			}
			if regexGap(src, end, i) {
				err = syntax.ParseError{Pos: b.OpPos, Text: "=~ must be followed by a word"}
			}
		}
		return err == nil
	})
	return err
}

const missingOperandEOFPref = "rlsh-missing-test-operand-eof: "

func missingOperandMessage(binary *syntax.BinaryTest, op, src string, at int, msg string) string {
	if binary != nil && op != "<" && op != ">" {
		left, right := int(binary.X.Pos().Offset()), int(binary.X.End().Offset())
		if left < right && right <= at {
			msg = "parse error: condition expected: " + src[left:right]
		}
	}
	return msg
}

// Zsh recognizes () as a single token, even before a suffix. Only
// nonempty groups can begin a pattern, regex, numeric or file operand.
// Ordering and unary tests require an ordinary word instead.
func testGroupOperand(binary *syntax.BinaryTest, op, src string, at int) error {
	if at >= len(src) || src[at] != '(' || op == "!" {
		return nil
	}
	token := "("
	if strings.HasPrefix(src[at:], "()") {
		token = "()"
	} else if binary != nil && op != "<" && op != ">" {
		return nil
	}
	pos := syntax.NewPos(uint(at), uint(1+strings.Count(src[:at], "\n")), uint(at-strings.LastIndexByte(src[:at], '\n')))
	msg := missingOperandMessage(binary, op, src, at, nearToken(token))
	return syntax.ParseError{Pos: pos, Text: missingComparisonPrefix + msg}
}
