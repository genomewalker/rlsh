package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Bash grammar parses &! as a background terminator followed by a
// negation or literal word, and rejects &|. Blank just the second byte
// on replay. Require the final AST to confirm each ampersand, including
// those first found from a syntax error. Never scan or edit literal data.
func maskDisown(src string, list []*syntax.Stmt, err error, suffix map[int]bool) bool {
	if !strings.Contains(src, "&!") && !strings.Contains(src, "&|") {
		return false
	}
	changed := false
	add := func(i int) {
		if i > 0 && i < len(src) && src[i-1] == '&' && (src[i] == '!' || src[i] == '|') && !suffix[i] {
			suffix[i] = true
			changed = true
		}
	}
	if e, ok := err.(syntax.ParseError); ok {
		add(int(e.Pos.Offset()))
	} else if err == nil {
		for _, s := range list {
			syntax.Walk(s, func(n syntax.Node) bool {
				if st, ok := n.(*syntax.Stmt); ok && st.Background {
					add(int(st.Semicolon.Offset()) + 1)
				}
				return true
			})
		}
	}
	return changed
}

// Background and Coprocess are mutually exclusive in the parser. The pair
// marks an immediate disown, including in stored function definitions.
// The upstream printer writes just '&' for the pair. Restore suffixes at
// parsed terminators in the generated child source, never in user words.
func printChild(buf *bytes.Buffer, node syntax.Node) error {
	start := buf.Len()
	// Do not introduce extra source lines between commands originally
	// written together. Child diagnostics and LINENO depend on them.
	file, ok := node.(*syntax.File)
	oneLine := ok && len(file.Stmts) > 0 && file.Pos().Line() == file.End().Line()
	if err := syntax.NewPrinter(syntax.SingleLine(oneLine)).Print(buf, node); err != nil {
		return err
	}
	var flags []bool
	needed := false
	syntax.Walk(node, func(n syntax.Node) bool {
		if s, ok := n.(*syntax.Stmt); ok && s.Background {
			flags = append(flags, s.Coprocess)
			needed = needed || s.Coprocess
		}
		return true
	})
	if !needed {
		return nil
	}
	src := buf.String()[start:]
	f, err := syntax.NewParser().Parse(strings.NewReader(src), "")
	if err != nil {
		return err
	}
	var offsets []int
	syntax.Walk(f, func(n syntax.Node) bool {
		if s, ok := n.(*syntax.Stmt); ok && s.Background {
			offsets = append(offsets, int(s.Semicolon.Offset())+1)
		}
		return true
	})
	if len(offsets) != len(flags) {
		return errors.New("cannot serialize disowned jobs")
	}
	var insert []int
	for i, on := range flags {
		if on {
			insert = append(insert, offsets[i])
		}
	}
	// AST preorder may visit an enclosing background job before its body.
	slices.Sort(insert)
	buf.Truncate(start)
	prev := 0
	for _, pos := range insert {
		buf.WriteString(src[prev:pos])
		buf.WriteByte('!')
		prev = pos
	}
	buf.WriteString(src[prev:])
	return nil
}
