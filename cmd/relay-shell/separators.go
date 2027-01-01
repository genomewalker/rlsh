package main

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Zsh skips empty commands, including between a pipeline operator and
// its operand. Locate only list positions confirmed by the parser.
// Never split a case terminator or change offsets in the original text.
func emptySeparator(src string, e syntax.ParseError) int {
	at := int(e.Pos.Offset())
	after := func(end int) int {
		if end > len(src) {
			return -1
		}
		pos := len(src) - len(strings.TrimLeft(src[end:], " \t"))
		if pos >= len(src) || src[pos] != ';' || pos+1 < len(src) && strings.ContainsRune(";&|", rune(src[pos+1])) {
			return -1
		}
		return pos
	}
	switch e.Text {
	case "; can only immediately follow a statement":
		return after(at)
	case "| must be followed by a statement", "&& must be followed by a statement", "|| must be followed by a statement", "|& must be followed by a statement":
		op, _, _ := strings.Cut(e.Text, " ")
		return after(skipListSpace(src, at+len(op)))
	case `"if <cond>" must be followed by "then"`, `"elif <cond>" must be followed by "then"`, `"while <cond>" must be followed by "do"`, `"until <cond>" must be followed by "do"`:
		word, _, _ := strings.Cut(e.Text[1:], " ")
		return after(at + len(word))
	case `if statement must end with "fi"`, `for statement must end with "done"`, `while statement must end with "done"`, `until statement must end with "done"`:
		// Bash consumes a leading semicolon as the entire body. Its
		// diagnostic points at the opening keyword. Recover the actual
		// then/else/do token and reparse, never execute a recovered tree.
		if !strings.Contains(src[at:], ";") {
			return -1
		}
		f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(src), "")
		body := func(pos syntax.Pos, word string) int {
			i := int(pos.Offset())
			if !pos.IsValid() || i >= len(src) || !strings.HasPrefix(src[i:], word) {
				return -1
			}
			sep := after(i + len(word))
			if sep >= 0 {
				// Preserve the last separator in an otherwise empty branch.
				tail := src[skipListSpace(src, sep+1):]
				for _, end := range []string{"fi", "else", "elif", "done"} {
					if strings.HasPrefix(tail, end) && (len(tail) == len(end) || strings.ContainsRune(" \t\n;&|)", rune(tail[len(end)]))) {
						return -1
					}
				}
			}
			return sep
		}
		found := -1
		for _, st := range f.Stmts {
			syntax.Walk(st, func(n syntax.Node) bool {
				if found >= 0 || n == nil {
					return false
				}
				switch x := n.(type) {
				case *syntax.IfClause:
					if int(x.Position.Offset()) == at {
						for b := x; b != nil && found < 0; b = b.Else {
							if b.ThenPos.IsValid() {
								found = body(b.ThenPos, "then")
							} else if b != x {
								found = body(b.Position, "else")
							}
						}
					}
				case *syntax.ForClause:
					if int(x.ForPos.Offset()) == at {
						found = body(x.DoPos, "do")
					}
				case *syntax.WhileClause:
					if int(x.WhilePos.Offset()) == at {
						found = body(x.DoPos, "do")
					}
				}
				return found < 0
			})
		}
		return found
	}
	return -1
}

// Only called where a command can begin. A comment hides all operators
// through the next newline, including any apparent separators.
func skipListSpace(src string, i int) int {
	for i < len(src) {
		switch src[i] {
		case ' ', '\t', '\n':
			i++
		case '#':
			n := strings.IndexByte(src[i:], '\n')
			if n < 0 {
				return len(src)
			}
			i += n + 1
		default:
			return i
		}
	}
	return i
}

// A final && or || leaves the last command's status intact in Zsh.
// Wait until the parser has requested continuation lines. Never drop a
// real right operand, even when empty commands or comments precede it.
func logicalTail(src string, e syntax.ParseError) int {
	at := int(e.Pos.Offset())
	isLogical := func(pe syntax.ParseError) bool {
		return pe.Text == "&& must be followed by a statement" || pe.Text == "|| must be followed by a statement"
	}
	if !isLogical(e) {
		switch e.Text {
		case `"}" can only be used to close a block`, `"then" can only be used in an if`, `"fi" can only be used to end an if`, `"done" can only be used to end a loop`:
			// Bash reports the closing keyword, not the operator. Require
			// a matching parser error on the prefix to exclude quoted text.
			if !strings.Contains(src[:at], "&&") && !strings.Contains(src[:at], "||") {
				return -1
			}
			_, err := syntax.NewParser().Parse(strings.NewReader(src[:at]), "")
			pe, ok := err.(syntax.ParseError)
			if !ok || !isLogical(pe) || skipListSpace(src, int(pe.Pos.Offset())+2) != at {
				return -1
			}
			at = int(pe.Pos.Offset())
		default:
			return -1
		}
	} else {
		next := skipListSpace(src, at+2)
		if next == len(src) {
			// An unfinished group still needs its closing token. Keep
			// the original operator for its diagnostic.
			if _, err := syntax.NewParser().Parse(strings.NewReader(src[:at]), ""); err != nil {
				return -1
			}
			return at
		}
		if src[next] != ')' && !strings.HasPrefix(src[next:], ";;") {
			return -1
		}
	}
	// Without an open compound command a stray closer on a later
	// line must still fail before the interactive parser runs the prefix.
	if _, err := syntax.NewParser().Parse(strings.NewReader(src[:at]), ""); !syntax.IsIncomplete(err) {
		return -1
	}
	return at
}
