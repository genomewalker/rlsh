package main

import (
	"errors"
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
	quoted := false
	for _, part := range r.Word.Parts {
		if lit, ok := part.(*syntax.Lit); !ok || strings.Contains(lit.Value, "\\") {
			quoted = true
			break
		}
	}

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
