package main

import (
	"errors"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// The subject is expanded once without splitting. Patterns are expanded in
// order only until one matches, so a later substitution never runs early.
// Only ;; is supported: the fallthrough forms are rejected before any part
// of the statement runs.
func (m *machine) caseClause(c *syntax.CaseClause, cfg *expand.Config, src string) {
	for _, item := range c.Items {
		if item.Op != syntax.Break {
			m.fail(errors.New("case supports only ;; (no ;&, ;;& or ;| fallthrough)"))
			return
		}
	}
	subject, err := expand.Literal(cfg, c.Word)
	if err != nil {
		m.fail(err)
		return
	}
	for _, item := range c.Items {
		for _, word := range item.Patterns {
			pat, err := expand.Pattern(cfg, word)
			if err != nil {
				m.fail(err)
				return
			}
			if caseMatch(pat, subject) {
				m.status = 0
				m.statements(item.Stmts, src)
				return
			}
		}
	}
	m.status, m.pipe = 0, nil
}

// A pattern that is not a valid glob, such as a lone "[", matches itself.
func caseMatch(pat, subject string) bool {
	expr, err := pattern.Regexp(pat, pattern.EntireString)
	if err != nil {
		return caseUnescape(pat) == subject
	}
	rx, err := regexp.Compile(expr)
	if err != nil {
		return caseUnescape(pat) == subject
	}
	return rx.MatchString(subject)
}

func caseUnescape(pat string) string {
	var b strings.Builder
	for i := 0; i < len(pat); i++ {
		if pat[i] == '\\' && i+1 < len(pat) {
			i++
		}
		b.WriteByte(pat[i])
	}
	return b.String()
}
