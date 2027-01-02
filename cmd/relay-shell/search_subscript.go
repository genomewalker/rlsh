package main

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The search operand is a pattern. Keep the brackets in
// the parser so the word retains its original position and boundaries.
func searchSubscript(s string) string {
	return flaggedSubscript(s, "iIrRkKew")
}

// A braced associative search can be followed by a numeric selection.
// Mask the intervening brackets as part of the same parser span. Keep
// pattern classes intact and never interpret an expanded value as an index.
func searchSpan(s string) (span, selection string) {
	sub := searchSubscript(s)
	if len(sub) < 3 || sub[0] != '(' || sub[2] != ')' || !strings.ContainsRune("iIrRkK", rune(sub[1])) {
		return sub, ""
	}
	start := len(sub) + 2
	if start >= len(s) || s[start] != '[' || start >= 4096 {
		return sub, ""
	}
	raw, _, closed := strings.Cut(s[start+1:min(len(s), 4097)], "]")
	if !closed {
		return sub, ""
	}
	first, last, pair := strings.Cut(raw, ",")
	if _, err := strconv.Atoi(first); err != nil {
		return sub, ""
	}
	if pair {
		if _, err := strconv.Atoi(last); err != nil {
			return sub, ""
		}
	}
	return s[1 : start+1+len(raw)], raw
}

type searchFlags struct {
	mode          byte
	literal       bool
	nth, begin    int
	from          bool
	pattern       string
	words, custom bool
	separator     string
	unmatchable   bool
}

// Parse the same bounded grammar during syntax recovery and expansion.
// Only evaluate the arithmetic once the expansion environment is available.
func parseSearch(raw, modes string, cfg *expand.Config) (searchFlags, error) {
	f := searchFlags{nth: 1}
	decode := false
	if len(raw) < 3 || raw[0] != '(' {
		return f, errIndex
	}
	raw = raw[1:]
	for len(raw) > 0 {
		c := raw[0]
		raw = raw[1:]
		switch {
		case c == ')':
			if f.mode == 0 && (f.words || f.custom || decode) {
				f.mode = 'w'
			}
			if f.mode == 0 {
				if !f.literal || !strings.Contains(modes, "e") {
					return f, errIndex
				}
				f.mode = 'e'
			}
			f.pattern = raw
			if f.nth < 0 {
				f.nth = -f.nth
				f.mode ^= 'a' - 'A' // A negative occurrence reverses the search.
			}
			f.nth = max(1, f.nth)
			return f, nil
		case c == 'w':
			f.words = true
		case c == 'f':
			f.words, f.custom, f.separator, f.unmatchable = true, true, "\n", false
		case c == 'p':
			decode = true
		case c == 's':
			arg, rest, ok := flagArgument(raw, separatorText)
			if !ok {
				return f, errIndex
			}
			raw = rest
			f.custom = true
			if cfg != nil {
				var err error
				f.separator, f.unmatchable, err = wordSeparator(arg, decode, byteLocale(cfg.Env))
				if err != nil {
					return f, err
				}
			}
		case c == 'e':
			f.literal = true
		case strings.IndexByte(modes, c) >= 0 && (f.mode == 0 || f.words):
			f.mode = c
		case c == 'n' || c == 'b':
			arg, rest, ok := flagArgument(raw, numericFlagText)
			if !ok || strings.Contains(arg, "$") {
				return f, errIndex
			}
			raw = rest
			if cfg == nil {
				continue
			}
			var n int64
			if strings.TrimSpace(arg) != "" {
				expr, err := syntax.NewParser().Arithmetic(strings.NewReader(arg))
				if err != nil {
					return f, errIndex
				}
				n, err = indexNumber(cfg, expr, 0)
				if err != nil {
					return f, err
				}
			}
			if c == 'n' {
				f.nth = int(n)
			} else {
				f.from = true
				f.begin = int(n)
			}
		default:
			return f, errIndex
		}
	}
	return f, errIndex
}

func (f searchFlags) start(size int, last bool) int {
	if !f.from {
		if last {
			return size - 1
		}
		return 0
	}
	if f.begin < 0 {
		return size + f.begin
	}
	return max(0, f.begin-1)
}

// In (q) output, escapes for shell syntax outside the pattern
// language contribute a literal backslash to the search.
var searchQuoteEscapes = strings.NewReplacer(
	"\\ ", "\\\\ ",
	"\\\"", "\\\\\"",
	"\\$", "\\\\$",
	"\\&", "\\\\&",
	"\\'", "\\\\'",
	"\\;", "\\\\;",
	"\\`", "\\\\`",
	"\\{", "\\\\{",
	"\\}", "\\\\}",
)

// Keep the operand grammar identical at parse and expansion time.
// Only a name and a quoting flag are allowed inside these braces.
func bracedSearchName(s string) (name, flag string, used int) {
	if !strings.HasPrefix(s, "${") {
		return "", "", 0
	}
	body, _, ok := strings.Cut(s[2:], "}")
	if !ok {
		return "", "", 0
	}
	used = len(body) + 3
	if strings.HasPrefix(body, "(q)") || strings.HasPrefix(body, "(b)") {
		flag, body = body[1:2], body[3:]
	} else if i := strings.IndexByte(body, '%'); i > 0 {
		// Only literal patterns belong here. Keep substitutions,
		// quoting and range delimiters out of the search operand.
		flag, body = body[i:], body[:i]
		for _, c := range flag {
			if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_%:.-*?[]^#!", c) {
				return "", "", 0
			}
		}
	}
	if !namePattern.MatchString(body) {
		return "", "", 0
	}
	return body, flag, used
}

func flaggedSubscript(s, flags string) string {
	if len(s) < 5 || s[0] != '[' {
		return ""
	}
	limit := min(len(s), 4097)
	operand := s[1:limit]
	f, err := parseSearch(operand, flags, nil)
	if err != nil {
		// An arithmetic left endpoint can precede a flagged right one.
		left, right, ok := strings.Cut(operand, ",")
		if !ok || left == "" || !numericFlagText.MatchString(left) || strings.Contains(left, "$(") {
			return ""
		}
		if _, err := parseSearch(right, "iIrR", nil); err != nil {
			return ""
		}
	}
	start := limit - len(f.pattern)
	if err != nil {
		start = 1
	} else if start != 4 && !strings.ContainsRune("iIrRw", rune(f.mode)) {
		return ""
	}
	depth := 0
	for i := start; i < len(s) && i <= 4096; i++ {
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
			if s[i+1] == '{' {
				_, _, used := bracedSearchName(s[i:limit])
				if used == 0 {
					return ""
				}
				i += used - 1
			}
		}
	}
	return ""
}

// A bracket in a pattern class may also appear before the parser error.
// Prefer a flagged opening bracket, then try the arithmetic-first form.
func searchOpen(src string, start, end int) int {
	part := src[start:end]
	i := strings.LastIndex(part, "[(")
	// If the error occurs before the comma (for example at $n), check
	// the entire candidate. A partial class such as [b also looks numeric.
	if j := strings.LastIndexByte(part, '['); j > i && flaggedSubscript(src[start+j:], "iIrRkKew") != "" {
		return j
	}
	if comma := strings.LastIndex(part, ",("); comma > i {
		if j := strings.LastIndexByte(part[:comma], '['); j > i && numericFlagText.MatchString(part[j+1:comma]) {
			return j
		}
	}
	return i
}

func searchAt(src string, at int) (int, string) {
	// Only repair a parser error within a plausible parameter read.
	// A plain assignment or a standalone glob must not gain this syntax.
	start := max(0, at-4096)
	open := searchOpen(src, start, at+1)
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
		// In arithmetic a bare name is also a parameter. The printer
		// emits this form when forwarding a function to a child.
		// Require the final parse to consume the mask as an index.
		if i == 0 || !namePattern.MatchString(src[i:open]) {
			return 0, ""
		}
	}
	sub := searchSubscript(src[open:])
	if src[i-1] != '$' {
		sub, _ = searchSpan(src[open:])
	}
	if sub == "" || at > open+len(sub)+1 {
		return 0, ""
	}
	return open + 1, sub
}

// A named pattern contributes pattern text, never shell source.
func searchPattern(cfg *expand.Config, p *syntax.ParamExp, raw string) (string, error) {
	return expandKeyText(cfg, p, raw, "")
}

// Consume only source escapes. Bytes contributed by a parameter are
// literal data, even when they contain backslashes or dollar signs.
func expandKeyText(cfg *expand.Config, p *syntax.ParamExp, raw, escapes string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(raw); {
		if raw[i] == '\\' && i+1 < len(raw) {
			if strings.IndexByte(escapes, raw[i+1]) >= 0 {
				b.WriteByte(raw[i+1])
			} else {
				b.WriteString(raw[i : i+2])
			}
			i += 2
			continue
		}
		if raw[i] != '$' {
			b.WriteByte(raw[i])
			i++
			continue
		}
		name, flag, used := bracedSearchName(raw[i:])
		if used == 0 {
			i++
			start := i
			for i < len(raw) && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_0123456789", rune(raw[i])) {
				i++
			}
			name = raw[start:i]
			if !namePattern.MatchString(name) && (name == "" || strings.Trim(name, "0123456789") != "") {
				return "", errIndex
			}
		} else {
			i += used
		}
		v := cfg.Env.Get(name)
		if !v.IsSet() && cfg.NoUnset {
			return "", expand.UnsetParameterError{Node: p, Message: "unbound search pattern"}
		}
		if b.Len()+len(v.Str) > 1<<20 {
			return "", errIndex
		}
		value := v.Str
		switch flag {
		case "b":
			value = quotePattern(value)
		case "q":
			value = quoteParameterLocale(value, 1, byteLocale(cfg.Env))
			value = searchQuoteEscapes.Replace(value)
		default:
			if strings.HasPrefix(flag, "%") {
				op, pat := syntax.RemSmallSuffix, flag[1:]
				if strings.HasPrefix(pat, "%") {
					op, pat = syntax.RemLargeSuffix, pat[1:]
				}
				trim := &syntax.ParamExp{Param: p.Param, Exp: &syntax.Expansion{Op: op}}
				env, _ := cfg.Env.(wordEnv)
				out, err := transformGlob(cfg, env, trim, paramFlags{}, pat, []string{value}, partialMatch)
				if err != nil {
					return "", err
				}
				value = out[0]
			}
		}
		if b.Len()+len(value) > 1<<20 {
			return "", errIndex
		}
		b.WriteString(value)
	}
	return b.String(), nil
}

// With (e), metacharacters in both source and expanded operands are literal.
func (f searchFlags) matcher(pat string, env wordEnv) (func(string) bool, error) {
	if f.literal {
		return func(s string) bool { return s == pat }, nil
	}
	m, err := env.compilePattern(pat)
	if err != nil {
		return nil, err
	}
	return m.matches, nil
}

// Associative i/I match keys, r/R match values, and k/K interpret
// each key as a pattern against the operand. Uppercase collects all
// matches. Parameter flags choose which fields to return independently.
func searchAssoc(cfg *expand.Config, p *syntax.ParamExp, table map[string]string, sub, selection string, flags paramFlags) ([]string, error) {
	f, err := parseSearch(sub, "iIrRkK", cfg)
	if err != nil {
		return nil, err
	}
	pat, err := searchPattern(cfg, p, f.pattern)
	if err != nil {
		return nil, err
	}
	env, _ := cfg.Env.(wordEnv)
	keyPatterns := f.mode == 'k' || f.mode == 'K'
	byKey := f.mode == 'i' || f.mode == 'I'
	keys := flags.has("k") || byKey && !flags.has("v")
	values := !keys || flags.has("v")
	var match func(string) bool
	if !keyPatterns {
		match, err = f.matcher(pat, env)
		if err != nil {
			return nil, err
		}
	}
	var out []string
	for _, key := range (paramFlags{opts: "k"}).entries(env, p.Param.Value, table) {
		subject := table[key]
		switch {
		case keyPatterns:
			match, err = f.matcher(key, env)
			if err != nil {
				continue
			}
			subject = pat
		case byKey:
			subject = key
		}
		if !match(subject) {
			continue
		}
		if keys {
			out = append(out, key)
		}
		if values {
			out = append(out, table[key])
		}
		if f.mode >= 'a' {
			break
		}
	}
	if selection == "" {
		return out, nil
	}
	left, right, pair := strings.Cut(selection, ",")
	start, err := arrayOffset(left, len(out))
	if err != nil {
		return nil, err
	}
	// A key-only result requests the index of the selected field.
	if !values {
		if pair {
			return nil, errors.New("invalid subscript")
		}
		return []string{strconv.Itoa(start + 1)}, nil
	}
	end := start
	if pair {
		end, err = arrayOffset(right, len(out))
		if err != nil {
			return nil, err
		}
		if left == "0" {
			start = 0
		}
	}
	if start < 0 || start >= len(out) || end < start {
		return nil, nil
	}
	return out[start:min(end+1, len(out))], nil
}

// Only source commas outside pattern classes split endpoints. In particular,
// a comma in the expanded pattern must remain part of the pattern.
func searchRange(sub string) (string, string, bool) {
	depth := 0
	start := 0
	if f, err := parseSearch(sub, "iIrR", nil); err == nil {
		start = len(sub) - len(f.pattern)
	}
	for i := start; i < len(sub); i++ {
		switch sub[i] {
		case '\\':
			i++
		case '[':
			depth++
		case ']':
			depth--
		case ',':
			if depth == 0 {
				return sub[:i], sub[i+1:], true
			}
		}
	}
	return "", "", false
}

// Resolve both endpoints against the original value before splicing. The
// search on the right selects an inclusive end, even on a multicharacter match.
func searchBounds(cfg *expand.Config, p *syntax.ParamExp, v expand.Variable, left, right string) (string, *wordCut, error) {
	var cut *wordCut
	bound := func(raw string, end bool) (string, error) {
		f, err := parseSearch(raw, "iIrR", cfg)
		if err != nil {
			raw = strings.TrimPrefix(raw, "(e)")
			if raw == "" {
				return "", declarationError{"", "bad math expression: empty string"}
			}
			if !numericFlagText.MatchString(raw) {
				return "", errIndex
			}
			expr, err := syntax.NewParser().Arithmetic(strings.NewReader(raw))
			if err != nil || expr == nil || int(expr.End().Offset()) != len(strings.TrimRight(raw, " \t")) {
				return "", errIndex
			}
			return arrayIndexText(cfg, expr)
		}
		if !end && (f.mode == 'i' || f.mode == 'I') {
			return "", declarationError{"", "invalid subscript"}
		}
		if f.mode == 'w' || (f.words && v.Kind != expand.Indexed) {
			idx, part, err := wordIndex(cfg, p, v, f)
			if part != nil {
				if cut == nil {
					cut = &wordCut{part.source, wordSpan{-1, -1}}
				}
				if end {
					cut.hi = part.hi
				} else {
					cut.lo = part.lo
				}
			}
			if err != nil {
				return "", err
			}
			l, r, pair := strings.Cut(idx, ",")
			if end && pair {
				return r, nil
			}
			return l, nil
		}
		if _, _, extra := searchRange(f.pattern); extra {
			return "", declarationError{"", "bad substitution"}
		}
		if f.mode == 'r' {
			f.mode = 'i'
		} else if f.mode == 'R' {
			f.mode = 'I'
		}
		idx, _, err := findSearch(cfg, p, v, f, end)
		if idx == "" && err == nil {
			idx = "0"
		}
		return idx, err
	}
	l, err := bound(left, false)
	if err != nil {
		return "", nil, err
	}
	r, err := bound(right, true)
	return l + "," + r, cut, err
}

func searchValue(cfg *expand.Config, p *syntax.ParamExp, v expand.Variable, sub string) (string, bool, error) {
	f, err := parseSearch(sub, "iIrR", cfg)
	if err != nil {
		return "", false, err
	}
	return findSearch(cfg, p, v, f, false)
}

func findSearch(cfg *expand.Config, p *syntax.ParamExp, v expand.Variable, f searchFlags, end bool) (string, bool, error) {
	pat, err := searchPattern(cfg, p, f.pattern)
	if err != nil {
		return "", false, err
	}
	last := f.mode == 'I' || f.mode == 'R'
	index := f.mode == 'I' || f.mode == 'i'
	if !v.IsSet() {
		return "", false, nil
	}
	pos, size := -1, len(v.List)
	var value string
	if v.Kind == expand.Indexed {
		env, _ := cfg.Env.(wordEnv)
		matcher, err := f.matcher(pat, env)
		if err != nil {
			return "", false, err
		}
		start, step := f.start(size, last), 1
		// An overly negative array offset gives a zero index in either direction.
		if start < 0 && size > 0 {
			last = true
		}
		if last {
			step = -1
		}
		for i := start; i >= 0 && i < size; i += step {
			if matcher(v.List[i]) {
				f.nth--
				if f.nth != 0 {
					continue
				}
				pos, value = i, v.List[i]
				break
			}
		}
	} else {
		// Scalars search for a substring and return the starting character.
		subject := v.Str
		bytes := byteLocale(cfg.Env)
		if bytes {
			subject, pat = searchBytes(subject), searchBytes(pat)
		}
		size = utf8.RuneCountInString(subject)
		if size == 0 {
			if index {
				return "0", true, nil
			}
			return "", false, nil
		}
		env, _ := cfg.Env.(wordEnv)
		at, err := f.scalarOffset(subject, pat, size, last, env, end)
		if err != nil {
			return "", false, err
		}
		if at >= 0 {
			pos = utf8.RuneCountInString(subject[:at])
			if end {
				return strconv.Itoa(pos), true, nil
			}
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

// A start position limits the start of the match, not its end. In
// particular, a reverse search at position 1 can match a whole word.
func (f searchFlags) scalarOffset(subject, pat string, size int, last bool, env wordEnv, end bool) (int, error) {
	extended := env.opts.extendedGlob
	if !f.literal {
		pat = env.opts.quotePattern(pat)
	}
	glob := !f.literal && strings.ContainsAny(pat, "*?[]()^~#|"+string(rune(92)))
	// Zsh adds a trailing wildcard for a start search and a leading
	// wildcard for an end search. Only the adjacent alternative gets it.
	after := ")"
	if strings.Contains(pat, "|") {
		after = ".*)$"
	}
	if f.nth == 1 && !f.from {
		if !glob {
			locate := strings.Index
			if last {
				locate = strings.LastIndex
			}
			at := locate(subject, pat)
			if end && at >= 0 {
				at += len(pat)
			}
			return at, nil
		}
		if !end {
			// A greedy prefix chooses the rightmost possible start, even
			// when matches overlap. Search once instead of testing every suffix.
			prefix := ""
			if last {
				prefix = "^.*"
			}
			m, err := env.compilePatternExpr(pat, extended, false, prefix+"(", after)
			if err != nil {
				return -1, err
			}
			if m.scoped != nil || m.negate || len(m.exclude) > 0 {
				return -1, errors.New("unsupported search subscript")
			}
			if match := m.include.FindStringSubmatchIndex(subject); len(match) >= 4 {
				return match[2], nil
			}
			return -1, nil
		}
	}
	start := f.start(size, last)
	if f.from && (start < 0 || start >= size) {
		return -1, nil
	}
	if last && !f.from {
		start = size
	}
	if f.nth > size+1 {
		return -1, nil
	}
	// Test overlapping starts one character apart. Limit the cumulative
	// input to repeated regexp scans and long literal comparisons.
	matches := func(s string) bool { return strings.HasPrefix(s, pat) }
	if end {
		matches = func(s string) bool { return strings.HasSuffix(s, pat) }
	}
	if glob {
		before := "^(?:"
		if end {
			before, after = "(?:", ")$"
			if strings.Contains(pat, "|") {
				before = "^(?:.*"
			}
		}
		m, err := env.compilePatternExpr(pat, extended, false, before, after)
		if err != nil {
			return -1, err
		}
		if m.scoped != nil || m.negate || len(m.exclude) > 0 {
			return -1, errors.New("unsupported search subscript")
		}
		matches = m.include.MatchString
	}
	budget := 64 << 20
	at := 0
	for i := 0; i < start; i++ {
		_, n := utf8.DecodeRuneInString(subject[at:])
		at += n
	}
	for {
		candidate := subject[at:]
		if end {
			candidate = subject[:at]
		}
		cost := len(candidate)
		if !glob {
			cost = min(cost, len(pat))
		}
		budget -= cost
		if budget < 0 {
			return -1, errors.New("pattern search too large")
		}
		if matches(candidate) {
			f.nth--
			if f.nth == 0 {
				return at, nil
			}
		}
		if last {
			if at == 0 {
				break
			}
			_, n := utf8.DecodeLastRuneInString(subject[:at])
			at -= n
		} else {
			if at == len(subject) {
				break
			}
			_, n := utf8.DecodeRuneInString(subject[at:])
			at += n
		}
	}
	return -1, nil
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
	open := searchOpen(src, start, min(len(src), end+2))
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
		if lit := w.Lit(); lit != "" && flaggedSubscript("["+lit+"]", "iIrRkKew") == lit {
			return lit
		}
	}
	return ""
}

// For indexed writes both value searches and index searches select
// the matching position. A failed backward value search cannot assign.
func searchPosition(cfg *expand.Config, a *syntax.Assign, v expand.Variable, f searchFlags) (string, error) {
	p := &syntax.ParamExp{Param: a.Name}
	if f.mode == 'e' || f.mode == 'w' {
		// Diagnose invalid expanded operands without parsing them as code.
		val, err := searchPattern(cfg, p, f.pattern)
		if err != nil {
			return "", err
		}
		if strings.HasSuffix(val, "*") && namePattern.MatchString(strings.TrimSuffix(val, "*")) {
			return "", declarationError{"", "bad math expression: operand expected at end of string"}
		}
		if val == "*" || val == "@" {
			return "", declarationError{"", "bad math expression: operand expected at " + string(rune(96)) + val + "'"}
		}
		expr, err := syntax.NewParser().Arithmetic(strings.NewReader(f.pattern))
		if err != nil || expr == nil || int(expr.End().Offset()) != len(strings.TrimRight(f.pattern, " \t")) {
			return "", declarationError{"", errIndex.Error()}
		}
		idx, err := writeIndex(cfg, expr)
		if err != nil {
			return "", declarationError{"", err.Error()}
		}
		if idx == "0" {
			return "", invalidScalarIndex(a.Name.Value)
		}
		return idx, nil
	}
	mode := f.mode
	f.mode = 'i'
	if strings.ContainsRune("IRK", rune(mode)) {
		f.mode = 'I'
	}
	idx, _, err := findSearch(cfg, p, v, f, false)
	if err != nil {
		return "", err
	}
	if idx == "0" && mode != 'I' {
		return "", invalidScalarIndex(a.Name.Value)
	}
	return idx, nil
}

// A scalar (i) or (I) search reports a character position, but Zsh
// splices at that offset in its escaped byte representation. A cut
// between an escape and its payload can change the adjacent byte.
func spliceSearchIndex(raw, value string, pos int, appendValue bool) string {
	encoded := metaEncode(raw)
	hi := min(pos, len(encoded))
	lo := pos - 1
	if pos == 0 { // A missing reverse index denotes the range -1,0.
		lo = len(encoded) - 1
	}
	if appendValue {
		lo = hi
	}
	joined := encoded[:min(len(encoded), max(0, lo))] + metaEncode(value) + encoded[hi:]
	return metaDecode(joined)
}

func metaEncode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0 || c >= 0x83 && c <= 0xa2 {
			b.WriteByte(0x83)
			c ^= 0x20
		}
		b.WriteByte(c)
	}
	return b.String()
}

func metaDecode(joined string) string {
	var out strings.Builder
	out.Grow(len(joined))
	for i := 0; i < len(joined); i++ {
		c := joined[i]
		if c == 0x83 && i+1 < len(joined) {
			i++
			c = joined[i] ^ 0x20
		}
		out.WriteByte(c)
	}
	return out.String()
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
		f, err := parseSearch(sub, "iIrRkKew", cfg)
		if err != nil {
			return "", err
		}

		pat, err := searchPattern(cfg, p, f.pattern)
		if err != nil {
			return "", err
		}
		switch f.mode {
		case 'e', 'w':
			return pat, nil
		case 'r', 'i', 'k':
			env, _ := cfg.Env.(wordEnv)
			matched := false
			if f.mode == 'k' {
				// Keys are patterns in a reverse lookup.
				for key := range cfg.Env.Get(a.Name.Value).Map {
					matcher, e := env.compilePattern(key)
					if e == nil && matcher.matches(pat) {
						matched = true
						break
					}
				}
			} else {
				matcher, e := f.matcher(pat, env)
				if e != nil {
					return "", e
				}
				for key, val := range cfg.Env.Get(a.Name.Value).Map {
					if f.mode == 'r' {
						key = val
					}
					if matcher(key) {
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
