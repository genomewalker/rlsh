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
	return flaggedSubscript(s, "iIrR")
}

func flaggedSubscript(s, flags string) string {
	if len(s) < 5 || s[0] != '[' || s[1] != '(' || s[3] != ')' || !strings.ContainsRune(flags, rune(s[2])) {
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
	for _, key := range (paramFlags{opts: "k"}).entries(env, p.Param.Value, table) {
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
		subject := v.Str
		bytes := byteLocale(cfg.Env)
		if bytes {
			subject, pat = searchBytes(subject), searchBytes(pat)
		}
		size = utf8.RuneCountInString(subject)
		at := -1
		if strings.ContainsAny(pat, "*?[]()^~#|"+string(rune(92))) {
			// A greedy prefix chooses the rightmost possible start, even
			// when matches overlap. Search once instead of testing every suffix.
			env, _ := cfg.Env.(wordEnv)
			prefix := ""
			if last {
				prefix = "^.*"
			}
			m, err := compilePatternExpr(pat, env.opts.extendedGlob, false, prefix+"(", ")")
			if err != nil {
				return "", false, err
			}
			if m.negate || len(m.exclude) > 0 {
				return "", false, errors.New("unsupported search subscript")
			}
			if match := m.include.FindStringSubmatchIndex(subject); len(match) >= 4 {
				at = match[2]
			}
		} else if last {
			at = strings.LastIndex(subject, pat)
		} else {
			at = strings.Index(subject, pat)
		}
		if at >= 0 {
			pos = utf8.RuneCountInString(subject[:at])
			_, n := utf8.DecodeRuneInString(subject[at:])
			if bytes {
				if pos < len(v.Str) {
					value = v.Str[pos : pos+1]
				}
			} else {
				value = subject[at : at+n]
			}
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

// Only recover a direct NAME[(flag)pattern]= or +=. The caller also
// verifies an exact assignment node after reparsing the masked pattern.
func assignmentSearchAt(src string, at int) (int, string) {
	start := max(0, at-4096)
	// A pattern containing a parameter may be reported at the start of
	// the assignment name. Include the rest of that identifier.
	end := at
	for end < len(src) && end-at < 4096 && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789", rune(src[end])) {
		end++
	}
	open := strings.LastIndex(src[start:min(len(src), end+2)], "[(")
	if open < 0 {
		return 0, ""
	}
	open += start
	i := open
	for i > start && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789", rune(src[i-1])) {
		i--
	}
	if !namePattern.MatchString(src[i:open]) {
		return 0, ""
	}
	sub := flaggedSubscript(src[open:], "iIrRkKew")
	if sub == "" || at < i || at > open+len(sub)+2 {
		return 0, ""
	}
	tail := src[open+len(sub)+2:]
	if !strings.HasPrefix(tail, "=") && !strings.HasPrefix(tail, "+=") {
		return 0, ""
	}
	return open + 1, sub
}

func assignmentSearch(a *syntax.Assign) string {
	if w, ok := a.Index.(*syntax.Word); ok {
		if lit := w.Lit(); strings.HasPrefix(lit, "(") && flaggedSubscript("["+lit+"]", "iIrRkKew") == lit {
			return lit
		}
	}
	return ""
}

// For indexed writes both value searches and index searches select
// the matching position. A failed backward value search cannot assign.
func searchPosition(cfg *expand.Config, a *syntax.Assign, v expand.Variable, sub string) (string, error) {
	p := &syntax.ParamExp{Param: a.Name}
	if sub[1] == 'e' || sub[1] == 'w' {
		v, err := searchPattern(cfg, p, sub[3:])
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(v, "*") && namePattern.MatchString(strings.TrimSuffix(v, "*")) {
			return "", declarationError{"", "bad math expression: operand expected at end of string"}
		}
		n, err := indexNumber(cfg, &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: v}}}, 0)
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "", invalidScalarIndex(a.Name.Value)
		}
		return strconv.FormatInt(n, 10), nil
	}
	flag := "i"
	if strings.ContainsRune("IRK", rune(sub[1])) {
		flag = "I"
	}
	pattern := sub[3:]
	idx, _, err := searchValue(cfg, p, v, "("+flag+")"+pattern)
	if err != nil {
		return "", err
	}
	if idx == "0" && sub[1] != 'I' {
		return "", invalidScalarIndex(a.Name.Value)
	}
	return idx, nil
}

func assocWriteKey(cfg *expand.Config, a *syntax.Assign) (string, error) {
	sub := assignmentSearch(a)
	if sub == "" {
		w, ok := a.Index.(*syntax.Word)
		if !ok || (w.Lit() != "@" && w.Lit() != "*") {
			return assocKey(cfg, a.Index)
		}
	} else {
		p := &syntax.ParamExp{Param: a.Name}
		pat, err := searchPattern(cfg, p, sub[3:])
		if err != nil {
			return "", err
		}
		switch sub[1] {
		case 'e', 'w':
			return pat, nil
		case 'r', 'i', 'k':
			env, _ := cfg.Env.(wordEnv)
			matched := false
			if sub[1] == 'k' {
				// Keys are patterns in a reverse lookup.
				for key := range cfg.Env.Get(a.Name.Value).Map {
					matcher, e := compileZPattern(key, env.opts.extendedGlob)
					if e == nil && matcher.matches(pat) {
						matched = true
						break
					}
				}
			} else {
				matcher, e := compileZPattern(pat, env.opts.extendedGlob)
				if e != nil {
					return "", e
				}
				for key, val := range cfg.Env.Get(a.Name.Value).Map {
					if sub[1] == 'r' {
						key = val
					}
					if matcher.matches(key) {
						matched = true
						break
					}
				}
			}
			if !matched {
				return "", declarationError{"", a.Name.Value + ": attempt to set associative array to scalar"}
			}
		}
	}
	return "", declarationError{"", a.Name.Value + ": attempt to set slice of associative array"}
}

// Go regular expressions consume runes. In the C locale each byte,
// including an invalid UTF-8 byte, occupies one position in both operands.
func searchBytes(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < utf8.RuneSelf {
			continue
		}
		var b strings.Builder
		b.Grow(len(s))
		b.WriteString(s[:i])
		for ; i < len(s); i++ {
			b.WriteRune(rune(s[i]))
		}
		return b.String()
	}
	return s
}
