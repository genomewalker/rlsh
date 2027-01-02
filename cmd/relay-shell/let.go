package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

func maskLet(src string, stmts []*syntax.Stmt, err error, masks, groups map[int]string) bool {
	changed := false
	mark := func(at int) {
		if at >= 0 && at+3 <= len(src) && src[at:at+3] == "let" && masks[at] == "" {
			masks[at] = "let"
			groups[at] = "let"
			changed = true
		}
	}
	if e, ok := err.(syntax.ParseError); ok {
		at := int(e.Pos.Offset())
		// The arithmetic lexer splits |& before returning the let
		// clause. Recover command positions from the prefix only.
		if e.Text == "| must be followed by a statement" && at < len(src) && strings.HasPrefix(src[at:], "|&") {
			f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(src[:at]), "")
			stmts = f.Stmts
		}
		if e.Text == "\"let\" must be followed by an expression" {
			mark(at)
		}
		if e.Text == "-- must be followed by a literal" && at <= len(src) {
			end := len(strings.TrimRight(src[:at], " \t"))
			if end >= 3 && (end == 3 || strings.ContainsRune(";|& \t\n", rune(src[end-4]))) {
				mark(end - 3)
			}
		}
	}
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			if clause, ok := n.(*syntax.LetClause); ok {
				mark(int(clause.Let.Offset()))
			}
			return true
		})
	}
	return changed
}

func (m *machine) let(args []string) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return errors.New("not enough arguments")
	}
	env := wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc, opts: m.options()}
	for i, arg := range args {
		n, err := m.letArgument(env, strings.TrimLeft(arg, " \t\n"))
		if errors.Is(err, errLetCharacter) {
			if i+1 < len(args) {
				m.status = 1
				return nil
			}
			err = nil
		}
		switch err.(type) {
		case readonlyError, invalidScalarIndex:
			m.reportCommandError("", err)
			m.status = 1
			return nil
		}
		if arithmeticDiagnostic(err) {
			// let reports arithmetic errors without interrupting the command list.
			m.reportCommandError("", err)
			m.status = 1
			m.checkFailure()
			return nil
		}
		if err != nil {
			m.fail(err)
			return nil
		}
		m.status = 0
		if n.number() == 0 {
			m.status = 1
		}
	}
	return nil
}

// An illegal character ends the expression but lets the completed
// prefix determine the status if this was the last argument.
var errLetCharacter = errors.New("illegal character in let")

// An illegal delimiter ends an expression, but a second operand
// interrupts it before pending operations can be applied.
func (m *machine) letArgument(env wordEnv, s string) (formatValue, error) {
	if len(s) > 4096 {
		return formatValue{}, errInteger
	}
	if strings.Contains(s, "(") && strings.Trim(s, mathChars) == "" {
		calls := mathCalls{}
		if calls.scan(s, 0) {
			buf := []byte(s)
			calls.apply(buf)
			expr, err := parseLet(string(buf))
			if err == nil {
				calls.restore(expr)
				if len(calls) == 0 {
					cfg := &expand.Config{Env: arithmeticEnv{env, m, new(int)}}
					return m.arithmeticNumber(cfg, expr)
				}
			}
		}
	}
	at := letBoundary(s)
	if at == len(s) {
		return m.letTokens(env, strings.TrimSpace(s))
	}
	prefix := strings.TrimSpace(s[:at])
	tail := s[at:]
	switch tail[0] {
	case '+', '-':
		// A second postfix operator sees the value of the first.
		if _, err := m.letTokens(env, prefix); err != nil {
			return formatValue{}, err
		}
		return formatValue{}, errors.New("bad math expression: lvalue required")
	case ';', '@', '\\', ']', ')':
		incomplete := prefix != "" && strings.ContainsAny(prefix[len(prefix)-1:], "+-*/%!&|^~") && !postfixOperator(prefix)
		if incomplete || (prefix == "" && tail[0] == ')') {
			return formatValue{}, fmt.Errorf("bad math expression: operand expected at %c%s'", 96, tail)
		}
		n, err := m.letTokens(env, prefix)
		if err != nil {
			return n, err
		}
		if tail[0] == ')' {
			return formatValue{}, errors.New("bad math expression: unexpected ')'")
		}
		m.reportCommandError("", fmt.Errorf("bad math expression: illegal character: %c", tail[0]))
		return n, errLetCharacter
	}
	expr, err := parseLet(closeLetPrefix(prefix))
	if err != nil && postfixOperator(prefix) {
		prefix = strings.TrimSpace(prefix[:len(prefix)-2])
		expr, err = parseLet(closeLetPrefix(prefix))
	}
	if err != nil {
		return m.letTokens(env, strings.TrimSpace(s))
	}
	return formatValue{}, m.missingOperator(env, expr, len(prefix), tail)
}

func postfixOperator(s string) bool {
	return strings.HasSuffix(s, "++") || strings.HasSuffix(s, "--")
}

// Locate adjacent operands and unmatched closing delimiters. Leave
// dollar tokens to letTokens, which handles their special PID meaning.
func letBoundary(s string) int {
	const word = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_"
	var end, parens, brackets int
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case strings.ContainsRune(" \t\n", rune(c)):
			continue
		case c == '$':
			return len(s)
		case strings.ContainsRune(";@\\", rune(c)):
			return i
		case strings.ContainsRune(word, rune(c)) || c == '(':
			if end > 0 && (i > end || c == '(' || strings.ContainsRune(")]+-", rune(s[end-1]))) {
				return i
			}
			if c == '(' {
				parens++
				end = 0
			} else {
				end = i + 1
			}
		case c == '[':
			brackets++
			end = 0
		case c == ')' || c == ']':
			if c == ')' {
				parens--
			} else {
				brackets--
			}
			if parens < 0 || brackets < 0 {
				return i
			}
			end = i + 1
		case end > 0 && (c == '+' || c == '-') && i+1 < len(s) && s[i+1] == c:
			if postfixOperator(s[:end]) {
				return i
			}
			i++
			end = i + 1
		default:
			end = 0
		}
	}
	return len(s)
}

// A quoted dollar reaches let as an arithmetic token denoting the
// shell PID. Never pass it (or the text of a substitution) to the parser.
func (m *machine) letTokens(env wordEnv, s string) (formatValue, error) {
	if !strings.Contains(s, "$") {
		return letNumber(m, env, s)
	}
	var b strings.Builder
	pid := strconv.Itoa(m.shellPID)
	for {
		head, rest, found := strings.Cut(s, "$")
		b.WriteString(head)
		if !found {
			break
		}
		left := strings.TrimRight(b.String(), " \t")
		tail := strings.TrimLeft(rest, " \t")
		switch {
		case left != "" && strings.ContainsAny(left[len(left)-1:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_)]"):
			tail = "$" + rest
		case strings.HasPrefix(tail, "{") || strings.HasPrefix(tail, "`"):
			b.WriteString(pid)
			m.reportCommandError("", fmt.Errorf("bad math expression: illegal character: %c", tail[0]))
			n, err := letNumber(m, env, b.String())
			if err != nil {
				return n, err
			}
			return n, errLetCharacter
		case strings.HasPrefix(tail, "++") || strings.HasPrefix(tail, "--"):
			return formatValue{}, errors.New("bad math expression: lvalue required")
		case strings.HasPrefix(tail, "["):
			return formatValue{}, errors.New("bad base syntax")
		case tail == ".":
			return formatValue{}, errors.New("bad floating point constant")
		case tail == "" || strings.ContainsAny(tail[:1], "+-*/%&|^<>=?:,)]") || strings.HasPrefix(tail, "!="):
			b.WriteString(pid)
			s = rest
			continue
		default:
			b.WriteString(pid)
		}
		// Syntax errors still leave completed operations on the left
		// in effect. The pending assignment must not be committed.
		prefix := strings.TrimSpace(b.String())
		expr, _ := parseLet(closeLetPrefix(prefix))
		return formatValue{}, m.missingOperator(env, expr, len(prefix), tail)
	}
	return letNumber(m, env, b.String())
}

func (m *machine) missingOperator(env wordEnv, expr syntax.ArithmExpr, end int, tail string) error {
	if expr != nil {
		cfg := &expand.Config{Env: arithmeticEnv{env, m, new(int)}}
		if err := m.letPrefix(cfg, expr, end); err != nil {
			return err
		}
	}
	return fmt.Errorf("bad math expression: operator expected at %c%s'", 96, mathErrorTail(tail))
}

func mathErrorTail(tail string) string {
	if len(tail) > 10 {
		tail = tail[:10] + "..."
	}
	return clean(tail)
}

// Balance unfinished groups without parsing any of the rejected suffix.
// Synthetic branches are never evaluated.
func closeLetPrefix(s string) string {
	var stack []byte
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(', '?':
			stack = append(stack, s[i])
		case ')', ':':
			if len(stack) == 0 {
				return s
			}
			stack = stack[:len(stack)-1]
		}
	}
	var b strings.Builder
	b.WriteString(s)
	for i := len(stack) - 1; i >= 0; i-- {
		if stack[i] == '(' {
			b.WriteByte(')')
		} else {
			b.WriteString(":0")
		}
	}
	return b.String()
}

// Follow the path to the incomplete rightmost operand. Evaluate only
// completed siblings, preserving short circuiting and deferred reads.
func (m *machine) letPrefix(cfg *expand.Config, expr syntax.ArithmExpr, end int) error {
	for {
		switch x := expr.(type) {
		case *syntax.BinaryArithm:
			if !arithmeticWrite(x) && !deferredLeft(x) {
				n, err := m.arithmeticNumber(cfg, x.X)
				if err != nil {
					return err
				}
				switch x.Op.String() {
				case "&&":
					if n.number() == 0 {
						return nil
					}
				case "||":
					if n.number() != 0 {
						return nil
					}
				case "?":
					branches, ok := x.Y.(*syntax.BinaryArithm)
					if !ok {
						return nil
					}
					if n.number() != 0 {
						if int(branches.OpPos.Offset()) < end {
							_, err = m.arithmeticNumber(cfg, branches.X)
							return err
						}
						expr = branches.X
					} else {
						if int(branches.OpPos.Offset()) >= end {
							return nil
						}
						expr = branches.Y
					}
					continue
				}
			}
			expr = x.Y
		case *syntax.ParenArithm:
			if int(x.Rparen.Offset()) < end {
				_, err := m.arithmeticNumber(cfg, x.X)
				return err
			}
			expr = x.X
		case *syntax.UnaryArithm:
			expr = x.X
		default:
			return nil
		}
	}
}

func letValue(m *machine, env wordEnv, s string) (int, error) {
	n, err := letNumber(m, env, s)
	return n.integer(), err
}

// Arguments have already undergone shell expansion. Do not execute shell
// substitutions embedded in data supplied by a variable or a quoted word.
func letNumber(m *machine, env wordEnv, s string) (formatValue, error) {
	if s == "" {
		return formatValue{}, nil
	}
	expr, err := parseLet(s)
	if err != nil {
		return formatValue{}, err
	}
	cfg := &expand.Config{Env: arithmeticEnv{env, m, new(int)}}
	return m.arithmeticNumber(cfg, expr)
}

func parseLet(s string) (syntax.ArithmExpr, error) {
	if len(s) > 4096 || strings.Trim(s, mathChars) != "" {
		return nil, errInteger
	}
	expr, err := parseZshArithmetic(s, true)
	if pe, ok := err.(syntax.ParseError); ok && (pe.Text == "++ must follow a name" || pe.Text == "-- must follow a name") {
		return nil, errors.New("bad math expression: lvalue required")
	}
	if err != nil || expr == nil || int(expr.End().Offset()) != len(s) {
		return nil, errors.New("bad math expression: operand expected at end of string")
	}
	return expr, nil
}
