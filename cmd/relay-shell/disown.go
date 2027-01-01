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
	if err := syntax.NewPrinter().Print(buf, node); err != nil {
		return err
	}
	var flags []bool
	// Parsing the printed form can reassociate pipelines. Match operators
	// in source order using the end of each original left operand.
	var pipes, cleanups []int
	needed := false
	syntax.Walk(node, func(n syntax.Node) bool {
		if b, ok := n.(*syntax.BinaryCmd); ok && b.Op == syntax.Pipe {
			at := int(b.X.End().Offset())
			pipes = append(pipes, at)
			if isAlways(b) {
				cleanups = append(cleanups, at)
				needed = true
			}
		}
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
		// The printer retains Zsh expansions that the Bash parser rejects.
		// Recover operator positions with the native grammar, without
		// rewriting compact groups or shifting the printed byte offsets.
		in := &commandInput{}
		in.source.WriteString(src)
		in.rest = in.parserLine(src) + "\n"
		list, _, parseErr := parseShell(in, false, false)
		if parseErr != nil {
			return parseErr
		}
		f = &syntax.File{Stmts: list}
	}
	var offsets, operators []int
	syntax.Walk(f, func(n syntax.Node) bool {
		if b, ok := n.(*syntax.BinaryCmd); ok && b.Op == syntax.Pipe {
			operators = append(operators, int(b.OpPos.Offset()))
		}
		if s, ok := n.(*syntax.Stmt); ok && s.Background {
			offsets = append(offsets, int(s.Semicolon.Offset())+1)
		}
		return true
	})
	if len(offsets) != len(flags) {
		return errors.New("cannot serialize disowned jobs")
	}
	var insert []int
	replacements := map[int]bool{}
	if len(cleanups) > 0 {
		if len(operators) != len(pipes) {
			return errors.New("cannot serialize always blocks")
		}
		slices.Sort(pipes)
		slices.Sort(operators)
		for _, at := range cleanups {
			i, _ := slices.BinarySearch(pipes, at)
			pos := operators[i]
			replacements[pos] = true
			insert = append(insert, pos)
		}
	}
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
		if replacements[pos] {
			buf.WriteString("always")
			prev = pos + 1
		} else {
			buf.WriteByte('!')
			prev = pos
		}
	}
	buf.WriteString(src[prev:])
	return nil
}
