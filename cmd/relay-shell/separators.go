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
					if listKeyword(tail, end) {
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
		case `"}" can only be used to close a block`, `"then" can only be used in an if`,
			`"else" can only be used in an if`, `"elif" can only be used in an if`, `"fi" can only be used to end an if`,
			`"do" can only be used in a loop`, `"done" can only be used to end a loop`, `"esac" can only be used to end a case`:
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

// After a redirect or assignment Bash can consume a branch keyword
// as the command name. Locate the first such word, then reparse the
// complete input with a separator. Never execute the recovered tree.
func branchSeparator(src string, stmts []*syntax.Stmt, err error, disabled map[string]bool) int {
	if err != nil {
		e, ok := err.(syntax.ParseError)
		if !ok {
			return -1
		}
		prefix := src
		switch e.Text {
		case `"then" can only be used in an if`, `"fi" can only be used to end an if`, `"else" can only be used in an if`:
			// A swallowed elif can make its then an unexpected token.
			if at := int(e.Pos.Offset()); at < len(src) {
				prefix = src[:at]
			}
		case `if statement must end with "fi"`:
		default:
			return -1
		}
		f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(prefix), "")
		stmts = f.Stmts
	}
	sep := -1
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			if sep >= 0 {
				return false
			}
			x, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			c, ok := x.Cmd.(*syntax.CallExpr)
			if !ok || len(c.Args) == 0 {
				return true
			}
			word := c.Args[0].Lit()
			if word != "else" && word != "elif" && word != "fi" || disabled[word] {
				return true
			}
			at := int(c.Args[0].Pos().Offset())
			if at <= 0 || at >= len(src) || !listKeyword(src[at:], word) || src[at-1] != ' ' && src[at-1] != '\t' {
				return true
			}
			if len(c.Assigns) > 0 || len(x.Redirs) > 0 && int(x.Redirs[0].Pos().Offset()) < at {
				sep = at - 1
			}
			return sep < 0
		})
		if sep >= 0 {
			break
		}
	}
	return sep
}

// Bash also accepts "else" as a command after a list operator. In Zsh
// it is a reserved word, even if the command would be short-circuited.
func misplacedElse(src string, stmts []*syntax.Stmt, err error) syntax.Pos {
	var found syntax.Pos
	// A later stray closer or a missing fi can hide an earlier else.
	// Recover open groups only for this check, and only inspect a
	// prefix if the parser accounted for all of it.
	if e, ok := err.(syntax.ParseError); ok {
		var prefix string
		switch e.Text {
		case `"fi" can only be used to end an if`, `"}" can only be used to close a block`:
			if at := int(e.Pos.Offset()); at < len(src) {
				prefix = src[:at]
			}
		case `if statement must end with "fi"`, "reached EOF without matching { with }":
			prefix = src
		}
		if prefix != "" {
			if f, problem := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(prefix), ""); problem == nil {
				stmts, err = f.Stmts, nil
			}
		}
	}
	if err != nil {
		// A compound else body can fail before the parser returns a
		// statement. Verify the operator on the prefix, never by spelling
		// alone (comments, quotes and here-documents can contain both).
		for off, probes := 0, 0; off < len(src) && probes < 128; {
			at := strings.IndexAny(src[off:], "&|")
			if at < 0 {
				break
			}
			at += off
			off = at + 1
			if off < len(src) && (src[off] == src[at] || src[at] == '|' && src[off] == '&') {
				off++
			}
			i := skipListSpace(src, off)
			if !listKeyword(src[i:], "else") {
				continue
			}
			probes++
			_, e := syntax.NewParser().Parse(strings.NewReader(src[:i]), "")
			pe, ok := e.(syntax.ParseError)
			if ok && int(pe.Pos.Offset()) == at && pe.Text == src[at:off]+" must be followed by a statement" {
				return syntax.NewPos(uint(i), uint(1+strings.Count(src[:i], "\n")), uint(i-strings.LastIndexByte(src[:i], '\n')))
			}
		}
		return found
	}
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			if found.IsValid() {
				return false
			}
			switch x := n.(type) {
			case *syntax.Stmt:
				c, ok := x.Cmd.(*syntax.CallExpr)
				if !ok || len(c.Args) == 0 || c.Args[0].Lit() != "else" {
					break
				}
				found = c.Args[0].Pos()
			case *syntax.FuncDecl:
				if !x.RsrvWord && x.Name != nil && x.Name.Value == "else" {
					found = x.Name.Pos()
				}
			}
			if found.IsValid() && (int(found.Offset()) >= len(src) || !listKeyword(src[found.Offset():], "else")) {
				found = syntax.Pos{}
			}
			return true
		})
	}
	return found
}

func listKeyword(tail, word string) bool {
	return strings.HasPrefix(tail, word) && (len(tail) == len(word) || strings.ContainsRune(" \t\n;&|()<>", rune(tail[len(word)])))
}

// Bash requires a separator in an otherwise empty body. Only substitute
// a blank directly after the reported keyword, never a condition or code.
func emptyBody(src string, e syntax.ParseError) int {
	var word string
	switch e.Text {
	case `"then" must be followed by a statement list`:
		word = "then"
	case `"else" must be followed by a statement list`:
		word = "else"
	case `"do" must be followed by a statement list`:
		word = "do"
	default:
		return -1
	}
	at := int(e.Pos.Offset())
	end := at + len(word)
	if end >= len(src) || src[at:end] != word || (src[end] != ' ' && src[end] != '\t') {
		return -1
	}
	tail := src[skipListSpace(src, end):]
	if word == "do" && listKeyword(tail, "done") || word != "do" && listKeyword(tail, "fi") || word == "then" && (listKeyword(tail, "else") || listKeyword(tail, "elif")) {
		return end
	}
	return -1
}

func negationTail(s string) string {
	tail := strings.TrimLeft(s, " \t")
	for strings.HasPrefix(tail, "\\\n") {
		tail = strings.TrimLeft(tail[2:], " \t")
	}
	return tail
}

const loneNegation = `"!" cannot form a statement alone`

// A lone ! can end a list or precede && or ||, but cannot supply
// the missing stage of a pipe or a command to run in the background.
func invalidNegation(src string, e syntax.ParseError) string {
	switch e.Text {
	case "cannot negate a command multiple times", `"!" can only be used in full statements`:
		return "!"
	case loneNegation:
		at := int(e.Pos.Offset())
		if at >= len(src) || src[at] != '!' {
			return ""
		}
		tail := negationTail(src[at+1:])
		switch {
		case strings.HasPrefix(tail, "&&"), strings.HasPrefix(tail, "||"):
			return ""
		case strings.HasPrefix(tail, "&!"), strings.HasPrefix(tail, "&|"):
			return "&|"
		case strings.HasPrefix(tail, "|&"):
			return "|&"
		case len(tail) > 0 && (tail[0] == '|' || tail[0] == '&'):
			return tail[:1]
		}
	}
	return ""
}

// Replace the one-byte placeholder only at a parser-confirmed command.
// A containing binary statement may begin at the very same offset.
func restoreNegations(list []*syntax.Stmt, bare map[int]bool) bool {
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			s, ok := n.(*syntax.Stmt)
			if !ok || !bare[int(s.Pos().Offset())] {
				return true
			}
			c, ok := s.Cmd.(*syntax.CallExpr)
			if !ok || len(c.Assigns) != 0 || len(c.Args) != 1 || c.Args[0].Lit() != ":" || len(s.Redirs) != 0 || s.Background {
				return true
			}
			delete(bare, int(s.Pos().Offset()))
			s.Cmd = nil
			s.Negated = true
			return true
		})
	}
	return len(bare) == 0
}

// Zsh requires a list separator after fi and done before another
// branch or loop keyword. A closing brace or parenthesis can stand
// alone. Check the rightmost command, including a redirected pipeline.
func compoundSeparator(src string, list []*syntax.Stmt, boundary syntax.Pos) error {
	if len(list) == 0 || !boundary.IsValid() || boundary.IsRecovered() {
		return nil
	}
	st := list[len(list)-1]
	end := int(st.End().Offset())
	at := int(boundary.Offset())
	if st.Semicolon.IsValid() || end > at || at >= len(src) || strings.Trim(src[end:at], " \t") != "" {
		return nil
	}
	for {
		bin, ok := st.Cmd.(*syntax.BinaryCmd)
		if !ok {
			break
		}
		st = bin.Y
	}
	switch cmd := st.Cmd.(type) {
	case *syntax.ForClause:
		if cmd.Braces {
			return nil
		}
	case *syntax.WhileClause, *syntax.IfClause:
	default:
		return nil
	}
	token := diagnosticWord(src[at:])
	switch token {
	case "then":
		token = "fi"
	case "do":
		token = "done"
	case "else", "elif":
		if next := diagnosticWord(strings.TrimLeft(src[at+len(token):], " \t")); next != "" {
			token = next
		}
	case "fi", "done":
	default:
		return nil
	}
	return conditionNear(src, at, token)
}
