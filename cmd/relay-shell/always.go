package main

import (
	"errors"
	"mvdan.cc/sh/v3/syntax"
)

// Represent a try/always pair as a pipe with no operator position.
// A parsed pipe always has a position. Both arms remain visible to
// syntax.Walk, including alias expansion and source line tracking.
func isAlways(b *syntax.BinaryCmd) bool {
	return b.Op == syntax.Pipe && b.OpPos == (syntax.Pos{})
}

func restoreAlways(list []*syntax.Stmt, positions map[int]bool) error {
	invalid := errors.New("invalid always block")
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			s, ok := n.(*syntax.Stmt)
			if !ok {
				return true
			}
			b, ok := s.Cmd.(*syntax.BinaryCmd)
			if !ok || b.Op != syntax.Pipe || !positions[int(b.OpPos.Offset())] {
				return true
			}
			// Pipes associate to the left. Bind cleanup to just the last
			// stage, leaving earlier producers in the outer pipeline.
			left := b.X
			prior, pipe := left.Cmd.(*syntax.BinaryCmd)
			if pipe && (prior.Op == syntax.Pipe || prior.Op == syntax.PipeAll) {
				if positions[int(prior.OpPos.Offset())] || isAlways(prior) {
					return false
				}
				left = prior.Y
			}
			if _, ok := left.Cmd.(*syntax.Block); !ok || len(left.Redirs) > 0 {
				return false
			}
			if _, ok := b.Y.Cmd.(*syntax.Block); !ok {
				return false
			}
			delete(positions, int(b.OpPos.Offset()))
			b.OpPos = syntax.Pos{}
			if left != b.X {
				s.Cmd = prior
				prior.Y = &syntax.Stmt{Position: left.Pos(), Cmd: b}
				s = prior.Y
				b.X = left
			}
			s.Redirs, b.Y.Redirs = b.Y.Redirs, nil
			return true
		})
	}
	if len(positions) != 0 {
		return invalid
	}
	return nil
}

func (m *machine) tryAlways(b *syntax.BinaryCmd, src string) {
	m.tryDepth++
	if len(b.X.Cmd.(*syntax.Block).Stmts) == 0 {
		m.status, m.pipe = 0, nil
	}
	m.eval(b.X, src)
	m.tryDepth--
	if m.done || m.exitAfterError {
		return
	}
	// Suspend non-local flow while the cleanup runs. An explicit exit
	// in either arm terminates execution. Ordinary cleanup status is ignored.
	status, jump := m.status, m.jump
	target := m.returnTarget()
	returning := target != nil && *target
	if returning {
		*target = false
	}
	m.jump = loopJump{}
	interrupted, conditionFailed := m.interrupted, m.conditionFailed
	m.interrupted, m.conditionFailed = false, false
	if m.vars == nil {
		m.vars = make(map[string]string)
	}
	for _, name := range []string{"TRY_BLOCK_ERROR", "TRY_BLOCK_INTERRUPT"} {
		old, set := m.vars[name]
		defer func() {
			if set {
				m.vars[name] = old
			} else {
				delete(m.vars, name)
			}
		}()
		m.vars[name] = "0"
	}
	if interrupted && (status == 130 || status == 131) {
		m.vars["TRY_BLOCK_INTERRUPT"] = "1"
	} else if interrupted {
		m.vars["TRY_BLOCK_ERROR"] = "1"
	}
	m.eval(b.Y, src)
	if m.done || m.exitAfterError {
		return
	}
	// Cleanup sees the failing command's own status. The compound
	// command still fails on an error, even if cleanup clears it.
	if interrupted && status == 0 {
		status = 1
	}
	m.status, m.pipe = status, nil
	if returning {
		*target = true
	}
	if jump.target != 0 {
		m.jump = jump
	}
	if conditionFailed && m.vars["TRY_BLOCK_ERROR"] != "0" {
		m.conditionFailed = true
	}
	m.interrupted = m.interrupted || m.vars["TRY_BLOCK_ERROR"] != "0" || m.vars["TRY_BLOCK_INTERRUPT"] != "0"
}
