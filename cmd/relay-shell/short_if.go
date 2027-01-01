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
func prepareShortIf(src string, pe syntax.ParseError, next func() (string, error)) (string, bool) {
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
	for len(outer) < 64 && !strings.HasPrefix(src[at:], "{") {
		candidate := src[:at] + open + src[at:]
		start := at + len(open)
		list, err := probeGroups(candidate)
		if e, ok := err.(syntax.ParseError); ok {
			pos := int(e.Pos.Offset())
			if pos < start || pos >= len(candidate) {
				return "", false
			}
			switch {
			case e.Text == statementSeparatorError:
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
		var body *syntax.Stmt
		for _, st := range list {
			syntax.Walk(st, func(n syntax.Node) bool {
				if branch, ok := n.(*syntax.IfClause); ok && int(branch.ThenPos.Offset()) == at+1 && len(branch.Cond) > 0 && len(branch.Then) > 0 {
					body = branch.Then[0]
				}
				return body == nil
			})
		}
		if body == nil || int(body.Pos().Offset()) != start {
			return "", false
		}
		if loop, ok := body.Cmd.(*syntax.ForClause); ok && loop.DoPos.IsRecovered() {
			revised, ok := wrapForBody(candidate, start, next, false)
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
