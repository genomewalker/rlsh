package main

import (
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const forBodyError = `"for foo [in words]" must be followed by "do"`

// Rewrite only at a rejected for keyword. Reparse the complete source
// before execution, including the enclosing command and any continuations.
func prepareShortFor(src string, pe *syntax.ParseError, next func() (string, error), newline *bool, grammar parseGrammar) (string, bool) {
	at := int(pe.Pos.Offset())
	if at >= len(src) || !listKeyword(src[at:], "for") {
		return "", false
	}
	switch pe.Text {
	case forHeaderError:
		return parenthesizedFor(src, at, next)
	case forBodyError:
		return wrapForBody(src, at, next, false, pe, newline, grammar)
	}
	return "", false
}

// Use same-width placeholders only to locate list words. The normal
// shell parser must still accept the original expansions and patterns
// after the header has been rewritten.
func shortForMask(src string, e syntax.ParseError) (int, string) {
	at := int(e.Pos.Offset())
	if at >= len(src) {
		return 0, ""
	}
	if at >= 2 && src[at-2:at] == "${" {
		if strings.HasPrefix(src[at:], ":-") || strings.HasPrefix(src[at:], ":+") {
			return at, ":"
		}
		prefix := flagPrefix(src[at:])
		tail := src[at+len(prefix):]
		if strings.HasPrefix(tail, "${") || strings.HasPrefix(tail, `"$`) {
			var in commandInput
			in.source.WriteString(src)
			if part := in.nestedMask(at); part != "" {
				return at, part
			}
		}
		if prefix != "" && len(tail) != 0 && strings.ContainsRune("@*?!#-+", rune(tail[0])) {
			prefix += tail[:1]
		}
		return at, prefix
	}
	if pos, sub := searchAt(src, at); sub != "" {
		return pos, sub
	}
	if pos, sub := modifierMask(src, at); sub != "" {
		return pos, sub
	}
	if src[at] == '(' {
		if q := qualifierAt(src, at, false); q != "" {
			return at, q
		}
		return at, globGroup(src[at:], argumentGroup)
	}
	return 0, ""
}

// Words stops at the actual closing token, ignoring parentheses inside
// quotes, parameter expansions, substitutions and escaped literals.
func parenthesizedFor(src string, at int, next func() (string, error)) (string, bool) {
	return parenthesizedForMode(src, at, next, false)
}

func parenthesizedForMode(src string, at int, next func() (string, error), each bool) (string, bool) {
	pos, names, ok := scanIteratorNames(src, at, true)
	if !ok {
		return "", false
	}
	head := pos + len(names)
	tail := strings.TrimLeft(src[head:], " \t")
	if !strings.HasPrefix(tail, "(") {
		return "", false
	}
	start := len(src) - len(tail) + 1
	probe := src[start:]
	masks := 0
	for {
		// Retain the source of each word. Copying raw newlines between
		// items into an "in" list would start a command at the next item.
		var items []string
		err := syntax.NewParser().Words(strings.NewReader(probe), func(w *syntax.Word) bool {
			lo, hi := start+int(w.Pos().Offset()), start+int(w.End().Offset())
			if hi > len(src) || lo >= hi {
				return false
			}
			items = append(items, src[lo:hi])
			return true
		})
		if e, ok := err.(syntax.ParseError); ok && e.Text == ") is not a valid word" {
			end := start + int(e.Pos.Offset())
			if end >= len(src) || src[end] != ')' {
				return "", false
			}
			rest := strings.TrimLeft(src[end+1:], " \t")
			if end == start {
				if each {
					return src[:head] + "; " + rest, true
				}
				// Adjacent parentheses introduce an anonymous function.
				if strings.HasPrefix(rest, "{") {
					return src[:head] + "; () " + rest, true
				}
				if listKeyword(rest, "do") {
					return "", false
				}
				return wrapForBody(src[:head]+"; "+rest, at, next, true, nil, nil, parseGrammar{})
			}
			sep := "; "
			if strings.HasPrefix(rest, ";") {
				sep = ""
			}
			return src[:head] + " in " + strings.Join(items, " ") + sep + rest, true
		}
		if e, ok := err.(syntax.ParseError); ok && masks < 128 {
			if pos, part := shortForMask(probe, e); part != "" {
				placeholder := strings.Repeat("_", len(part))
				// Keep nested operands inside the braced expansion while
				// letting Words parse their own quotes and parentheses.
				if pos >= 2 && probe[pos-2:pos] == "$"+"{" && len(part) >= 3 && strings.HasPrefix(part, "(") && part[len(part)-1] == ')' {
					placeholder = placeholder[:len(part)-2] + ":-"
				}
				probe = probe[:pos] + placeholder + probe[pos+len(part):]
				masks++
				continue
			}
		}
		if err != nil && !syntax.IsIncomplete(err) || next == nil {
			return "", false
		}
		line, err := next()
		if err != nil {
			return "", false
		}
		src += "\n" + line
		probe += "\n" + line
	}
}

func hasShortLoopBody(st *syntax.Stmt) bool {
	loop, ok := st.Cmd.(*syntax.ForClause)
	return ok && loop.DoPos.IsRecovered() && completeLoopBody(loop)
}

func completeLoopBody(loop *syntax.ForClause) bool {
	if loop == nil || len(loop.Do) == 0 {
		return false
	}
	_, _, complete := shortBodyEnd(loop.Do[0], "done")
	return complete
}

// A short body consists of one sublist. Use the recovered loop only
// to locate that sublist, preserving its pipelines and logical tails.
// Leave the terminator outside the loop, along with any later commands.
func wrapForBody(src string, at int, next func() (string, error), anonymous bool, problem *syntax.ParseError, newline *bool, grammar parseGrammar) (string, bool) {
	var pending syntax.ParseError
	for {
		probe := grammar.probeText(src)
		list, err := probeShortBody(probe, &pending)
		if pe, ok := err.(syntax.ParseError); ok && int(pe.Pos.Offset()) > at {
			switch {
			case pe.Text == forHeaderError:
				return parenthesizedFor(src, int(pe.Pos.Offset()), next)
			case pe.Text == statementSeparatorError, strings.Contains(pe.Text, "can only be used"):
				// A later syntax error can hide a complete short body.
				// Only use the prefix to find its end, never to execute it.
				pos := int(pe.Pos.Offset())
				if pos < len(src) {
					list, _ = probeGroups(probe[:pos])
				}
			}
		}
		// Finish reading here-documents before locating the end of the
		// command. Never inspect a here-document as loop syntax.
		if pe, ok := err.(syntax.ParseError); ok && strings.HasPrefix(pe.Text, "unclosed here-document") && next != nil {
			line, err := next()
			if err != nil {
				return "", false
			}
			src += "\n" + line
			continue
		}
		// An operator immediately after the list belongs to the whole
		// loop. Verify the inserted body begins at precisely this offset.
		if pe, ok := err.(syntax.ParseError); ok && !anonymous {
			pos := int(pe.Pos.Offset())
			if pos > at && pos < len(src) && strings.ContainsAny(src[pos:pos+1], "&|") {
				candidate := src[:pos] + "do :; done " + src[pos:]
				probe, _ := probeGroups(candidate)
				found := false
				for _, st := range probe {
					syntax.Walk(st, func(n syntax.Node) bool {
						if f, ok := n.(*syntax.ForClause); ok && int(f.ForPos.Offset()) == at && int(f.DoPos.Offset()) == pos {
							found = true
						}
						return !found
					})
				}
				if found {
					return candidate, true
				}
			}
		}
		var loop *syntax.ForClause
		for _, st := range list {
			syntax.Walk(st, func(n syntax.Node) bool {
				if f, ok := n.(*syntax.ForClause); ok && int(f.ForPos.Offset()) == at && f.DoPos.IsRecovered() {
					loop = f
				}
				return loop == nil
			})
		}
		if pe, ok := err.(syntax.ParseError); ok && pe.Text == statementSeparatorError {
			if !completeLoopBody(loop) {
				result, changed := prepareShortCondition(src, &pe, next, newline, grammar)
				if !changed && problem != nil {
					*problem = pe
				}
				return result, changed
			}
		}
		if loop == nil {
			return "", false
		}
		headerEnd := int(loop.Loop.End().Offset())
		if headerEnd > len(src) {
			return "", false
		}
		tail := strings.TrimLeft(src[headerEnd:], " \t")
		separated := strings.HasPrefix(tail, ";") || strings.HasPrefix(tail, "\n")
		if len(loop.Do) == 0 {
			if separated {
				pos := skipListSpace(src, len(src)-len(tail)+1)
				if pos < len(src) && src[pos] == ';' && !strings.HasPrefix(src[pos:], ";;") {
					src = src[:pos] + " " + src[pos+1:]
					continue
				}
			}
			return "", false
		}
		body := loop.Do[0]
		// Close nested short forms from the inside out.
		if !anonymous {
			for {
				inner, ok := body.Cmd.(*syntax.ForClause)
				if !ok || !inner.DoPos.IsRecovered() || len(inner.Do) == 0 {
					break
				}
				body = inner.Do[0]
			}
		}
		if pos := shortPipeSeparator(body, src); pos >= 0 {
			src = src[:pos] + " " + src[pos+1:]
			continue
		}
		if end, closeBody, ok := shortBodyEnd(body, "done"); ok {
			start := int(body.Pos().Offset())
			if start <= at || end <= start || end > len(src) {
				return "", false
			}
			// A backslash outside the final word continues the command.
			if next != nil && strings.TrimLeft(src[end:], " \t") == "\\" {
				line, err := next()
				if err == nil {
					src += "\n" + line
					continue
				}
			}
			command := src[start:end]
			if anonymous {
				command = anonymousOpen + command + "; } )"
			}
			return src[:start] + "do " + command + closeBody + src[end:], true
		}
		if next == nil {
			return "", false
		}
		line, err := next()
		if err != nil {
			if err != io.EOF {
				return "", false
			}
			if problem != nil && !body.Pos().IsRecovered() {
				if e, ok := shortBodyError(src, int(body.Pos().Offset())); ok {
					*problem = e
					return "", false
				}
			}
			if b, ok := body.Cmd.(*syntax.BinaryCmd); ok && (b.Op == syntax.AndStmt || b.Op == syntax.OrStmt) && b.Y.Pos().IsRecovered() {
				pos := int(b.OpPos.Offset())
				if pos > at && pos+2 <= len(src) && skipListSpace(src, pos+2) == len(src) {
					return src[:pos], true
				}
			}
			// An unterminated word list is a syntax error. Only an
			// explicit separator can introduce an empty short body.
			if !anonymous && body.Pos().IsRecovered() && separated {
				return src + "\ndo :; done", true
			}
			return "", false
		}
		src += "\n" + line
	}
}

// Recovery can synthesize a pipeline operand before a semicolon.
// The semicolon cannot terminate the short body in that position.
func unfinishedPipe(st *syntax.Stmt) bool {
	for {
		b, ok := st.Cmd.(*syntax.BinaryCmd)
		if !ok {
			return false
		}
		if b.Y.Pos().IsRecovered() {
			return b.Op == syntax.Pipe || b.Op == syntax.PipeAll
		}
		st = b.Y
	}
}

// Ignore a lone separator between pipeline commands. Keep a final
// separator so the normal parser can diagnose it at EOF.
func shortPipeSeparator(body *syntax.Stmt, src string) int {
	pos := int(body.Semicolon.Offset())
	if !body.Semicolon.IsValid() || pos+1 >= len(src) || src[pos] != ';' || strings.ContainsRune(";&|", rune(src[pos+1])) || !unfinishedPipe(body) || skipListSpace(src, pos+1) == len(src) {
		return -1
	}
	return pos
}

// Keep the list terminator outside the short form. A here-document
// delimiter, unlike an ordinary final word, must occupy its own line.
func shortBodyEnd(body *syntax.Stmt, keyword string) (int, string, bool) {
	if !body.Pos().IsValid() || body.Pos().IsRecovered() || !body.End().IsValid() || body.End().IsRecovered() {
		return 0, "", false
	}
	end := int(body.End().Offset())
	if body.Semicolon.IsValid() {
		if unfinishedPipe(body) {
			return 0, "", false
		}
		end = int(body.Semicolon.Offset())
	} else {
		// ForClause.End counts four bytes for "done" even when the
		// terminator is "}". Follow a trailing pipeline or logical
		// operand, keeping any redirects inside the short body.
		last := body
		var redirectEnd int
		for {
			if n := len(last.Redirs); n > 0 {
				redirectEnd = max(redirectEnd, int(last.Redirs[n-1].End().Offset()))
			}
			bin, ok := last.Cmd.(*syntax.BinaryCmd)
			if !ok {
				break
			}
			last = bin.Y
		}
		if loop, ok := last.Cmd.(*syntax.ForClause); ok && loop.Braces && !loop.DonePos.IsRecovered() {
			end = max(int(loop.DonePos.Offset())+1, redirectEnd)
		}
	}
	closeBody := "; " + keyword
	syntax.Walk(body, func(n syntax.Node) bool {
		if r, ok := n.(*syntax.Redirect); ok && r.Hdoc != nil && int(r.End().Offset()) == end {
			closeBody = "\n" + keyword
		}
		return true
	})
	return end, closeBody, true
}

// A parenthesized word list may still introduce a braced or do body.
// Reject only a missing do, at the first word of the recovered body.
func disabledForBody(src string, pe syntax.ParseError) error {
	list, problem := probeGroups(src)
	// An invalid nested header can prevent recovery of the outer
	// loop. Confirm the next keyword is its body using a placeholder.
	if e, ok := problem.(syntax.ParseError); ok && e.Pos.Offset() > pe.Pos.Offset() {
		at := int(e.Pos.Offset())
		if at < len(src) {
			switch e.Text {
			case forHeaderError:
				list, _ = probeGroups(src[:at] + ":")
			case statementSeparatorError:
				list, _ = probeGroups(src[:at])
			}
		}
	}
	var err error = pe
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if f, ok := n.(*syntax.ForClause); ok && f.ForPos == pe.Pos && f.DoPos.IsRecovered() && len(f.Do) > 0 {
				at := int(f.Do[0].Pos().Offset())
				if at > int(pe.Pos.Offset()) && at < len(src) {
					err = loopToken(src, at, diagnosticWord(src[at:]))
				}
				return false
			}
			return true
		})
	}
	return err
}
