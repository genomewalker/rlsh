package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// Recover only literal pattern syntax after a parser error. The parser
// may report the preceding command or comparison operator instead of '('.
var groupArg = regexp.MustCompile("^([a-zA-Z0-9_.-]+|==?|!=)[ \\t]+\\(")

// Scan balanced groups iteratively. Exclude shell quotes, escapes, command
// substitutions and separators even inside a character class. The shell
// parser alone is responsible for those. Leave bare trailing qualifiers
// and empty function parameter lists to their own grammars.
func globGroup(s string, comparison bool) string {
	if !strings.HasPrefix(s, "(") {
		return ""
	}
	depth := 0
	alternative := false
	for i, c := range s {
		switch {
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				g := s[:i+1]
				if i == 1 {
					return ""
				}
				continued := i+1 < len(s) && strings.ContainsRune("#(.?*", rune(s[i+1]))
				if alternative || comparison || continued || g == "(#i)" || g == "(#I)" {
					return g
				}
				return ""
			}
		case c == '|':
			alternative = true
		case groupChar(c):
		default:
			return ""
		}
	}
	return ""
}

// In "case x in (a|b).go)" the Bash grammar treats the first ')'
// as the end of the arm and reports the second one. Recover only a
// literal pattern immediately after an arm boundary, with no whitespace
// or shell operators between the group and the reported terminator.
func caseGroupAt(src string, end int) (int, string) {
	start := strings.LastIndexAny(src[:end], " \t\n;") + 1
	before := strings.TrimRight(src[:start], " \t\n")
	if !strings.HasSuffix(before, " in") && !strings.HasSuffix(before, ";;") {
		return end, ""
	}
	group := globGroup(src[start:end], false)
	if group == "" {
		return end, ""
	}
	for _, c := range src[start+len(group) : end] {
		if !groupChar(c) {
			return end, ""
		}
	}
	return start, group
}

func groupChar(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c >= '0' && c <= '9' || strings.ContainsRune("_.*?-#[]:!", c)
}

func globGroupAt(src string, at int) (int, string) {
	if at >= len(src) {
		return at, ""
	}
	if src[at] == ')' {
		return caseGroupAt(src, at)
	}
	comparison := false
	if src[at] != '(' {
		// Bash reports "foo( must be followed by )" at the command name.
		prefix := groupArg.FindString(src[at:])
		if prefix == "" {
			return at, ""
		}
		comparison = strings.Contains(prefix, "=")
		at += len(prefix) - 1
	}
	if at == 0 || strings.ContainsRune("$;|&<>(\n", rune(src[at-1])) {
		return at, ""
	}
	return at, globGroup(src[at:], comparison)
}

// nativeFieldWords already converted expansion results to quoted data.
// Escape the extra operators here because pattern.QuoteMeta only knows
// about shell wildcards, not Zsh repetition, exclusion and alternation.
func zPattern(cfg *expand.Config, w *syntax.Word, extended, forced bool) (string, bool, error) {
	active, tilde, meta := false, false, forced
	for _, p := range w.Parts {
		switch v := p.(type) {
		case *syntax.Lit:
			s := v.Value
			meta = meta || strings.ContainsAny(s, "*?[")
			tilde = tilde || strings.Contains(s, "~") && !strings.HasPrefix(s, "~/")
			if strings.Contains(s, "(") || extended && strings.ContainsAny(s, "^#") {
				active = true
			}
		case *syntax.ExtGlob:
			active = true
		}
	}
	if !active && !(extended && meta && tilde) {
		return "", false, nil
	}
	var b strings.Builder
	for i, p := range w.Parts {
		switch v := p.(type) {
		case *syntax.Lit:
			if i == 0 && strings.HasPrefix(v.Value, "~/") {
				home, err := expand.Literal(cfg, &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: "~"}}})
				if err != nil {
					return "", true, err
				}
				b.WriteString(escapeZPattern(home))
				b.WriteString(v.Value[1:])
			} else {
				b.WriteString(v.Value)
			}
		case *syntax.ExtGlob:
			s := "(" + v.Pattern.Value + ")"
			if globGroup(s, false) != s || v.Op != syntax.GlobZeroOrMore && v.Op != syntax.GlobZeroOrOne {
				return "", true, fmt.Errorf("unsupported glob group %s", s)
			}
			b.WriteString(v.Op.String()[:1] + s)
		default:
			value, err := expand.Literal(cfg, &syntax.Word{Parts: []syntax.WordPart{p}})
			if err != nil {
				return "", true, err
			}
			b.WriteString(escapeZPattern(value))
		}
	}
	return b.String(), true, nil
}

func escapeZPattern(s string) string {
	var b strings.Builder
	for _, c := range s {
		if strings.ContainsRune("\\*?[]^#~()|", c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

type zMatcher struct {
	include *regexp.Regexp
	negate  bool
	exclude []*regexp.Regexp
}

func (m zMatcher) matches(s string) bool {
	if m.include.MatchString(s) == m.negate {
		return false
	}
	for _, ex := range m.exclude {
		if ex.MatchString(s) {
			return false
		}
	}
	return true
}

// Compile a single path component. Only the operators handled here emit
// regex syntax. The remaining characters are literal, including regex
// punctuation. Separate negative patterns avoid backtracking/lookahead.
func compileZPattern(s string, extended bool) (zMatcher, error) {
	var m zMatcher
	if extended && strings.HasPrefix(s, "^") {
		m.negate = true
		s = s[1:]
	}
	var b strings.Builder
	finish := func() error {
		rx, err := regexp.Compile("(?s)^(?:" + b.String() + ")$")
		if err != nil {
			return err
		}
		if m.include == nil {
			m.include = rx
		} else {
			m.exclude = append(m.exclude, rx)
		}
		b.Reset()
		return nil
	}
	depth := 0
	for len(s) > 0 {
		var atom string
		switch {
		case extended && s[0] == '^' && m.include == nil && !m.negate:
			// For a fixed prefix, foo^bar matches foo* except foobar.
			prefix := b.String()
			rx, err := regexp.Compile("(?s)^(?:" + prefix + ").*$")
			if err != nil {
				return m, err
			}
			m.include = rx
			s = s[1:]
			continue
		case extended && s[0] == '~' && b.Len() > 0 && len(s) > 1:
			if err := finish(); err != nil {
				return m, err
			}
			s = s[1:]
			continue
		case strings.HasPrefix(s, "(#i)") || strings.HasPrefix(s, "(#I)"):
			if !extended {
				return m, fmt.Errorf("case flag requires extendedglob")
			}
			if s[2] == 'i' {
				b.WriteString("(?i)")
			} else {
				b.WriteString("(?-i)")
			}
			s = s[4:]
			continue
		case s[0] == '(':
			depth++
			b.WriteString("(?:")
			s = s[1:]
			continue
		case s[0] == '|' && depth > 0:
			b.WriteByte('|')
			s = s[1:]
			continue
		case s[0] == ')' && depth > 0:
			depth--
			atom = ")"
			s = s[1:]
		case s[0] == '[':
			end := strings.IndexByte(s, ']')
			if end < 1 {
				return m, fmt.Errorf("invalid glob class")
			}
			if strings.HasPrefix(s, "[[:") && len(s) > end+1 && s[end+1] == ']' {
				end++
			}
			expr, err := pattern.Regexp(s[:end+1], pattern.NoGlobStar)
			if err != nil {
				return m, err
			}
			atom = expr
			s = s[end+1:]
		case s[0] == '*':
			atom = ".*"
			s = s[1:]
		case s[0] == '?':
			atom = "."
			s = s[1:]
		case extended && s[0] == '#':
			return m, fmt.Errorf("unexpected glob repetition")
		default:
			if s[0] == '\\' && len(s) > 1 {
				s = s[1:]
			}
			_, n := utf8.DecodeRuneInString(s)
			atom = regexp.QuoteMeta(s[:n])
			s = s[n:]
		}
		if extended && strings.HasPrefix(s, "#") {
			s = s[1:]
			quant := "*"
			if strings.HasPrefix(s, "#") {
				s = s[1:]
				quant = "+"
			}
			if atom == ")" {
				atom += quant
			} else {
				atom = "(?:" + atom + ")" + quant
			}
		}
		b.WriteString(atom)
	}
	err := finish()
	return m, err
}
