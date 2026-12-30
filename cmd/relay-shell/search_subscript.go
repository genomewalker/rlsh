package main

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Search subscripts use patterns, not arithmetic. Keep the brackets in
// the parser so the word retains its original position and boundaries.
func searchSubscript(s string) string {
	if len(s) < 5 || s[0] != '[' || s[1] != '(' || s[3] != ')' || !strings.ContainsRune("iIrR", rune(s[2])) {
		return ""
	}
	depth := 0
	for i := 4; i < len(s) && i <= 4096; i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			if depth == 0 {
				return s[1:i]
			}
			depth--
		case '\\':
			i++
			if i >= len(s) || s[i] == '\n' {
				return ""
			}
		case '\n', '\r', '\'', '"', 96, ';', '&', '<', '>', '{', '}':
			return ""
		case '$':
			if i+1 == len(s) || s[i+1] == '(' {
				return ""
			}
		}
	}
	return ""
}

func searchAt(src string, at int) (int, string) {
	// Only repair a parser error within a plausible parameter read.
	// A plain assignment or a standalone glob must not gain this syntax.
	start := max(0, at-4096)
	open := strings.LastIndex(src[start:at+1], "[(")
	if strings.HasPrefix(src[at:], "[(") {
		open = at - start
	}
	if open < 0 {
		return 0, ""
	}
	open += start
	i := open
	for i > start && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789", rune(src[i-1])) {
		i--
	}
	if i == 0 || !strings.ContainsRune("$#{})+", rune(src[i-1])) {
		return 0, ""
	}
	sub := searchSubscript(src[open:])
	if sub == "" || at > open+len(sub)+1 {
		return 0, ""
	}
	return open + 1, sub
}

// A named pattern contributes pattern text, never shell source.
func searchPattern(cfg *expand.Config, p *syntax.ParamExp, raw string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(raw); {
		if raw[i] == '\\' && i+1 < len(raw) {
			b.WriteString(raw[i : i+2])
			i += 2
			continue
		}
		if raw[i] != '$' {
			b.WriteByte(raw[i])
			i++
			continue
		}
		i++
		start := i
		for i < len(raw) && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789", rune(raw[i])) {
			i++
		}
		if !namePattern.MatchString(raw[start:i]) && (i == start || strings.Trim(raw[start:i], "0123456789") != "") {
			return "", errIndex
		}
		v := cfg.Env.Get(raw[start:i])
		if !v.IsSet() && cfg.NoUnset {
			return "", expand.UnsetParameterError{Node: p, Message: "unbound search pattern"}
		}
		if b.Len()+len(v.Str) > 1<<20 {
			return "", errIndex
		}
		b.WriteString(v.Str)
	}
	return b.String(), nil
}

// Associative i/I match keys, r/R match values. Uppercase
// requests all matches. Use the same key order as ordinary expansion.
func searchAssoc(cfg *expand.Config, p *syntax.ParamExp, table map[string]string, sub string) ([]string, error) {
	pat, err := searchPattern(cfg, p, sub[3:])
	if err != nil {
		return nil, err
	}
	env, _ := cfg.Env.(wordEnv)
	matcher, err := compileZPattern(pat, env.opts.extendedGlob)
	if err != nil {
		return nil, err
	}
	var values []string
	for _, key := range (paramFlags{opts: "k"}).entries(table) {
		value := key
		if sub[1] == 'r' || sub[1] == 'R' {
			value = table[key]
		}
		if matcher.matches(value) {
			values = append(values, value)
			if sub[1] == 'r' || sub[1] == 'i' {
				break
			}
		}
	}
	return values, nil
}

func searchValue(cfg *expand.Config, p *syntax.ParamExp, v expand.Variable, sub string) (string, bool, error) {
	pat, err := searchPattern(cfg, p, sub[3:])
	if err != nil {
		return "", false, err
	}
	last := sub[1] == 'I' || sub[1] == 'R'
	index := sub[1] == 'I' || sub[1] == 'i'
	if !v.IsSet() {
		return "", false, nil
	}
	pos, size := -1, len(v.List)
	var value string
	if v.Kind == expand.Indexed {
		env, _ := cfg.Env.(wordEnv)
		matcher, err := compileZPattern(pat, env.opts.extendedGlob)
		if err != nil {
			return "", false, err
		}
		for j := 0; j < size; j++ {
			i := j
			if last {
				i = size - 1 - j
			}
			if matcher.matches(v.List[i]) {
				pos, value = i, v.List[i]
				break
			}
		}
	} else {
		// Scalars search for a substring and return the starting character.
		// Don't scan each suffix with a regexp (quadratic on long strings).
		if strings.ContainsAny(pat, "*?[]()^~#|\\") {
			return "", false, errors.New("unsupported search subscript")
		}
		size = utf8.RuneCountInString(v.Str)
		at := strings.Index(v.Str, pat)
		if last {
			at = strings.LastIndex(v.Str, pat)
		}
		if at >= 0 {
			pos = utf8.RuneCountInString(v.Str[:at])
			_, n := utf8.DecodeRuneInString(v.Str[at:])
			value = v.Str[at : at+n]
		}
	}
	if index {
		if pos < 0 && !last {
			pos = size
		}
		return strconv.Itoa(pos + 1), true, nil
	}
	return value, pos >= 0, nil
}
