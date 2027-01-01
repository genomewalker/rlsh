package main

import (
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const statementSeparatorError = "statements must be separated by &, ; or a newline"

// Only recognize "if [[ ... ]] command" where the parser rejected
// adjacent statements. Match the inserted then to an actual conditional
// and reparse the whole command before execution.
func prepareShortIf(src string, pe *syntax.ParseError, next func() (string, error), newline *bool) (string, bool) {
	const open = " then "
	at := int(pe.Pos.Offset())
	if at >= len(src) || !strings.Contains(src[:at], "if") {
		return "", false
	}
	// Nested short forms close from the inside out. Strip temporary
	// outer tokens before handing the result back to parseInput.
	var outer []int
	restore := func(s string) (string, bool) {
		for i := len(outer) - 1; i >= 0; i-- {
			pos := outer[i]
			s = s[:pos] + s[pos+len(open):]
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
		width := uint(len(open))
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
		if src[at] == '{' {
			revised, ok, problem := prepareBraceIf(src, at, next, newline)
			if e, ok := problem.(syntax.ParseError); ok {
				return fail(e, false)
			}
			if !ok {
				return "", false
			}
			return restore(revised)
		}
		candidate := src[:at] + open + src[at:]
		start := at + len(open)
		list, err := probeShortBody(candidate, &pending)
		if e, ok := err.(syntax.ParseError); ok {
			pos := int(e.Pos.Offset())
			if pos < start || pos >= len(candidate) {
				return "", false
			}
			switch {
			case e.Text == statementSeparatorError:
				// A later adjacent statement can hide the entire tree. Close
				// the first complete sublist before parsing the rest again.
				list, _ = probeGroups(candidate[:pos])
				if body := shortIfBody(list, at, start); body != nil {
					if _, _, complete := shortBodyEnd(body, "fi"); complete || hasShortLoopBody(body) {
						break
					}
				}
				outer = append(outer, at)
				src, at = candidate, pos
				continue
			case e.Text == forHeaderError:
				revised, ok := parenthesizedFor(src, pos-len(open), next)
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
				// partial tree. Keep that token outside the inserted fi.
				list, _ = probeGroups(candidate[:pos])
			}
		}
		body := shortIfBody(list, at, start)
		if body == nil {
			if len(outer) > 0 {
				original, _ := restore(src)
				pe.Pos = conditionPos(original, at-len(outer)*len(open))
			}
			return "", false
		}
		if loop, ok := body.Cmd.(*syntax.ForClause); ok && loop.DoPos.IsRecovered() {
			var nested syntax.ParseError
			revised, ok := wrapForBody(candidate, start, next, false, &nested, newline)
			if nested.Text != "" {
				return fail(nested, true)
			}
			if !ok {
				return "", false
			}
			return restore(revised[:at] + revised[start:])
		}
		end, closeBody, ok := shortBodyEnd(body, "fi")
		if ok && end > start && end <= len(candidate) && strings.TrimLeft(candidate[end:], " \t") != "\\" {
			return restore(candidate[:end] + closeBody + candidate[end:])
		}
		if next == nil {
			return "", false
		}
		line, problem := next()
		if problem != nil {
			if problem == io.EOF {
				if e, ok := shortQuoteError(candidate, start); ok {
					return fail(e, true)
				}
			}
			if bin, ok := body.Cmd.(*syntax.BinaryCmd); ok && problem == io.EOF && (bin.Op == syntax.AndStmt || bin.Op == syntax.OrStmt) && bin.Y.Pos().IsRecovered() {
				pos := int(bin.OpPos.Offset())
				if pos > start && pos+2 <= len(candidate) && skipListSpace(candidate, pos+2) == len(candidate) {
					return restore(candidate[:pos] + "; fi")
				}
			}
			return "", false
		}
		src += "\n" + line
	}
	return "", false
}

func shortIfBody(list []*syntax.Stmt, at, start int) *syntax.Stmt {
	var body *syntax.Stmt
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if branch, ok := n.(*syntax.IfClause); ok && int(branch.ThenPos.Offset()) == at+1 && len(branch.Cond) > 0 && len(branch.Then) > 0 {
				body = branch.Then[0]
			}
			return body == nil
		})
	}
	if body != nil && int(body.Pos().Offset()) == start {
		return body
	}
	return nil
}

// A recovery parse can synthesize a quote at EOF. Reparse only the
// incomplete body, without recovery or any further reads, to check it.
func shortQuoteError(src string, start int) (syntax.ParseError, bool) {
	if start >= len(src) {
		return syntax.ParseError{}, false
	}
	_, _, err := parsePrepared(src[start:], func() (string, error) { return "", io.EOF }, true, parseGrammar{})
	e, ok := err.(syntax.ParseError)
	if !ok || !strings.HasPrefix(e.Text, "reached EOF without closing quote ") {
		return syntax.ParseError{}, false
	}
	offset := start + int(e.Pos.Offset())
	if offset >= len(src) {
		return syntax.ParseError{}, false
	}
	e.Pos = conditionPos(src, offset)
	return e, true
}
