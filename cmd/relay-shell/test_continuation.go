package main

import (
	"mvdan.cc/sh/v3/syntax"
	"strings"
)

// Zsh allows a line break after a test operator. The Bash parser
// allows it before the operator instead. Exchange only whitespace and
// the operator, keeping operand offsets and subsequent lines intact.
type testBreak struct {
	original syntax.ParseError
	invalid  error
	op       string
	lines    int
	end      int
}

func (b testBreak) apply(buf []byte) {
	start := int(b.original.Pos.Offset()) - 1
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
	if at < 1 || end > len(src) || src[at:end] != op || !strings.ContainsAny(src[at-1:at], " \t") || !strings.Contains(src[:at], "[[") {
		return testBreak{}, false
	}
	rest := strings.TrimLeft(src[end:], " \t")
	if rest != "" && rest[0] != '\n' {
		return testBreak{}, false
	}
	// The same parser error occurs on a dangling redirect. Verify a
	// test node at this exact offset before asking for any more input.
	buf := []byte(src[:end])
	for _, b := range prev {
		if b.end > len(buf) {
			return testBreak{}, false
		}
		b.apply(buf)
	}
	f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(string(buf)+" arg ]]"), "")
	found := false
	var binary *syntax.BinaryTest
	syntax.Walk(f, func(n syntax.Node) bool {
		pos, name := testOperator(n)
		if pos != nil && int(pos.Offset()) == at && name == op {
			found = true
			binary, _ = n.(*syntax.BinaryTest)
		}
		return !found
	})
	if !found {
		return testBreak{}, false
	}
	for {
		for end < len(src) && strings.ContainsAny(src[end:end+1], " \t\n") {
			end++
		}
		if end < len(src) {
			break
		}
		if in.next == nil || in.readLine() != nil {
			return testBreak{}, false
		}
		src = in.source.String()
	}
	br := testBreak{original: e, op: op, lines: strings.Count(src[at:end], "\n"), end: end}
	// A second terminator can otherwise make the parser accept the
	// first as the operand, and run commands following an invalid test.
	tail := src[end:]
	if strings.HasPrefix(tail, "]]") && (len(tail) == 2 || strings.ContainsAny(tail[2:3], " \t\n;&|()<>")) {
		pos := syntax.NewPos(uint(end), e.Pos.Line()+uint(br.lines), uint(end-strings.LastIndexByte(src[:end], '\n')))
		msg := "parse error near `]]'"
		if binary != nil && op != "<" && op != ">" {
			left, right := int(binary.X.Pos().Offset()), int(binary.X.End().Offset())
			if left < right && right <= at {
				msg = "parse error: condition expected: " + src[left:right]
			}
		}
		br.invalid = syntax.ParseError{Pos: pos, Text: missingComparisonPrefix + msg}
	}
	return br, true
}

// The probe isn't executable input. Require the same operator in the
// completed command and restore its source location for diagnostics.
func restoreBreaks(list []*syntax.Stmt, breaks []testBreak) error {
	byPos := map[int]testBreak{}
	for _, b := range breaks {
		byPos[int(b.original.Pos.Offset())+b.lines-1] = b
	}
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		pos, op := testOperator(n)
		if pos != nil {
			at := int(pos.Offset())
			if b, ok := byPos[at]; ok && b.op == op {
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
