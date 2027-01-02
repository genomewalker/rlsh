package main

import (
	"errors"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// Without an opening parenthesis, ')' ends the pattern even when
// the command immediately follows. In '(x)word', Zsh keeps scanning
// the pattern word and expects another ')' before the branch body.
func caseBodySeparator(item *syntax.CaseItem, src string) error {
	if len(item.Stmts) == 0 || len(item.Patterns) == 0 {
		return nil
	}
	at := int(item.Stmts[0].Pos().Offset())
	first := int(item.Pos().Offset())
	if at <= first || at >= len(src) || src[at-1] != ')' ||
		strings.ContainsRune("<>(", rune(src[at])) ||
		!strings.HasSuffix(strings.TrimRight(src[:first], " \t"), "(") {
		return nil
	}
	next := at + len(diagnosticWord(src[at:]))
	tail := strings.TrimLeft(src[next:], " \t")
	token := diagnosticWord(tail)
	if strings.HasPrefix(tail, "()") {
		token = "()"
	}
	return conditionNear(src, len(src)-len(tail), token)
}

// ;& skips the next pattern test. ;| resumes ordinary pattern matching.
func (m *machine) caseClause(c *syntax.CaseClause, cfg *expand.Config, src string) {
	for _, item := range c.Items {
		if item.Op == syntax.Resume {
			m.fail(errors.New("use ;| to resume case matching"))
			return
		}
	}
	subject, err := arrayLiteral(cfg, c.Word)
	if err != nil {
		m.fail(err)
		return
	}
	forced, ran := false, false
	for _, item := range c.Items {
		if !forced {
			match := false
			for _, word := range item.Patterns {
				matched, err := matchWord(cfg, word, subject)
				if err != nil {
					m.fail(err)
					return
				}
				if matched {
					match = true
					break
				}
			}
			if !match {
				continue
			}
		}
		ran = true
		if len(item.Stmts) == 0 {
			m.status = 0
		}
		m.statements(item.Stmts, src)
		if item.Op == syntax.Break || m.stopList() {
			return
		}
		forced = item.Op == syntax.Fallthrough
	}
	if !ran {
		m.status, m.pipe = 0, nil
	}
}

func matchWord(cfg *expand.Config, w *syntax.Word, subject string) (bool, error) {
	// Expand parameter subscripts before interpreting pattern syntax. A
	// pattern is a single operand, even when an array yields many words.
	w, err := patternOperand(cfg, w)
	if err != nil {
		return false, err
	}
	env, _ := cfg.Env.(wordEnv)
	if expr, active, err := zPattern(cfg, w, env.opts.extendedGlob, true, false); active {
		if err != nil {
			return false, err
		}
		original := subject
		if byteLocale(env) {
			subject, expr = matchBytes(subject), matchBytes(expr)
		}
		m, err := env.compilePattern(expr)
		if err != nil {
			return false, err
		}
		if m.negate || !m.whole && m.captures == 0 {
			return m.matches(subject), nil
		}
		bounds := m.include.FindStringSubmatchIndex(subject)
		if bounds == nil || !m.allowed(subject) {
			return false, nil
		}
		for len(bounds) < 2*(1+m.captures) {
			bounds = append(bounds, -1, -1)
		}
		if len(original) != len(subject) {
			runeOffsets(subject, bounds)
		}
		return storeCaptures(env, original, bounds, m.whole, false)
	}
	pat, err := expand.Pattern(cfg, w)
	if err != nil {
		return false, err
	}
	return caseMatch(env.opts.quotePattern(pat), subject), nil
}

func patternOperand(cfg *expand.Config, w *syntax.Word) (*syntax.Word, error) {
	words, err := arrayWords(cfg, false, w)
	if err != nil {
		return nil, err
	}
	var parts []syntax.WordPart
	for i, word := range words {
		if i > 0 {
			parts = append(parts, &syntax.SglQuoted{Value: " "})
		}
		for _, part := range word.Parts {
			// Only operators in the source are active by default.
			switch part.(type) {
			case *syntax.ParamExp, *syntax.CmdSubst:
				value, err := expand.Document(cfg, &syntax.Word{Parts: []syntax.WordPart{part}})
				if err != nil {
					return nil, err
				}
				part = &syntax.SglQuoted{Value: value}
			}
			parts = append(parts, part)
		}
	}
	return directoryWord(cfg, &syntax.Word{Parts: parts}, false)
}

// Keep braces in parameter data out of brace expansion. Leave
// pattern characters and their escapes for the glob matcher alone.
func appendPatternValue(parts []syntax.WordPart, value string, shGlob bool) []syntax.WordPart {
	start := 0
	quote := func(end int) {
		if end > start {
			parts = append(parts, &syntax.Lit{Value: value[start:end]})
		}
		parts = append(parts, &syntax.SglQuoted{Value: value[end : end+1]})
		start = end + 1
	}
	for i := 0; i < len(value); i++ {
		// SH_GLOB affects how parameter data is tokenized. In source
		// text a pipe can already be an alternation and (N) a qualifier.
		switch value[i] {
		case '\\':
			// A backslash before a disabled operator is itself data.
			if shGlob && i+1 < len(value) && strings.ContainsRune("()|<>", rune(value[i+1])) {
				quote(i)
			}
		case '(', '|':
			if shGlob {
				quote(i)
			}
		case '{', '}', '$', 96:
			quote(i)
		}
	}
	if start < len(value) {
		parts = append(parts, &syntax.Lit{Value: value[start:]})
	}
	return parts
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
