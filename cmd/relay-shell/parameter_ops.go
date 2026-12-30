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
func readIndex(expr syntax.ArithmExpr) (string, error) {
	pair, ok := expr.(*syntax.BinaryArithm)
	if !ok || pair.Op.String() != "," {
		return arrayIndexText(expr)
	}
	left, err := arrayIndexText(pair.X)
	if err != nil {
		return "", err
	}
	right, err := arrayIndexText(pair.Y)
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
// count back from the end. Only accept simple, bounded references.
func sliceBounds(env expand.Environ, s *syntax.Slice, count int) (int, int, error) {
	number := func(expr syntax.ArithmExpr) (int, error) {
		if expr == nil {
			return 0, nil
		}
		raw, err := arrayIndexText(expr)
		if err != nil {
			return 0, err
		}
		key := strings.TrimLeft(raw, "+-")
		if namePattern.MatchString(key) {
			raw = strings.TrimSuffix(raw, key) + env.Get(key).Str
		}
		v, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return 0, errors.New("invalid slice bound")
		}
		return int(v), nil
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

// Expand the pattern and replacement once even for a long array. The
// scalar matcher sees only a value and literal operands, never shell code.
func transformElements(cfg *expand.Config, p *syntax.ParamExp, list []string) ([]string, error) {
	literal := func(s string) *syntax.Word {
		return &syntax.Word{Parts: []syntax.WordPart{&syntax.SglQuoted{Value: s}}}
	}
	op := &syntax.ParamExp{Param: &syntax.Lit{Value: "element"}}
	if p.Repl != nil {
		pattern, err := expand.Pattern(cfg, p.Repl.Orig)
		if err != nil {
			return nil, err
		}
		replacement, err := arrayLiteral(cfg, p.Repl.With)
		if err != nil {
			return nil, err
		}
		op.Repl = &syntax.Replace{All: p.Repl.All, Orig: &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: pattern}}}, With: literal(replacement)}
	} else {
		switch p.Exp.Op {
		case syntax.RemSmallPrefix, syntax.RemLargePrefix, syntax.RemSmallSuffix, syntax.RemLargeSuffix:
		default:
			return nil, errors.New("unsupported parameter operator")
		}
		pattern, err := arrayLiteral(cfg, p.Exp.Word)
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
