package main

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Zsh treats apostrophes in a double-quoted default as literal bytes.
// Ask the parser which quotes belong directly to the operand, skipping
// arguments of command substitutions and independently quoted words.
func quotedDefaults(stmts []*syntax.Stmt, visit func(syntax.WordPart)) {
	var walk func([]syntax.WordPart)
	walk = func(parts []syntax.WordPart) {
		for _, part := range parts {
			if p, ok := part.(*syntax.ParamExp); ok && defaultOperator(p.Exp) && p.Exp.Word != nil {
				for _, child := range p.Exp.Word.Parts {
					visit(child)
				}
				walk(p.Exp.Word.Parts)
			}
		}
	}
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			if q, ok := n.(*syntax.DblQuoted); ok {
				walk(q.Parts)
			}
			return true
		})
	}
}

// Locate the first opening apostrophe before the interactive parser
// asks for another line. Its apparent closing quote may belong to a
// command substitution or to a later argument, so reconsider the rest
// after each edit. A dot cannot extend the preceding variable name.
func (in *commandInput) defaultQuotes(line string) string {
	if !strings.Contains(line, "'") {
		return line
	}
	src := in.source.String()
	if !strings.Contains(src, "$"+"{") || !strings.Contains(src, `"`) {
		return line
	}
	buf := []byte(src)
	for pos := range in.apostrophes {
		buf[pos] = '.'
	}
	start := len(src) - len(line)
	for attempts := 0; attempts < 128; attempts++ {
		pos := defaultQuoteAt(buf, start)
		if pos < 0 {
			break
		}
		if in.apostrophes == nil {
			in.apostrophes = map[int]bool{}
		}
		// Adjacent apostrophes have the same quoting context.
		for pos < len(buf) && buf[pos] == '\'' {
			in.apostrophes[pos] = true
			buf[pos] = '.'
			pos++
		}
	}
	return string(buf[start:])
}

func defaultQuoteAt(buf []byte, start int) int {
	find := func(stmts []*syntax.Stmt) int {
		pos := -1
		quotedDefaults(stmts, func(part syntax.WordPart) {
			q, ok := part.(*syntax.SglQuoted)
			if !ok {
				return
			}
			i := int(q.Pos().Offset())
			if q.Dollar {
				i++
			}
			if i >= start && i < len(buf) && buf[i] == '\'' && (pos < 0 || i < pos) {
				pos = i
			}
		})
		return pos
	}
	list, err := probeGroups(string(buf))
	if err == nil {
		return find(list)
	}
	// Later malformed syntax can hide the operand from the recovered
	// tree. Probe only a bounded number of prefixes in this case.
	for i, n := start, 0; i < len(buf) && n < 16; i++ {
		if buf[i] != '\'' {
			continue
		}
		n++
		list, err = probeGroups(string(buf[:i]) + "''")
		if err == nil && find(list) == i {
			return i
		}
	}
	return -1
}

func restoreApostrophes(stmts []*syntax.Stmt, positions map[int]bool, src string) bool {
	if len(positions) == 0 {
		return true
	}
	restore := func(part syntax.WordPart) {
		lit, ok := part.(*syntax.Lit)
		if !ok {
			return
		}
		// Source offsets include backslash-newline pairs that are
		// absent from the parsed word. Match both before restoring dots.
		start := int(lit.Pos().Offset())
		value := []byte(lit.Value)
		for i, j := start, 0; i < len(src) && j < len(value); i++ {
			if src[i] == '\\' && i+1 < len(src) && src[i+1] == '\n' {
				i++
				continue
			}
			if positions[i] && value[j] == '.' {
				value[j] = '\''
				delete(positions, i)
			}
			if src[i] == '\\' && j+1 < len(value) && value[j] == '\\' {
				i++
				j++
			}
			j++
		}
		lit.Value = string(value)
	}
	quotedDefaults(stmts, restore)
	return len(positions) == 0
}
