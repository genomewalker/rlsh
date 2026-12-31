package main

import (
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Keep the body in the syntax tree so it shares the usual validation,
// alias expansion and child printer. The wrapper is consumed before word
// expansion: no process substitution is started for the body.
const anonymousWord = `\(\)`
const anonymousOpen = anonymousWord + " <( { "

var anonymousHeader = regexp.MustCompile(`(?:function[ \t]+(?:\(\)[ \t]*)?|\(\)[ \t]*)\{`)

func anonymousBody(args []*syntax.Word) *syntax.Stmt {
	if len(args) < 2 || args[0].Lit() != anonymousWord || len(args[1].Parts) != 1 {
		return nil
	}
	sub, ok := args[1].Parts[0].(*syntax.ProcSubst)
	if !ok || sub.Op != syntax.CmdIn || len(sub.Stmts) != 1 {
		return nil
	}
	st := sub.Stmts[0]
	if _, ok := st.Cmd.(*syntax.Block); !ok || st.Negated || st.Background || len(st.Redirs) > 0 {
		return nil
	}
	return st
}

// Confirm both boundaries with the parser. In particular a closing brace
// inside a substitution, literal, comment or nested group cannot end the
// outer function. An unfinished wrapper requests the next physical line.
func prepareAnonymous(prefix, line string) string {
	if !strings.Contains(line, "{") && !(strings.Contains(line, "}") && strings.Contains(prefix, anonymousOpen)) {
		return line
	}
	for at, tries := 0, 0; at < len(line) && tries < 128; tries++ {
		h := anonymousHeader.FindStringIndex(line[at:])
		end := -1
		if strings.Contains(prefix, anonymousOpen) || strings.Contains(line[:at], anonymousOpen) {
			end = strings.IndexByte(line[at:], '}')
		}
		if end >= 0 && (h == nil || end < h[0]) {
			at += end + 1
			candidate := compactGroups(prefix, line[:at]+" )")
			src := prefix + candidate
			list, err := probeGroups(src)
			if err != nil {
				continue
			}
			found := false
			for _, st := range list {
				syntax.Walk(st, func(n syntax.Node) bool {
					if c, ok := n.(*syntax.CallExpr); ok {
						if body := anonymousBody(c.Args); body != nil && int(body.End().Offset()) == len(src)-2 && int(c.Args[1].End().Offset()) == len(src) {
							found = true
						}
					}
					return !found
				})
			}
			if found {
				line = candidate + line[at:]
				at = len(candidate)
			}
			continue
		}
		if h == nil {
			break
		}
		start := at + h[0]
		at += h[1]
		if !groupStart(prefix + line[:start]) {
			continue
		}
		line = line[:start] + anonymousOpen + line[at:]
		at = start + len(anonymousOpen)
	}
	return line
}
