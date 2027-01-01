package main

import (
	"errors"
	"io"
	"os"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

func heredocBody(cfg *expand.Config, r *syntax.Redirect, src string) (string, error) {
	if r.Hdoc == nil {
		return "", nil
	}
	body := r.Hdoc
	quoted := quotedDelimiter(r)
	// mvdan v3.12 decides quoting from the final delimiter part. If
	// earlier parts were quoted, the AST may contain substitutions. Use
	// the original lines in that case, without evaluating any of them.
	last, plain := r.Word.Parts[len(r.Word.Parts)-1].(*syntax.Lit)
	if quoted && plain && !strings.Contains(last.Value, "\\") {
		start, end := r.Hdoc.Pos().Offset(), r.Hdoc.End().Offset()
		if start > end || int(end) > len(src) {
			return "", errors.New("invalid here-document span")
		}
		raw := src[start:end]
		// The parser includes the delimiter line in the source span.
		literal := raw[:strings.LastIndexByte(raw, '\n')+1]
		body = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: literal}}}
	}
	// Work on a copy: a loop can evaluate the same redirect repeatedly.
	// Strip only source tabs, never tabs produced by an expansion.
	if r.Op == syntax.DashHdoc {
		parts := body.Parts
		body = &syntax.Word{Parts: make([]syntax.WordPart, len(body.Parts))}
		start := true
		for i, part := range parts {
			body.Parts[i] = part
			lit, ok := part.(*syntax.Lit)
			if !ok {
				start = false
				continue
			}
			var b strings.Builder
			for line := range strings.SplitAfterSeq(lit.Value, "\n") {
				if start {
					line = strings.TrimLeft(line, "\t")
				}
				b.WriteString(line)
				start = strings.HasSuffix(line, "\n")
			}
			body.Parts[i] = &syntax.Lit{Value: b.String()}
		}
	}
	if quoted {
		// Document would still unescape backslashes in a literal body.
		var b strings.Builder
		for _, part := range body.Parts {
			lit, ok := part.(*syntax.Lit)
			if !ok {
				return "", errors.New("unexpected expansion in quoted here-document")
			}
			b.WriteString(lit.Value)
		}
		return b.String(), nil
	}
	return expand.Document(cfg, body)
}

// An unlinked file cannot block on pipe capacity or leave a writer behind
// if stdin is replaced by another redirect or the child never reads it.
func heredocInput(dir, body string) (*os.File, error) {
	f, err := os.CreateTemp(dir, "heredoc-")
	if err != nil {
		return nil, err
	}
	// The command must receive a read-only fd even when the target is
	// stdout or stderr. Open the reader before unlinking, still empty.
	defer f.Close()
	reader, err := os.Open(f.Name())
	removeErr := os.Remove(f.Name())
	if err != nil {
		return nil, err
	}
	if removeErr != nil {
		reader.Close()
		return nil, removeErr
	}
	if _, err := f.WriteString(body); err != nil {
		reader.Close()
		return nil, err
	}
	return reader, nil
}

func quotedDelimiter(r *syntax.Redirect) bool {
	for _, part := range r.Word.Parts {
		if lit, ok := part.(*syntax.Lit); !ok || strings.Contains(lit.Value, "\\") {
			return true
		}
	}
	return false
}

// Zsh lets the end of a complete -c string terminate a here-document.
// Only retry an actual missing delimiter after the reader reached EOF.
// Stdin and script input must still reject truncated documents.
func finishCommandHeredoc(src string, pe syntax.ParseError, disabled map[string]bool) ([]*syntax.Stmt, string, bool) {
	if pe.Text == forBodyError {
		// A short for reports the missing "do" before its redirect.
		_, err := probeGroups(src)
		var ok bool
		if pe, ok = err.(syntax.ParseError); !ok {
			return nil, "", false
		}
	}
	// Add a blank line so even an empty body has an AST source span.
	// Multiple pending redirects receive empty bodies after the first.
	const prefix = "unclosed here-document '"
	suffix := ""
	var stops []string
	for len(stops) < 64 {
		stop, ok := strings.CutPrefix(pe.Text, prefix)
		if !ok || !strings.HasSuffix(stop, "'") || strings.ContainsAny(stop, "\r\n") {
			break
		}
		stop = strings.TrimSuffix(stop, "'")
		suffix += "\n\n" + stop
		stops = append(stops, stop)
		list, full, err := parseInput(src+suffix, func() (string, error) { return "", io.EOF }, true, disabled)
		if err == nil {
			if trimCommandHeredocs(list, full, suffix, stops, src) {
				return list, full, true
			}
			break
		}
		next, ok := err.(syntax.ParseError)
		if !ok || next.Pos.Offset() <= pe.Pos.Offset() || int(next.Pos.Offset()) >= len(src) {
			break
		}
		pe = next
	}
	return nil, "", false
}

// Each appended delimiter must belong to a real redirect. Check the
// entire suffix, including the end offsets after short loop rewriting.
func trimCommandHeredocs(list []*syntax.Stmt, full, suffix string, stops []string, original string) bool {
	end := len(full)
	for strings.HasSuffix(full[:end], "\ndone") && !strings.HasSuffix(full[:end], suffix) {
		end -= len("\ndone")
	}
	if !strings.HasSuffix(full[:end], suffix) {
		return false
	}
	docs := map[int]*syntax.Redirect{}
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		if r, ok := n.(*syntax.Redirect); ok && r.Hdoc != nil {
			docs[int(r.End().Offset())] = r
		}
		return true
	})
	at := end - len(suffix)
	for i, stop := range stops {
		at += 2 + len(stop)
		r := docs[at]
		if r == nil || int(r.Word.End().Offset()) > end-len(suffix) {
			return false
		}
		parts := r.Hdoc.Parts
		// Freeze partly quoted input as a single literal before stripping
		// padding. The ordinary mixed-quote path would reread the padding.
		last, plain := r.Word.Parts[len(r.Word.Parts)-1].(*syntax.Lit)
		if quotedDelimiter(r) && plain && !strings.Contains(last.Value, "\\") {
			start := int(r.Hdoc.Pos().Offset())
			if start > at-len(stop)-1 {
				return false
			}
			raw := full[start : at-len(stop)]
			parts = []syntax.WordPart{&syntax.Lit{ValuePos: r.Hdoc.Pos(), ValueEnd: r.Hdoc.End(), Value: raw}}
			r.Hdoc.Parts = parts
			r.Word.Parts = []syntax.WordPart{&syntax.SglQuoted{Left: r.Word.Pos(), Right: syntax.NewPos(last.ValueEnd.Offset()-1, last.ValueEnd.Line(), last.ValueEnd.Col()-1), Value: stop}}
		}
		lit, ok := parts[len(parts)-1].(*syntax.Lit)
		if !ok || !strings.HasSuffix(lit.Value, "\n") {
			return false
		}
		lit.Value = strings.TrimSuffix(strings.TrimSuffix(lit.Value, "\n"), "\n")
		// In an unquoted document a trailing backslash escaped the first
		// added newline. Zsh preserves it and supplies a space at EOF.
		if i == 0 && !quotedDelimiter(r) && (len(original)-len(strings.TrimRight(original, "\\")))%2 != 0 {
			lit.Value += "\\ "
		}
	}
	return true
}
