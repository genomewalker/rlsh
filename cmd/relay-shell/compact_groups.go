package main

import (
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Zsh tokenizes { at command start and an unmatched } at the end of
// an argument. Ask the parser where those words are, including inside
// functions and pipelines. A recovered tree is for locating tokens only.
// The execution parser must still accept the entire rewritten group.
func (grammar parseGrammar) compactGroups(prefix, line string) string {
	if !strings.ContainsAny(line, "{}") {
		return line
	}
	src := prefix + line
	list, err := probeGroups(grammar.probeText(src))
	// An unfinished heredoc or an array assignment read as a function
	// header can hide the entire command from the partial tree. Check
	// command position before the troublesome suffix in that case.
	if err != nil {
		for at, attempts := 0, 0; at < len(line) && attempts < 16; at++ {
			if line[at] != '{' || at+1 == len(line) || strings.ContainsRune(" \t", rune(line[at+1])) || at > 0 && line[at-1] == '$' {
				continue
			}
			attempts++
			if groupStart(src[:len(prefix)+at]) {
				line = line[:at+1] + " " + line[at+1:]
				src = prefix + line
				list, err = probeGroups(grammar.probeText(src))
				if err == nil {
					break
				}
			}
		}
	}
	// The Bash parser rejects an array followed by an apparent command
	// before returning its argument spans. Confirm the brace against a
	// block ending in that exact standalone assignment before adding ';'.
	for attempts := 0; attempts < 16; attempts++ {
		e, ok := err.(syntax.ParseError)
		if !ok || e.Text != "inline variables cannot be arrays" {
			break
		}
		at := arrayGroupEnd(src, int(e.Pos.Offset()), len(prefix))
		if at < 0 {
			break
		}
		src = src[:at] + "; " + src[at:]
		line = src[len(prefix):]
		list, err = probeGroups(grammar.probeText(src))
	}
	// A closing brace parsed as an argument can leave its block open
	// until the parser rejects the enclosing loop or conditional terminator.
	// Recover just the prefix to identify real unquoted argument spans.
	if e, ok := err.(syntax.ParseError); ok {
		pos := int(e.Pos.Offset())
		if pos > len(prefix) && pos < len(src) && (strings.Contains(e.Text, "can only be used to end") ||
			e.Text == `"then" can only be used in an if` ||
			e.Text == statementSeparatorError && (listKeyword(src[pos:], "else") || listKeyword(src[pos:], "elif") || listKeyword(src[pos:], "fi"))) {
			if partial, problem := probeGroups(grammar.probeText(src[:pos])); problem == nil {
				list = partial
			}
		}
	}
	edits := make(map[int]string)
	var namedBody *syntax.Stmt
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			var args []*syntax.Word
			switch c := n.(type) {
			case *syntax.FuncDecl:
				// After "function name" Zsh is still collecting names.
				// With parentheses the body starts a new command.
				if c.RsrvWord && !c.Parens {
					namedBody = c.Body
				} else if !c.RsrvWord && c.Name != nil && strings.HasPrefix(c.Name.Value, "{") {
					at := int(c.Name.Pos().Offset())
					if at >= len(prefix) && at < len(src) && src[at] == '{' {
						edits[at+1] = " "
					}
				}
				return true
			case *syntax.CallExpr:
				args = c.Args
			case *syntax.DeclClause:
				// Naked declaration arguments follow ordinary word rules.
				// A closing brace inside an assignment stays in its value.
				for _, assign := range c.Args {
					if assign.Naked && assign.Value != nil {
						args = append(args, assign.Value)
					}
				}
			case *syntax.Redirect:
				if c.Word != nil && c.Hdoc == nil {
					args = []*syntax.Word{c.Word}
				}
			default:
				return true
			}
			for i, w := range args {
				if len(w.Parts) == 0 {
					continue
				}
				start, end := int(w.Pos().Offset()), int(w.End().Offset())
				if end <= len(prefix) || end > len(src) || end <= start {
					continue
				}
				_, call := n.(*syntax.CallExpr)
				open := call && (namedBody == nil || namedBody.Cmd != n) && i == 0 && start >= len(prefix) && src[start] == '{' && end > start+1
				if open {
					edits[start+1] = " "
				}
				if src[end-1] != '}' || (call && i == 0 && end == start+1 && len(n.(*syntax.CallExpr).Assigns) == 0) {
					continue
				}
				if groupEnd(w, open) {
					sep := "; "
					if open && end == start+2 {
						sep = " "
					}
					edits[end-1] = sep
				}
			}
			return true
		})
	}
	if len(edits) == 0 {
		return line
	}
	var offsets []int
	for at := range edits {
		offsets = append(offsets, at-len(prefix))
	}
	sort.Ints(offsets)
	var out strings.Builder
	last := 0
	for _, at := range offsets {
		out.WriteString(line[last:at])
		out.WriteString(edits[at+len(prefix)])
		last = at
	}
	out.WriteString(line[last:])
	return out.String()
}

func arrayGroupEnd(src string, start, offset int) int {
	for at, tries := max(start, offset), 0; at < len(src) && tries < 16; at++ {
		if src[at] != '}' {
			continue
		}
		tries++
		list, err := probeGroups(src[:at] + "; }")
		if err != nil {
			continue
		}
		found := false
		for _, st := range list {
			syntax.Walk(st, func(n syntax.Node) bool {
				b, ok := n.(*syntax.Block)
				if !ok || int(b.Rbrace.Offset()) != at+2 || len(b.Stmts) == 0 {
					return true
				}
				call, ok := b.Stmts[len(b.Stmts)-1].Cmd.(*syntax.CallExpr)
				if ok && len(call.Args) == 0 {
					for _, a := range call.Assigns {
						if a.Array != nil && int(a.Pos().Offset()) == start {
							found = true
							return false
						}
					}
				}
				return true
			})
			if found {
				return at
			}
		}
	}
	return -1
}

func probeGroups(src string) ([]*syntax.Stmt, error) {
	probe := &commandInput{rest: src + "\n"}
	probe.source.WriteString(src)
	list, _, err := parseShell(probe, false, true)
	return list, err
}

func groupStart(prefix string) bool {
	return groupStartWithSuffix(prefix, "")
}

func groupStartWithSuffix(prefix, suffix string) bool {
	list, err := probeGroups(prefix + "{x" + suffix)
	// A loop over positional arguments can start its body directly
	// after the variables. Require the brace to end that very header.
	if e, ok := err.(syntax.ParseError); ok && e.Text == forHeaderError && int(e.Pos.Offset()) < len(prefix) {
		pos, names, block := iteratorNames(prefix+"{", int(e.Pos.Offset()))
		return block && strings.TrimLeft(prefix[pos+len(names):], " \t") == ""
	}
	if err != nil {
		return false
	}
	found := false
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if c, ok := n.(*syntax.CallExpr); ok && len(c.Args) > 0 && int(c.Args[0].Pos().Offset()) == len(prefix) && c.Args[0].Lit() == "{x" {
				found = true
			}
			return !found
		})
	}
	return found
}

// A brace closing a literal pair (including {a,b} and {1..3}), a
// parameter expansion or an escaped character belongs to the word.
func groupEnd(w *syntax.Word, open bool) bool {
	depth := 0
	for j, part := range w.Parts {
		lit, ok := part.(*syntax.Lit)
		if !ok {
			continue
		}
		for k := 0; k < len(lit.Value); k++ {
			switch lit.Value[k] {
			case '\\':
				k++
			case '{':
				if !(open && j == 0 && k == 0) {
					depth++
				}
			case '}':
				if j == len(w.Parts)-1 && k == len(lit.Value)-1 {
					return depth == 0
				}
				if depth > 0 {
					depth--
				}
			}
		}
	}
	return false
}
