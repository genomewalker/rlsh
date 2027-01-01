package main

import (
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const loopTokenError = "unexpected loop token: "

func loopToken(src string, at int, token string) error {
	return syntax.ParseError{Pos: conditionPos(src, at), Text: loopTokenError + token}
}

// An unquoted end in command position cannot be an external command.
// Reject it during preflight, before any earlier loop can run.
func strayEnd(list []*syntax.Stmt, src string) error {
	var err error
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			call, ok := n.(*syntax.CallExpr)
			if ok && len(call.Assigns) == 0 && len(call.Args) > 0 && call.Args[0].Lit() == "end" {
				at := int(call.Args[0].Pos().Offset())
				if at < len(src) && listKeyword(src[at:], "end") {
					err = loopToken(src, at, "end")
				}
			}
			return err == nil
		})
		if err != nil {
			break
		}
	}
	return err
}

// Only accept a delimiter if the parser attaches it to this loop.
// In particular, a word in a comment, quoted string, here-document,
// command substitution or inner compound cannot close the outer loop.
func foreachDelimiter(src string, at, pos int, close bool) bool {
	suffix := "do :; done"
	if close {
		suffix = "done"
	}
	candidate := src[:pos] + suffix
	// A short inner for has no closing token of its own. Resolve
	// that ambiguity on a scratch copy, never reading past this token.
	if close && strings.Contains(src[at+3:pos], "for") {
		eof := func() (string, error) { return "", io.EOF }
		for tries := 0; tries < 64; tries++ {
			_, _, err := parsePrepared(candidate, eof, false, parseGrammar{})
			pe, ok := err.(syntax.ParseError)
			if !ok || int(pe.Pos.Offset()) <= at {
				break
			}
			revised, ok := prepareShortFor(candidate, &pe, eof, nil, parseGrammar{})
			if !ok || !strings.HasSuffix(revised, suffix) {
				break
			}
			candidate = revised
			pos = len(candidate) - len(suffix)
		}
	}
	list, _ := probeGroups(candidate)
	found := false
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if loop, ok := n.(*syntax.ForClause); ok && int(loop.ForPos.Offset()) == at {
				p := loop.DoPos
				if close {
					p = loop.DonePos
				}
				found = p.IsValid() && !p.IsRecovered() && int(p.Offset()) == pos
				return false
			}
			return !found
		})
	}
	return found
}

func foreachEOF(src string) error {
	tail := strings.TrimRight(src, " \t")
	i := len(tail)
	token := `\n`
	if i > 0 && tail[i-1] != '\n' {
		i--
		if !strings.ContainsAny(tail[i:], ";()") {
			i = strings.LastIndexAny(tail, " \t\n;()") + 1
		}
		token = tail[i:]
		if word, _ := groupErrorToken(src); word != "" {
			token = word
		}
		i = len(src)
	}
	return loopToken(src, i, token)
}

// Lower one command-position foreach, preserving explicit do/done and
// brace bodies. An implicit body spans a list, unlike a short for loop.
func prepareForeach(src string, next func() (string, error), from, depth int) (string, bool, error) {
	for from < len(src) {
		i := strings.Index(src[from:], "foreach")
		if i < 0 {
			break
		}
		at := from + i
		from = at + len("foreach")
		if !listKeyword(src[at:], "foreach") || !groupStart(src[:at]) {
			continue
		}
		if depth >= 64 {
			return src, false, loopToken(src, at, "foreach")
		}
		original := src
		loweredInner := false
		src = src[:at] + "for    " + src[from:]
		if _, _, ok := scanIteratorNames(src, at, true); ok {
			var ok bool
			src, ok = parenthesizedForMode(src, at, next, true)
			if !ok {
				return original, false, foreachEOF(original)
			}
		}
		start := at + 3
		for {
			sep := strings.IndexAny(src[start:], ";\n")
			if sep < 0 {
				if foreachDelimiter(src+"; ", at, len(src)+2, false) {
					src += "\n"
					sep = len(src) - start - 1
				} else {
					return original, false, foreachEOF(original)
				}
			}
			start += sep + 1
			if foreachDelimiter(src, at, start, false) {
				break
			}
		}
		for skipListSpace(src, start) == len(src) && next != nil {
			line, err := next()
			if err != nil {
				break
			}
			src += "\n" + line
		}
		pos := skipListSpace(src, start)
		if pos == len(src) {
			return original, false, foreachEOF(original)
		}
		if listKeyword(src[pos:], "do") || listKeyword(src[pos:], "{") {
			return src, true, nil
		}
		src = src[:pos] + "do " + src[pos:]
		pos += 3
		for {
			for pos < len(src) {
				j := strings.IndexAny(src[pos:], "edf")
				if j < 0 {
					break
				}
				pos += j
				if listKeyword(src[pos:], "foreach") && groupStart(src[:pos]) {
					revised, ok, err := prepareForeach(src, next, pos, depth+1)
					if err != nil || !ok {
						return revised, false, err
					}
					loweredInner = true
					src = revised
				}
				if (listKeyword(src[pos:], "end") || listKeyword(src[pos:], "done")) && foreachDelimiter(src, at, pos, true) {
					if src[pos] == 'd' {
						return src, false, loopToken(src, pos, "done")
					}
					return src[:pos] + "done" + src[pos+3:], true, nil
				}
				pos++
			}
			if next == nil {
				break
			}
			line, err := next()
			if err != nil {
				break
			}
			pos = len(src) + 1
			src += "\n" + line
		}
		if loweredInner && strings.HasSuffix(strings.TrimSpace(src), "done") {
			return src, false, loopToken(src, len(src), "end")
		}
		return src, false, foreachEOF(src)
	}
	return src, false, nil
}
