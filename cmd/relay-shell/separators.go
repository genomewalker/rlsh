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
		return after(at + len(op))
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
			return after(i + len(word))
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
