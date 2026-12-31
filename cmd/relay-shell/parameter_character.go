package main

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// (#) takes numeric data, not shell source. Use the read-only numeric
// evaluator so variables cannot supply commands or arithmetic writes.
func (m *machine) parameterCharacter(raw string, byteMode bool) (string, error) {
	s := strings.Trim(raw, " \t")
	if len(s) > 4096 {
		return "", errInteger
	}
	n := 0
	if s != "" {
		if v, err := integerNumber(s); err == nil {
			n = v
		} else {
			if strings.Trim(s, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_#.+-*/%&|^~<>() \t!=?:,") != "" {
				return "", errInteger
			}
			expr, err := syntax.NewParser().Arithmetic(strings.NewReader(s))
			if err != nil || expr == nil || int(expr.End().Offset()) != len(s) {
				return "", errInteger
			}
			v, err := (numericEvaluator{machine: m}).formatNode(expr, 0)
			if err != nil {
				return "", err
			}
			n = v.integer()
		}
	}
	if byteMode || n < 128 {
		return string([]byte{byte(n)}), nil
	}
	var w unicodeQuote
	w.WriteRune(rune(n))
	return w.String(), nil
}
