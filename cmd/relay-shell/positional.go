package main

import (
	"errors"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The Bash grammar parses 1=value as a command. Only reparse when the
// first command word starts with a literal decimal assignment. Confirm
// that the placeholder became a name before restoring the original digits.
func maskPositionals(stmts []*syntax.Stmt, src string, names map[int]string) bool {
	before := len(names)
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			call, ok := n.(*syntax.CallExpr)
			if !ok || len(call.Args) == 0 || len(call.Args[0].Parts) == 0 {
				return true
			}
			lit, ok := call.Args[0].Parts[0].(*syntax.Lit)
			if !ok {
				return true
			}
			name := decimalAssignment(lit.Value)
			pos := int(lit.Pos().Offset())
			if name != "" && pos < len(src) && decimalAssignment(src[pos:]) == name {
				names[pos] = name
			}
			return true
		})
	}
	return before != len(names)
}

func positionIndex(name string) (int, error) {
	n, err := strconv.Atoi(name)
	if err != nil || n < 0 || n > maxArraySize {
		return 0, errors.New("invalid or oversized positional index")
	}
	return n, nil
}

func decimalAssignment(src string) string {
	end := 0
	for end < len(src) && src[end] >= '0' && src[end] <= '9' {
		end++
	}
	if strings.HasPrefix(src[end:], "=") || strings.HasPrefix(src[end:], "+=") {
		return src[:end]
	}
	return ""
}

// Bash consumes one digit after $. Join adjacent literal digits only,
// preserving source offsets and the original spelling for child programs.
func joinPositionals(parts []syntax.WordPart, src string) []syntax.WordPart {
	for i := 0; i+1 < len(parts); i++ {
		p, ok := parts[i].(*syntax.ParamExp)
		if !ok || !p.Short || !startsWithDigit(p.Param.Value) {
			continue
		}
		lit, ok := parts[i+1].(*syntax.Lit)
		if !ok || !startsWithDigit(lit.Value) || lit.Pos().Offset() != p.Param.End().Offset() {
			continue
		}
		digits := len(lit.Value) - len(strings.TrimLeft(lit.Value, "0123456789"))
		at := int(lit.Pos().Offset())
		if at+digits > len(src) || src[at:at+digits] != lit.Value[:digits] {
			continue
		}
		end := syntax.NewPos(uint(at+digits), lit.Pos().Line(), lit.Pos().Col()+uint(digits))
		p.Param.Value += lit.Value[:digits]
		p.Param.ValueEnd = end
		if digits == len(lit.Value) {
			parts = append(parts[:i+1], parts[i+2:]...)
		} else {
			lit.ValuePos = end
			lit.Value = lit.Value[digits:]
		}
	}
	return parts
}

// Keep numeric assignments separate from the environment. Expansions in
// the same list see the edited copy. Command operands see the caller.
type positionals struct {
	zero    *string
	args    []string
	changed bool
}

func (p *positionals) update(e *wordEnv, n int, items []string, insert bool) error {
	if n == 0 {
		if len(items) != 1 {
			return errors.New("invalid assignment to $0")
		}
		p.zero = &items[0]
		e.zero = *p.zero
		return nil
	}
	offset := n - 1
	if insert {
		offset++
	}
	tail := min(n, len(e.args))
	length := offset + len(items) + len(e.args) - tail
	if length > maxArraySize {
		return errors.New("oversized positional assignment")
	}
	next := make([]string, length)
	copy(next[:offset], e.args)
	copy(next[offset:], items)
	copy(next[offset+len(items):], e.args[tail:])
	e.liveArgs = nil // staged assignments override the caller’s argv
	e.args = next
	p.args = next
	p.changed = true
	return nil
}

func (p *positionals) apply(m *machine) {
	if p.zero != nil {
		m.zero = *p.zero
	}
	if p.changed {
		m.args = p.args
	}
}

func afterPositionalArray(src string, at int) (int, string) {
	// Limit reparses even if quoted array values resemble assignments.
	input := "_" + src[at+1:]
	tries := 0
	for i, c := range input {
		if c != ')' {
			continue
		}
		next := len(src) - len(strings.TrimLeft(input[i+1:], " \t"))
		name := decimalAssignment(src[next:])
		if name == "" || next == at+i+1 {
			continue
		}
		tries++
		if tries > 8 {
			break
		}
		f, err := syntax.NewParser().Parse(strings.NewReader(input[:i+1]), "")
		if err != nil || len(f.Stmts) != 1 {
			continue
		}
		call, ok := f.Stmts[0].Cmd.(*syntax.CallExpr)
		if ok && len(call.Assigns) == 1 && call.Assigns[0].Array != nil && int(call.Assigns[0].End().Offset()) == i+1 {
			return next, name
		}
	}
	return 0, ""
}
