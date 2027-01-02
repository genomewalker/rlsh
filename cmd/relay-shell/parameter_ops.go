package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Recognize the comma only on reads. A range is never an arithmetic
// expression to evaluate or a valid index for a sparse write.
func readIndex(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	return indexText(cfg, expr, true)
}

func indexText(cfg *expand.Config, expr syntax.ArithmExpr, direct bool) (string, error) {
	// Text subscripts outside direct parameter syntax support only
	// a standalone counter. Never enable updates within a stored range.
	if u, ok := expr.(*syntax.UnaryArithm); ok && arithmeticWrite(u) {
		direct = true
	}
	bound := func(x syntax.ArithmExpr) (string, error) {
		n, err := evalIndex(cfg, x, 0, direct, parameterIndex)
		return strconv.Itoa(n.integer()), err
	}
	if w, ok := expr.(*syntax.Word); ok && (w.Lit() == "@" || w.Lit() == "*") {
		return w.Lit(), nil
	}
	pair, ok := expr.(*syntax.BinaryArithm)
	if !ok || pair.Op.String() != "," {
		value, err := bound(expr)
		if err == errZeroPowerIndex {
			return "0", nil
		}
		return value, err
	}
	left, err := bound(pair.X)
	if err != nil {
		return "", err
	}
	right, err := bound(pair.Y)
	return left + "," + right, err
}

// Cut the original string so malformed bytes survive character selection.
func scalarSlice(s string, start, end int, bytes bool) string {
	_, rest := padCut(s, start, bytes)
	value, _ := padCut(rest, end-start, bytes)
	return value
}

func subsequence(values []string, scalar, bytes bool, count, start, end int) ([]string, int) {
	start = min(max(0, start), count)
	end = min(max(start, end), count)
	if scalar {
		return []string{scalarSlice(values[0], start, end, bytes)}, end - start
	}
	return values[start:end], end - start
}

// A positional array starts at argument 1. Only an explicit zero offset
// includes $0, even when a negative offset clamps to the first argument.
// Strings and ordinary arrays always use zero-based offsets.
func sliceParameter(cfg *expand.Config, s *syntax.Slice, list []string, count int, scalar, bytes, positional bool) ([]string, int, error) {
	number := func(expr syntax.ArithmExpr) (int, error) {
		if expr == nil {
			return 0, nil
		}
		expr, err := orderArithmetic(expr, 0, &boundExpansion{cfg, sliceArithmetic}, useCPrecedences(cfg))
		if err != nil {
			return 0, err
		}
		v, err := evalIndex(cfg, expr, 0, false, sliceIndex)
		// Clamp positive infinity before adding the offset and length.
		return min(sliceInteger(v), math.MaxInt32), err
	}
	start, err := number(s.Offset)
	if err != nil {
		return nil, 0, err
	}
	switch {
	case start < 0:
		start = max(0, count+start)
	case positional && start == 0:
		list = append([]string{cfg.Env.Get("0").Str}, list...)
		count++
	case positional:
		start--
	}
	end := count
	if s.Length != nil {
		length, err := number(s.Length)
		if err != nil {
			return nil, 0, err
		}
		end = start + length
		if length == math.MinInt {
			// Zsh reports the narrowed endpoint at offset zero. For
			// later offsets the remaining text is selected.
			if start == 0 {
				return nil, 0, declarationError{"", fmt.Sprintf("substring expression: %d < 0", count)}
			}
			end = count
		} else if length < 0 {
			end = count + length
			if end < start {
				return nil, 0, declarationError{"", fmt.Sprintf("substring expression: %d < %d", end, start)}
			}
		}
	}
	list, count = subsequence(list, scalar, bytes, count, start, end)
	return list, count, nil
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
func transformElements(cfg *expand.Config, p *syntax.ParamExp, flags paramFlags, list []string, mode subjectMode) ([]string, error) {
	var w *syntax.Word
	if p.Repl != nil {
		w = p.Repl.Orig
	} else if removesPattern(p.Exp) {
		w = p.Exp.Word
	} else {
		return nil, errors.New("unsupported parameter operator")
	}
	env, _ := cfg.Env.(wordEnv)
	var expr string
	if w != nil {
		operand, err := patternOperand(cfg, w)
		if err != nil {
			return nil, err
		}
		expr, err = patternText(cfg, operand, true)
		if err != nil {
			return nil, err
		}
	}
	return transformGlob(cfg, env, p, flags, expr, list, mode)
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
			s, active, err := zPattern(cfg, w, env.opts.extendedGlob, true, false)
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
		m, err := env.compilePattern(pattern)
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
