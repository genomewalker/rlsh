package main

import (
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const statementSeparatorError = "statements must be separated by &, ; or a newline"

// A short if or loop starts where the parser rejected adjacent
// statements. Use equal-width insertions so mixed nesting can be undone
// without shifting the original diagnostic columns.
const (
	shortThen = " then "
	shortDo   = " do   "
)

// Match a real loop header before treating a brace as its body. A
// previous loop, quoted keyword or unrelated compound is insufficient.
func shortWhileHeader(prefix string, disabled map[string]bool) bool {
	if !strings.Contains(prefix, "while") && !strings.Contains(prefix, "until") {
		return false
	}
	list, err := probeGroups(prefix + shortDo + ":")
	if err != nil {
		return false
	}
	valid := false
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if w, ok := n.(*syntax.WhileClause); ok && int(w.DoPos.Offset()) == len(prefix)+1 && len(w.Cond) > 0 {
				valid = w.Until && !disabled["until"] || !w.Until && !disabled["while"]
			}
			return !valid
		})
	}
	return valid
}

func prepareShortCondition(src string, pe *syntax.ParseError, next func() (string, error), newline *bool, grammar parseGrammar) (string, bool) {
	at := int(pe.Pos.Offset())
	if at >= len(src) {
		return "", false
	}
	// Nested short forms close from the inside out. Strip temporary
	// outer tokens before handing the result back to parseInput.
	var outer []int
	restore := func(s string) (string, bool) {
		for i := len(outer) - 1; i >= 0; i-- {
			pos := outer[i]
			s = s[:pos] + s[pos+len(shortThen):]
		}
		return s, true
	}
	// Remove temporary keywords from diagnostic positions too. A
	// keyword on an earlier line changes the offset but not the column.
	fail := func(e syntax.ParseError, candidate bool) (string, bool) {
		if candidate {
			outer = append(outer, at)
		}
		offset, col := e.Pos.Offset(), e.Pos.Col()
		width := uint(len(shortThen))
		for i := len(outer) - 1; i >= 0; i-- {
			pos := uint(outer[i])
			if offset < pos+width {
				continue
			}
			if offset-pos < col {
				col -= width
			}
			offset -= width
		}
		e.Pos = syntax.NewPos(offset, e.Pos.Line(), col)
		*pe = e
		return "", false
	}
	var pending syntax.ParseError
	for len(outer) < 64 {
		open, closeWord := shortThen, "fi"
		if shortWhileHeader(src[:at], grammar.disabled) {
			open, closeWord = shortDo, "done"
		} else if grammar.disabled["if"] || !strings.Contains(src[:at], "if") {
			return "", false
		}
		if grammar.noShortLoops && src[at] != '{' {
			pe.Pos = conditionPos(src, at)
			return fail(*pe, false)
		}
		if open == shortDo && grammar.disabled["do"] {
			return "", false
		}
		if open == shortThen && src[at] == '{' {
			revised, ok, problem := prepareBraceIf(src, at, next, newline, grammar)
			if e, ok := problem.(syntax.ParseError); ok {
				return fail(e, false)
			}
			if !ok {
				return "", false
			}
			return restore(revised)
		}
		if src[at] == '{' || grammar.braceBudget != nil {
			// A temporary keyword puts the body in command position.
			// A final argument may also abut the enclosing branch's }.
			src = src[:at] + compactGroups(src[:at]+open, src[at:])
		}
		candidate := src[:at] + open + src[at:]
		start := at + len(shortThen)
		probe := candidate
		if len(grammar.disabled) > 0 {
			// The body is now in command position. Mask disabled
			// keywords only on the probe, keeping byte offsets intact.
			in := &commandInput{parseGrammar: grammar}
			in.source.WriteString(candidate)
			probe = in.parserLine(candidate)
		}
		list, err := probeShortBody(probe, &pending)
		if e, ok := err.(syntax.ParseError); ok {
			pos := int(e.Pos.Offset())
			if pos < start || pos >= len(candidate) {
				return "", false
			}
			switch {
			case e.Text == statementSeparatorError:
				// A later adjacent statement can hide the entire tree. Close
				// the first complete sublist before parsing the rest again.
				list, _ = probeGroups(probe[:pos])
				if body := shortConditionBody(list, at, start, open); body != nil {
					if _, _, complete := shortBodyEnd(body, closeWord); complete || hasShortLoopBody(body) {
						break
					}
				}
				outer = append(outer, at)
				src, at = candidate, pos
				continue
			case e.Text == forHeaderError:
				revised, ok := parenthesizedFor(src, pos-len(shortThen), next)
				if !ok {
					return "", false
				}
				return restore(revised)
			case strings.HasPrefix(e.Text, "unclosed here-document"):
				if next == nil {
					return "", false
				}
				line, problem := next()
				if problem != nil {
					// Keep the redirect error on the original input. Only
					// command strings and eval can finish a document at EOF.
					if problem == io.EOF {
						return fail(e, true)
					}
					return "", false
				}
				src += "\n" + line
				continue
			case strings.Contains(e.Text, "can only be used"):
				// An enclosing done or other terminator may hide the entire
				// partial tree. Keep that token outside the short body.
				list, _ = probeGroups(probe[:pos])
			}
		}
		body := shortConditionBody(list, at, start, open)
		if body == nil {
			if len(outer) > 0 {
				original, _ := restore(src)
				pe.Pos = conditionPos(original, at-len(outer)*len(shortThen))
			}
			return "", false
		}
		if loop, ok := body.Cmd.(*syntax.ForClause); ok && loop.DoPos.IsRecovered() {
			var nested syntax.ParseError
			revised, ok := wrapForBody(candidate, start, next, false, &nested, newline, grammar)
			if nested.Text != "" {
				return fail(nested, true)
			}
			if !ok {
				return "", false
			}
			return restore(revised[:at] + revised[start:])
		}
		if pos := shortPipeSeparator(body, candidate); pos >= start {
			pos -= len(open)
			src = src[:pos] + " " + src[pos+1:]
			continue
		}
		end, closeBody, ok := shortBodyEnd(body, closeWord)
		// Braces delimit the loop itself. A redirect, pipe or logical
		// operator after the closing brace belongs to the whole loop.
		if src[at] == '{' {
			first := body
			for {
				bin, isBin := first.Cmd.(*syntax.BinaryCmd)
				if !isBin {
					break
				}
				first = bin.X
			}
			block, braced := first.Cmd.(*syntax.Block)
			if !braced || int(block.Lbrace.Offset()) != start {
				return "", false
			}
			ok = block.Rbrace.IsValid() && !block.Rbrace.IsRecovered()
			if ok {
				end, closeBody = int(block.Rbrace.Offset())+1, "; done"
			}
		}
		if ok && end > start && end <= len(candidate) && strings.TrimLeft(candidate[end:], " \t") != "\\" {
			return restore(candidate[:end] + closeBody + candidate[end:])
		}
		if next == nil {
			return "", false
		}
		line, problem := next()
		if problem != nil {
			if problem == io.EOF {
				if src[at] == '{' {
					if e, ok := unfinishedBranch(candidate).(syntax.ParseError); ok {
						return fail(e, true)
					}
				}
				if e, ok := shortBodyError(candidate, start); ok {
					return fail(e, true)
				}
			}
			if bin, ok := body.Cmd.(*syntax.BinaryCmd); ok && problem == io.EOF && (bin.Op == syntax.AndStmt || bin.Op == syntax.OrStmt) && bin.Y.Pos().IsRecovered() {
				pos := int(bin.OpPos.Offset())
				if pos > start && pos+2 <= len(candidate) && skipListSpace(candidate, pos+2) == len(candidate) {
					return restore(candidate[:pos] + "; " + closeWord)
				}
			}
			return "", false
		}
		src += "\n" + line
	}
	return "", false
}

func shortConditionBody(list []*syntax.Stmt, at, start int, open string) *syntax.Stmt {
	var body *syntax.Stmt
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch branch := n.(type) {
			case *syntax.IfClause:
				if open == shortThen && int(branch.ThenPos.Offset()) == at+1 && len(branch.Cond) > 0 && len(branch.Then) > 0 {
					body = branch.Then[0]
				}
			case *syntax.WhileClause:
				if open == shortDo && int(branch.DoPos.Offset()) == at+1 && len(branch.Cond) > 0 && len(branch.Do) > 0 {
					body = branch.Do[0]
				}
			}
			return body == nil
		})
	}
	if body != nil && int(body.Pos().Offset()) == start {
		return body
	}
	return nil
}

// Recovery may insert a quote or a pipeline command at EOF. Reparse the
// incomplete body, without recovery or any further reads, to check it.
func shortBodyError(src string, start int) (syntax.ParseError, bool) {
	if start >= len(src) {
		return syntax.ParseError{}, false
	}
	_, _, err := parsePrepared(src[start:], func() (string, error) { return "", io.EOF }, true, parseGrammar{})
	e, ok := err.(syntax.ParseError)
	if !ok {
		return syntax.ParseError{}, false
	}
	switch e.Text {
	case "| must be followed by a statement", "|& must be followed by a statement":
	default:
		if !strings.HasPrefix(e.Text, "reached EOF without closing quote ") {
			return syntax.ParseError{}, false
		}
	}
	offset := start + int(e.Pos.Offset())
	if offset >= len(src) {
		return syntax.ParseError{}, false
	}
	e.Pos = conditionPos(src, offset)
	return e, true
}
