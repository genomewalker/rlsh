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
	start, kshDepth := 0, 0
	for i := 0; i < len(s); i++ {
		if n := o.kshOperator(s[i:]); n != 0 {
			kshDepth++
			i += n
			continue
		}
		if s[i] == '\\' {
			i++
			continue
		}
		if kshDepth > 0 && s[i] == ')' {
			kshDepth--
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
	return (wordEnv{opts: o}).compilePattern(expr)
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

// Non-interactive Zsh uses the escaped bang operator for either spelling.
func (o optionState) kshOperator(s string) int {
	if !o.kshGlob || len(s) < 2 {
		return 0
	}
	n := 1
	if len(s) >= 3 && s[0] == '\\' && s[2] == '(' && strings.ContainsRune("!@+", rune(s[1])) {
		n = 2
	} else if s[1] != '(' || !strings.ContainsRune("@+?!*", rune(s[0])) {
		return 0
	}
	op := s[n-1 : n+1]
	if op == "!(" {
		op = "\\!("
	}
	if o.disabledPatterns&(1<<slices.Index(patternOperators, op)) != 0 {
		return 0
	}
	return n
}

// Translate KSH_GLOB groups to Zsh groups and postfix repetitions.
// Preserve literal EXTENDED_GLOB characters when the caller disabled it.
func (o optionState) lowerKsh(s string, extended bool) (string, bool, bool) {
	if !strings.Contains(s, "(") {
		return s, extended, false
	}
	var b strings.Builder
	var stack []byte
	negative, changed := false, false
	negations := 0
	wholeNegative := false
	for i := 0; i < len(s); i++ {
		if n := o.kshOperator(s[i:]); n > 0 {
			op := s[i+n-1]
			changed = true
			stack = append(stack, op)
			b.WriteByte('(')
			if op == '!' {
				negative = true
				negations++
				wholeNegative = i == 0
				b.WriteString("^(")
			}
			i += n
			continue
		}
		c := s[i]
		switch c {
		case '\\':
			if i+1 < len(s) {
				b.WriteByte(c)
				i++
				c = s[i]
			}
		case '[':
			if j := globClassEnd(s[i:]); j >= 0 {
				b.WriteString(s[i : i+j+1])
				i += j
				continue
			}
		case '(':
			stack = append(stack, 0)
		case ')':
			if len(stack) > 0 {
				op := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				switch op {
				case '*':
					b.WriteString(")#")
				case '+':
					b.WriteString(")##")
				case '?':
					b.WriteString("|)")
				case '!':
					wholeNegative = wholeNegative && i == len(s)-1
					b.WriteString("))")
				default:
					b.WriteByte(')')
				}
				continue
			}
		case '#', '^', '~':
			if !extended {
				b.WriteByte('\\')
			}
		}
		b.WriteByte(c)
	}
	if !changed {
		return s, extended, false
	}
	// A single whole-pattern complement can use the regex engine
	// directly, without enumerating possible substring boundaries.
	if negations == 1 && wholeNegative && len(stack) == 0 {
		return b.String()[1 : b.Len()-1], true, false
	}
	return b.String(), true, negative
}
