package main

import (
	"fmt"
	"mvdan.cc/sh/v3/syntax"
	"slices"
	"strings"
)

// Zsh lists operators in this order, including the KSH_GLOB forms.
var patternOperators = []string{"|", "~", "(", "?", "*", "[", "<", "^", "#", "?(", "*(", "+(", "!(", "\\!(", "@("}

type patternMask uint16

func (m *machine) patternNames(disabled bool) []string {
	var names []string
	for i, name := range patternOperators {
		if (m.extra.disabledPatterns&(1<<i) != 0) == disabled {
			names = append(names, name)
		}
	}
	return names
}

func (m *machine) changePatterns(cmd string, args []string) int {
	disable := cmd == "disable"
	if len(args) == 0 {
		names := m.patternNames(disable)
		for i, name := range names {
			names[i] = "'" + name + "'"
		}
		if len(names) > 0 {
			fmt.Println(strings.Join(names, " "))
		}
		return 0
	}
	for _, name := range args {
		i := slices.Index(patternOperators, name)
		if i < 0 {
			m.reportCommandError(cmd, fmt.Errorf("invalid pattern: %s", name))
			if !m.tty {
				m.done = true
			}
			return 1
		}
		if disable {
			m.extra.disabledPatterns |= 1 << i
		} else {
			m.extra.disabledPatterns &^= 1 << i
		}
	}
	return 0
}

// Quote disabled operators for both pattern engines. Preserve escapes and
// active character classes, where wildcard characters are ordinary data.
func (o optionState) quotePattern(s string) string {
	mask := o.disabledPatterns
	if mask == 0 && !o.shGlob {
		return s
	}
	var out strings.Builder
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		index := slices.Index(patternOperators, s[i:i+1])
		// SH_GLOB also quotes closing delimiters. Keep this independent
		// of disable -p so toggling the option preserves explicit masks.
		if (o.shGlob && strings.IndexByte("()<>", s[i]) >= 0) || (index >= 0 && mask&(1<<index) != 0) {
			out.WriteString(s[start:i])
			out.WriteByte('\\')
			start = i
		} else if s[i] == '[' {
			if j := strings.IndexByte(s[i+1:], ']'); j >= 0 {
				i += j + 1
			}
		}
	}
	if start == 0 && out.Len() == 0 {
		return s
	}
	out.WriteString(s[start:])
	return out.String()
}

func (o optionState) globWord(w *syntax.Word) *syntax.Word {
	if o.disabledPatterns == 0 && !o.shGlob {
		return w
	}
	copyWord := *w
	copyWord.Parts = slices.Clone(w.Parts)
	for i, p := range w.Parts {
		if lit, ok := p.(*syntax.Lit); ok {
			c := *lit
			c.Value = o.quotePattern(c.Value)
			copyWord.Parts[i] = &c
		}
	}
	return &copyWord
}

func (env wordEnv) compilePattern(expr string) (zMatcher, error) {
	return env.compilePathPattern(env.opts.quotePattern(expr), env.opts.extendedGlob, false)
}

func (o optionState) compilePattern(expr string) (zMatcher, error) {
	return compileZPattern(o.quotePattern(expr), o.extendedGlob)
}

func patternHasOperators(expr string, extended bool) bool {
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '\\':
			i++
		case '<':
			if numericPattern.MatchString(expr[i:]) {
				return true
			}
		case '*', '?', '[', '(', '|':
			return true
		case '^', '#':
			if extended {
				return true
			}
		}
	}
	return false
}
