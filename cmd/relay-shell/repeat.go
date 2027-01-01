package main

import (
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The short form repeats the whole sublist, including its pipelines and
// &&/|| tails. Peel the prefix from a copy of the left spine, so a loop or
// function can safely reuse the original parse tree.
func repeatBody(s *syntax.Stmt, src string) (*syntax.Word, *syntax.Stmt) {
	body := *s
	switch x := s.Cmd.(type) {
	case *syntax.WhileClause:
		if !x.Until && len(x.Cond) == 1 {
			if count, first := repeatBody(x.Cond[0], src); count != nil && first == nil {
				return count, &syntax.Stmt{Position: s.Position, Cmd: &syntax.Block{Lbrace: x.DoPos, Stmts: x.Do, Rbrace: x.DonePos}}
			}
		}
	case *syntax.BinaryCmd:
		if _, compound := x.X.Cmd.(*syntax.WhileClause); compound {
			return nil, nil
		}
		if x.Op == syntax.AndStmt {
			if count := splitRepeatCount(x.X); count != nil {
				return count, x.Y
			}
		}
		count, first := repeatBody(x.X, src)
		if count == nil || first == nil {
			return nil, nil
		}
		bin := *x
		bin.X = first
		body.Cmd = &bin
		return count, &body
	case *syntax.CallExpr:
		if len(x.Assigns) > 0 || len(x.Args) < 2 || x.Args[0].Lit() != "repeat" {
			return nil, nil
		}
		pos := int(x.Args[0].Pos().Offset())
		if pos > len(src) || !(strings.HasPrefix(src[pos:], "repeat") || strings.HasPrefix(src[pos:], "__rlsh_repeat_body")) {
			return nil, nil
		}
		if len(x.Args) == 2 {
			return x.Args[1], nil
		}
		call := *x
		call.Args = x.Args[2:]
		body.Cmd = &call
		body.Position = call.Args[0].Pos()
		return x.Args[1], &body
	}
	return nil, nil
}

func (m *machine) repeatLoop(count *syntax.Word, body *syntax.Stmt, cfg *expand.Config, src string) {
	value, err := arrayLiteral(cfg, count)
	if err != nil {
		m.fail(err)
		return
	}
	n, err := letValue(m, cfg.Env.(wordEnv), strings.TrimSpace(value))
	if err != nil {
		m.fail(err)
		return
	}
	if n <= 0 || body == nil {
		m.status = 0
		return
	}
	m.loopDepth++
	defer func() { m.loopDepth-- }()
	for ; n > 0; n-- {
		m.eval(body, src)
		if !m.nextIteration() {
			return
		}
	}
}

// Probe the command position before rewriting a header. A matching string
// in a comment, quoted word or here-document is never a command.
var repeatHeader = regexp.MustCompile(`repeat[ \t]+(?:\$\{[a-zA-Z_][a-zA-Z_0-9]*\}|\$\(\([-+*/%0-9a-zA-Z_ $]+\)\)|[-+*/%0-9a-zA-Z_#$]+|"[-+*/%0-9a-zA-Z_ $]+"|'[-+*/%0-9a-zA-Z_]+')([ \t]*;?[ \t]*)`)
var repeatCompound = regexp.MustCompile(`^(?:[({]|[a-zA-Z_][a-zA-Z_0-9]*\+?=|(?:for|if|while|until|case|repeat|\[\[)(?:[ \t]|$))`)
var repeatDo = regexp.MustCompile(`^do(?:[ \t]|$)`)

func prepareRepeat(prefix, line string, next func() (string, error)) string {
	for from, tries := 0, 0; tries < 64; tries++ {
		idx := repeatHeader.FindStringSubmatchIndex(line[from:])
		if idx == nil {
			break
		}
		start, end, at := from+idx[0], from+idx[2], from+idx[1]
		from = at
		body := line[at:]
		if at == end && body != "" || !groupStart(prefix+line[:start]) {
			continue
		}
		head := line[start:end]
		before := line[:start]
		// A printed child can already contain the lowered while syntax.
		if strings.HasSuffix(before, "while ") {
			continue
		}
		sep := " "
		if body == "" || strings.HasPrefix(body, "#") {
			if next == nil {
				break
			}
			more, err := next()
			if err != nil {
				break
			}
			body = strings.TrimLeft(more, " \t")
			sep = "\n"
		}
		split := "__rlsh_repeat_body" + head[len("repeat"):]
		switch {
		case repeatDo.MatchString(body):
			before += "while " + head + ";" + sep
		case sep == "\n":
			before += split + " &&" + sep
		case strings.Contains(line[end:at], ";") || repeatCompound.MatchString(body):
			before += split + " && "
		default:
			continue
		}
		if strings.HasPrefix(body, "{") && len(body) > 1 && body[1] != ' ' {
			body = "{ " + body[1:]
		}
		from = len(before)
		line = before + body
	}
	return line
}

// This internal command marks the boundary before a body that needs
// separate parsing. An explicit && after a bare count is a normal list.
func splitRepeatCount(st *syntax.Stmt) *syntax.Word {
	c, ok := st.Cmd.(*syntax.CallExpr)
	if !ok || len(c.Args) != 2 || c.Args[0].Lit() != "__rlsh_repeat_body" || len(c.Assigns) != 0 {
		return nil
	}
	return c.Args[1]
}

// Braces delimit the loop itself. Its redirections and pipeline belong to
// the entire loop. Short unbraced commands instead repeat the whole list.
func normalizeRepeats(list []*syntax.Stmt) {
	for _, stmt := range list {
		syntax.Walk(stmt, func(n syntax.Node) bool {
			st, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			b, ok := st.Cmd.(*syntax.BinaryCmd)
			if !ok || b.Op != syntax.AndStmt {
				return true
			}
			// && and || associate to the left. Keep a preceding test
			// outside the loop, including when its result skips the loop.
			if prev, ok := b.X.Cmd.(*syntax.BinaryCmd); ok && (prev.Op == syntax.AndStmt || prev.Op == syntax.OrStmt) && splitRepeatCount(prev.Y) != nil {
				rest := *b
				rest.X = prev.Y
				b.X, b.Op, b.OpPos = prev.X, prev.Op, prev.OpPos
				b.Y = &syntax.Stmt{Position: rest.X.Pos(), Cmd: &rest}
				return true
			}
			if splitRepeatCount(b.X) == nil {
				return true
			}
			left := b.Y
			for {
				pipe, ok := left.Cmd.(*syntax.BinaryCmd)
				if !ok {
					break
				}
				left = pipe.X
			}
			block, ok := left.Cmd.(*syntax.Block)
			if !ok {
				return true
			}
			c := b.X.Cmd.(*syntax.CallExpr)
			c.Args[0].Parts[0].(*syntax.Lit).Value = "repeat"
			left.Cmd = &syntax.WhileClause{WhilePos: b.X.Pos(), Cond: []*syntax.Stmt{b.X}, DoPos: block.Lbrace, Do: block.Stmts, DonePos: block.Rbrace}
			left.Position = b.X.Pos()
			st.Cmd = b.Y.Cmd
			st.Redirs = b.Y.Redirs
			return true
		})
	}
}

// Inspect parsed calls so quoted text, arguments and here-documents
// cannot trigger the restriction. The long form has a synthetic while
// condition and braced forms use a split count before the block.
func checkRepeatForms(list []*syntax.Stmt, src string) error {
	var err error
	long := make(map[*syntax.Stmt]bool)
	for _, stmt := range list {
		syntax.Walk(stmt, func(n syntax.Node) bool {
			if err != nil {
				return false
			}
			st, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			switch c := st.Cmd.(type) {
			case *syntax.WhileClause:
				if len(c.Cond) == 1 {
					if count, body := repeatBody(c.Cond[0], src); count != nil && body == nil {
						long[c.Cond[0]] = true
					}
				}
			case *syntax.BinaryCmd:
				if c.Op == syntax.AndStmt && splitRepeatCount(c.X) != nil {
					at := int(c.Y.Pos().Offset())
					if at < len(src) && src[at] != '{' {
						err = repeatToken(src, at)
					}
				}
			case *syntax.CallExpr:
				if count, body := repeatBody(st, src); count != nil && !long[st] {
					at := int(count.Pos().Offset())
					if body != nil {
						at = int(body.Pos().Offset())
					}
					for _, r := range st.Redirs {
						if pos := int(r.Pos().Offset()); pos > int(count.Pos().Offset()) && (body == nil || pos < at) {
							at = pos
						}
					}
					if at < len(src) {
						err = repeatToken(src, at)
					}
				}
			}
			return err == nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func repeatToken(src string, at int) error {
	token := diagnosticWord(src[at:])
	if strings.HasPrefix(src[at:], "((") {
		if expr, _, ok := strings.Cut(src[at+2:], "))"); ok {
			token = expr
		}
	}
	return loopToken(src, at, token)
}
