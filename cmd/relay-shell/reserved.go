package main

import (
	"mvdan.cc/sh/v3/syntax"
	"regexp"
	"strings"
)

// A disabled reserved word at command position is an ordinary command.
// Probe the prefix so quoted data, arguments, comments and heredocs stay
// untouched. Keep offsets stable for the parser and its recovery passes.
var reservedToken = regexp.MustCompile("[^ \t\r\n;|&()<>]+")

// Recovery probes need the same command positions as the execution
// parser. Only inspect the masked text, and edit the original source.
func (g parseGrammar) probeText(src string) string {
	if len(g.disabled) == 0 {
		return src
	}
	in := &commandInput{parseGrammar: g}
	in.source.WriteString(src)
	return in.parserLine(src)
}

func (in *commandInput) parserLine(line string) string {
	raw := in.prepareFunctionNames(in.defaultQuotes(line))
	if len(in.disabled) == 0 {
		return raw
	}
	start := in.source.Len() - len(line)
	var buf []byte
	for at := 0; at < len(raw); {
		match := reservedToken.FindStringIndex(raw[at:])
		if match == nil {
			break
		}
		i := at + match[0]
		at += match[1]
		word := raw[i:at]
		if !in.disabled[word] {
			continue
		}
		if buf == nil {
			buf = []byte(in.source.String())
			in.maskReserved(buf)
			copy(buf[start:], raw)
		}
		pos := start + i
		if !groupStart(string(buf[:pos])) {
			continue
		}
		if in.reserved == nil {
			in.reserved = make(map[int]string)
		}
		in.reserved[pos] = word
		copy(buf[pos:], strings.Repeat("_", len(word)))
	}
	if buf == nil {
		return raw
	}
	return string(buf[start:])
}

func (in *commandInput) maskReserved(buf []byte) {
	for pos, word := range in.reserved {
		copy(buf[pos:], strings.Repeat("_", len(word)))
	}
}

func (in *commandInput) restoreReserved(list []*syntax.Stmt) bool {
	if len(in.reserved) == 0 {
		return true
	}
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			var lit *syntax.Lit
			switch c := n.(type) {
			case *syntax.CallExpr:
				if len(c.Args) > 0 && len(c.Args[0].Parts) == 1 {
					lit, _ = c.Args[0].Parts[0].(*syntax.Lit)
				}
			case *syntax.FuncDecl:
				lit = c.Name
			}
			if lit != nil {
				pos := int(lit.Pos().Offset())
				if word := in.reserved[pos]; word != "" && lit.Value == strings.Repeat("_", len(word)) {
					// Preserve command interpretation when printing a child stage.
					if _, call := n.(*syntax.CallExpr); call && word != "[[" {
						word = "\\" + word
					}
					lit.Value = word
					delete(in.reserved, pos)
				}
			}
			return true
		})
	}
	return len(in.reserved) == 0
}
