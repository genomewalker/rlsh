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

func transformPattern(cfg *expand.Config, w *syntax.Word) (string, error) {
	if w == nil {
		return "", nil
	}
	operand, err := patternOperand(cfg, w)
	if err != nil {
		return "", err
	}
	return expand.Pattern(cfg, operand)
}

// Expand the pattern and replacement once even for a long array. The
// scalar matcher sees only a value and literal operands, never shell code.
func transformElements(cfg *expand.Config, p *syntax.ParamExp, list []string) ([]string, error) {
	literal := func(s string) *syntax.Word {
		return &syntax.Word{Parts: []syntax.WordPart{&syntax.SglQuoted{Value: s}}}
	}
	op := &syntax.ParamExp{Param: &syntax.Lit{Value: "element"}}
	if p.Repl != nil {
		pattern, err := transformPattern(cfg, p.Repl.Orig)
		if err != nil {
			return nil, err
		}
		replacement, err := arrayLiteral(cfg, p.Repl.With)
		if err != nil {
			return nil, err
		}
		op.Repl = &syntax.Replace{All: p.Repl.All, Orig: &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: pattern}}}, With: literal(replacement)}
	} else {
		if !removesPattern(p.Exp) {
			return nil, errors.New("unsupported parameter operator")
		}
		pattern, err := transformPattern(cfg, p.Exp.Word)
		if err != nil {
			return nil, err
		}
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
		if op == ":" || len(op) > 2 && (op[1] == '|' || op[1] == '*') && namePattern.MatchString(op[2:]) {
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
