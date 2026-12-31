package main

import (
	"errors"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Recognize the comma only on reads. A range is never an arithmetic
// expression to evaluate or a valid index for a sparse write.
func readIndex(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	// Allow a standalone counter update on reads only. Sparse writes
	// use arrayIndexText directly. The counter must already be numeric.
	if u, ok := expr.(*syntax.UnaryArithm); ok && arithmeticWrite(u) {
		w, ok := u.X.(*syntax.Word)
		if !ok || !namePattern.MatchString(w.Lit()) {
			return "", errIndex
		}
		if _, err := indexNumber(cfg, w, 0); err != nil {
			return "", err
		}
		n, err := expandArithmetic(cfg, u)
		if err != nil {
			return "", err
		}
		return strconv.Itoa(n), nil
	}
	if w, ok := expr.(*syntax.Word); ok && (w.Lit() == "@" || w.Lit() == "*") {
		return w.Lit(), nil
	}
	pair, ok := expr.(*syntax.BinaryArithm)
	if !ok || pair.Op.String() != "," {
		return arrayIndexText(cfg, expr)
	}
	left, err := arrayIndexText(cfg, pair.X)
	if err != nil {
		return "", err
	}
	right, err := arrayIndexText(cfg, pair.Y)
	return left + "," + right, err
}

func subsequence(values []string, scalar bool, count, start, end int) ([]string, int) {
	start = min(max(0, start), count)
	end = min(max(start, end), count)
	if scalar {
		return []string{string([]rune(values[0])[start:end])}, end - start
	}
	return values[start:end], end - start
}

// Colon slices have a zero-based offset and a length. Negative lengths
// count back from the end. Bounds use the same arithmetic as subscripts.
func sliceBounds(cfg *expand.Config, s *syntax.Slice, count int) (int, int, error) {
	number := func(expr syntax.ArithmExpr) (int, error) {
		if expr == nil {
			return 0, nil
		}
		v, err := indexNumber(cfg, expr, 0)
		return int(v), err
	}
	start, err := number(s.Offset)
	if err != nil {
		return 0, 0, err
	}
	if start < 0 {
		start = max(0, count+start)
	}
	if s.Length == nil {
		return start, count, nil
	}
	length, err := number(s.Length)
	if err != nil {
		return 0, 0, err
	}
	if length < 0 {
		return start, count + length, nil
	}
	return start, start + length, nil
}

func removesPattern(e *syntax.Expansion) bool {
	if e != nil {
		switch e.Op {
		case syntax.RemSmallPrefix, syntax.RemLargePrefix, syntax.RemSmallSuffix, syntax.RemLargeSuffix:
			return true
		}
	}
	return false
}

// Keep the expanded pattern fixed across array elements. Capture patterns
// need the original replacement word so it can see each match in turn.
func transformElements(cfg *expand.Config, p *syntax.ParamExp, list []string) ([]string, error) {
	var w *syntax.Word
	if p.Repl != nil {
		w = p.Repl.Orig
	} else if removesPattern(p.Exp) {
		w = p.Exp.Word
	} else {
		return nil, errors.New("unsupported parameter operator")
	}
	var pattern string
	if w != nil {
		operand, err := patternOperand(cfg, w)
		if err != nil {
			return nil, err
		}
		env, _ := cfg.Env.(wordEnv)
		if env.opts.extendedGlob {
			expr, active, err := zPattern(cfg, operand, true, true)
			if err != nil {
				return nil, err
			}
			if active {
				return transformGlob(cfg, env, p, expr, list)
			}
		}
		pattern, err = expand.Pattern(cfg, operand)
		if err != nil {
			return nil, err
		}
	}
	literal := func(s string) *syntax.Word {
		return &syntax.Word{Parts: []syntax.WordPart{&syntax.SglQuoted{Value: s}}}
	}
	op := &syntax.ParamExp{Param: &syntax.Lit{Value: "element"}}
	if p.Repl != nil {
		replacement, err := arrayLiteral(cfg, p.Repl.With)
		if err != nil {
			return nil, err
		}
		op.Repl = &syntax.Replace{All: p.Repl.All, Orig: &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: pattern}}}, With: literal(replacement)}
	} else {
		op.Exp = &syntax.Expansion{Op: p.Exp.Op, Word: literal(pattern)}
	}
	word := &syntax.Word{Parts: []syntax.WordPart{op}}
	out := make([]string, len(list))
	for i, value := range list {
		local := expand.Config{Env: expand.ListEnviron("element=" + value)}
		next, err := expand.Literal(&local, word)
		if err != nil {
			return nil, err
		}
		out[i] = next
	}
	return out, nil
}

// Keep the operator in the name so the syntax printer can reproduce it
// for native children. Ignore colons inside a nested parameter.
func splitFilter(name string) (string, string) {
	if i := strings.LastIndexByte(name, ':'); i > 0 {
		op := name[i:]
		if _, ok := arrayOperand(op); op == ":" || ok {
			return name[:i], op
		}
	}
	return name, ""
}

// Compile one matcher per expansion. In particular, a substitution in
// the pattern must not run again for each array element.
func filterElements(cfg *expand.Config, p *syntax.ParamExp, list []string, op string, keep bool) ([]string, error) {
	var matches func(string) bool
	if op == ":" {
		if p.Exp == nil || p.Exp.Op != syntax.RemSmallPrefix {
			return nil, errors.New("invalid pattern filter")
		}
		env, _ := cfg.Env.(wordEnv)
		var pattern string
		if w := p.Exp.Word; w != nil {
			w, err := patternOperand(cfg, w)
			if err != nil {
				return nil, err
			}
			s, active, err := zPattern(cfg, w, env.opts.extendedGlob, true)
			if err != nil {
				return nil, err
			}
			if !active {
				s, err = expand.Pattern(cfg, w)
				if err != nil {
					return nil, err
				}
			}
			pattern = s
		}
		m, err := compileZPattern(pattern, env.opts.extendedGlob)
		if err != nil {
			return nil, err
		}
		matches = m.matches
	} else {
		other := cfg.Env.Get(op[2:])
		set := make(map[string]bool, len(other.List))
		for _, s := range other.List {
			set[s] = true
		}
		keep = op[1] == '*'
		matches = func(s string) bool { return set[s] }
	}
	var result []string
	for _, s := range list {
		if matches(s) == keep {
			result = append(result, s)
		}
	}
	return result, nil
}

func arrayOperand(op string) (string, bool) {
	if len(op) < 2 || op[0] != ':' {
		return "", false
	}
	switch op[1] {
	case '|', '*':
		return op[2:], namePattern.MatchString(op[2:])
	case '^':
		ref := strings.TrimPrefix(op[2:], "^")
		return ref, ref == "" || namePattern.MatchString(ref)
	}
	return "", false
}

func interleaveIndex(s string) string {
	if len(s) < 3 || s[0] != '[' || s[len(s)-1] != ']' {
		return ""
	}
	index := s[1 : len(s)-1]
	if index == "@" || index == "*" {
		return index
	}
	if _, err := strconv.Atoi(index); err == nil {
		return index
	}
	return ""
}

// Cycle the shorter operand only for :^^. Empty inputs have no elements
// to cycle. Bound the total bytes as well as the number of fields since
// later transforms may copy every occurrence of a repeated value.
func interleave(left, right []string, cycle bool) ([]string, error) {
	n := min(len(left), len(right))
	if cycle {
		if n == 0 {
			if len(left) == 0 {
				return right, nil
			}
			return left, nil
		}
		n = max(len(left), len(right))
	}
	if n > maxArraySize/2 {
		return nil, errors.New("array too large")
	}
	out := make([]string, 0, 2*n)
	remaining := 16 << 20
	for i := 0; i < n; i++ {
		a, b := left[i%len(left)], right[i%len(right)]
		remaining -= len(a) + len(b)
		if remaining < 0 {
			return nil, errors.New("interleaved result too large")
		}
		out = append(out, a, b)
	}
	return out, nil
}
