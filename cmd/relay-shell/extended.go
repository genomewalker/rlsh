package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// Recover only literal pattern syntax after a parser error. The parser
// may report the preceding command instead of '('.
var groupArg = regexp.MustCompile("^[a-zA-Z0-9_.-]+[ \\t]+\\(")

type groupContext uint8

const (
	argumentGroup groupContext = iota
	patternGroup
	testGroup
)

// Scan balanced groups iteratively. Exclude shell quotes, expansions, command
// substitutions and separators even inside a character class. The shell
// parser alone is responsible for those. Leave bare trailing qualifiers
// and empty function parameter lists to their own grammars.
func globGroup(s string, context groupContext) string {
	return scanGlobGroup(s, context, nil)
}

// For a mixed pattern, record the spans the word parser must still see.
// Only simple names and literal quotes are accepted here. Never infer
// the boundaries of commands, nested expansions or escaped quotes.
var groupPart = regexp.MustCompile(`^(?:\$[a-zA-Z_][a-zA-Z_0-9]*|"[^"$\x60\\\r\n]*"|'[^'\r\n]*')`)

func scanGlobGroup(s string, context groupContext, parts *[][2]int) string {
	if !strings.HasPrefix(s, "(") {
		return ""
	}
	depth := 0
	alternative, nested, path, exclusion := false, false, false, false
	for i := 0; i < len(s); i++ {
		c := rune(s[i])
		switch {
		case parts != nil && (c == '$' || c == '"' || c == '\''):
			part := groupPart.FindString(s[i:])
			if part == "" {
				return ""
			}
			*parts = append(*parts, [2]int{i, i + len(part)})
			i += len(part) - 1
		case c == '(':
			// A nested group forces pattern interpretation even without
			// an explicit alternative. A simple suffix may be a qualifier.
			nested = nested || depth > 0
			depth++
		case c == ')':
			if context == argumentGroup && s[i-1] == '(' {
				return ""
			}
			depth--
			if depth == 0 {
				g := s[:i+1]
				if i == 1 {
					return ""
				}
				continued := i+1 < len(s) && strings.ContainsRune("#(.?*", rune(s[i+1]))
				if exclusion && (!path || strings.HasSuffix(g, "/)") && strings.HasPrefix(s[i+1:], "#")) {
					continued = true
				}
				if path && (i+1 < len(s) && groupChar(rune(s[i+1])) || qualifierPrefix.FindString(g) == g) {
					continued = true
				}
				if alternative || nested || context != argumentGroup || continued || isGlobCaseFlag(g) {
					return g
				}
				return ""
			}
		case c == '|':
			alternative = true
		// Allow a negated bracket class and literal alternative endings.
		case c == '^' && s[i-1] == '[':
		case c == '~' && i+1 < len(s) && (s[i+1] == '|' || s[i+1] == ')'):
		case c == '<':
			g := numericPattern.FindString(s[i:])
			if g == "" {
				return ""
			}
			i += len(g) - 1
		// Retain the complete path for filename diagnostics.
		case context == argumentGroup && c == '/':
			path = true
		case context == argumentGroup && (c == '^' || c == '~'):
			exclusion = true
		case context == argumentGroup && c == '\\' && i+1 < len(s) && s[i+1] == '.':
			i++

		// In [[ ... ]] these characters are pattern data. Keep argument
		// boundaries and case syntax unchanged in other contexts.
		case context == testGroup && strings.ContainsRune(" \t=/,+", c):
		case context == testGroup && c == '\\' && i+1 < len(s) && strings.ContainsRune("$`()|~*?#\\", rune(s[i+1])):
			i++
		case c == '@' && context == testGroup && i+1 < len(s) && s[i+1] == '(':
		case c == '+' && depth > 1:
		case groupChar(c):
		default:
			return ""
		}
	}
	return ""
}

// A literal () starts a function body even inside a filename group.
// Diagnose it during parsing so preceding commands on the same line
// cannot run. Never use this diagnostic scan to recover or mask syntax.
const emptyGroupPrefix = "empty glob group: "

func emptyGroupError(pos syntax.Pos, s string) error {
	if strings.HasPrefix(s, "()") && strings.TrimSpace(s[2:]) == "" {
		return syntax.ParseError{Pos: pos, Text: emptyGroupPrefix + "()"}
	}
	if !strings.HasPrefix(s, "(") {
		return nil
	}
	g := globGroup(s, patternGroup)
	i := strings.LastIndex(g, "()")
	if i < 1 {
		return nil
	}
	token := ")"
	if g[i+2] == '|' {
		token = "|"
	} else if g[i+2] != ')' {
		// With a body the unexpected closing paren has a line number.
		token = "body"
	}
	return syntax.ParseError{Pos: pos, Text: emptyGroupPrefix + token}
}

// The Bash parser already accepted *(...) and ?(...) in arguments.
// Limit the check to command words, excluding tests and case patterns.
func emptyArgumentGroup(stmts []*syntax.Stmt) error {
	var err error
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			if err != nil {
				return false
			}
			if call, ok := n.(*syntax.CallExpr); ok {
				for _, w := range call.Args {
					for _, part := range w.Parts {
						if g, ok := part.(*syntax.ExtGlob); ok && (g.Op == syntax.GlobZeroOrMore || g.Op == syntax.GlobZeroOrOne) && strings.Contains(g.Pattern.Value, "()") {
							if err = emptyGroupError(g.Pos(), "("+g.Pattern.Value+")"); err != nil {
								return false
							}
						}
					}
				}
			}
			return true
		})
	}
	return err
}

// Keep expansions and quoted text in the AST so patternText escapes
// their values exactly once. Only the intervening glob syntax is masked.
func maskMixedGroup(src string, at int, ctx groupContext, masks, groups map[int]string) bool {
	if at < 0 || at >= len(src) || at > 0 && src[at-1] == '$' {
		return false
	}
	var parts [][2]int
	g := scanGlobGroup(src[at:], ctx, &parts)
	if g == "" || len(parts) == 0 {
		return false
	}
	for i := range len(g) {
		if masks[at+i] != "" {
			return false
		}
	}
	start := 0
	for _, part := range append(parts, [2]int{len(g), len(g)}) {
		if start < part[0] {
			lit := g[start:part[0]]
			masks[at+start], groups[at+start] = lit, lit
		}
		start = part[1]
	}
	return true
}

// Bash accepts *(...) and ?(...) as opaque ExtGlob nodes, so these
// parts need the same treatment even when the initial parse succeeds.
func maskMixedExtGlobs(stmts []*syntax.Stmt, src string, masks, groups map[int]string) bool {
	changed := false
	check := func(w *syntax.Word, ctx groupContext) {
		for _, part := range w.Parts {
			g, ok := part.(*syntax.ExtGlob)
			if ok && (g.Op == syntax.GlobZeroOrMore || g.Op == syntax.GlobZeroOrOne) &&
				maskMixedGroup(src, int(g.Pos().Offset())+1, ctx, masks, groups) {
				changed = true
			}
		}
	}
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch v := n.(type) {
			case *syntax.ExtGlob:
				// Bash ends the word at the closing parenthesis and
				// consumes an adjacent # and the rest of the line as
				// a comment. Recover only literal Zsh groups so a
				// repetition and any following commands stay visible.
				if v.Op != syntax.GlobZeroOrMore && v.Op != syntax.GlobZeroOrOne {
					break
				}
				at, end := int(v.Pos().Offset())+1, int(v.End().Offset())
				if end >= len(src) || at >= end || masks[at] != "" {
					break
				}
				if groupChar(rune(src[end])) {
					g := globGroup(src[at:], argumentGroup)
					if g == "" {
						g = globGroup(src[at:], patternGroup)
					}
					if g != "" && at+len(g) == end {
						masks[at], groups[at] = g, g
						changed = true
					}
				}
			case *syntax.CaseItem:
				for _, w := range v.Patterns {
					check(w, patternGroup)
				}
			case *syntax.BinaryTest:
				if w, ok := v.Y.(*syntax.Word); ok {
					switch v.Op.String() {
					case "=", "==", "!=":
						check(w, testGroup)
					}
				}
			}
			return true
		})
	}
	return changed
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
	group := globGroup(src[start:end], argumentGroup)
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
	if src[at] != '(' {
		// Bash reports "foo( must be followed by )" at the command name.
		prefix := groupArg.FindString(src[at:])
		if prefix == "" {
			return at, ""
		}
		at += len(prefix) - 1
	}
	if at == 0 || strings.ContainsRune("$;|&<>(\n", rune(src[at-1])) {
		return at, ""
	}
	return at, globGroup(src[at:], argumentGroup)
}

// Only hide the two parentheses around a braced expansion. Use the
// word parser to find its closing brace so quotes and command contents
// cannot supply a false terminator. Never parse an expansion result.
func maskParameterGroup(src string, at int, masks, groups map[int]string) bool {
	if at <= 0 || !strings.HasPrefix(src[at:], "($"+"{") || masks[at] != "" ||
		strings.ContainsRune("$;|&<>(\n", rune(src[at-1])) {
		return false
	}
	raw := src[at+3:]
	prefix := flagPrefix(raw)
	name := raw[len(prefix):]
	var end int
	if strings.HasPrefix(name, "$(") && strings.HasPrefix(prefix, "(") {
		// A temporary default operand keeps the nested command intact.
		probe := "$" + "{x-" + name
		syntax.NewParser().Words(strings.NewReader(probe), func(w *syntax.Word) bool {
			if len(w.Parts) == 1 {
				if p, ok := w.Parts[0].(*syntax.ParamExp); ok {
					end = int(p.End().Offset()) - 4
				}
			}
			return false
		})
	} else if key, _, ok := strings.Cut(name, "}"); ok && namePattern.MatchString(key) {
		end = len(key) + 1
	}
	closeAt := at + 3 + len(prefix) + end
	if end <= 0 || closeAt >= len(src) || src[closeAt] != ')' || masks[closeAt] != "" {
		return false
	}
	masks[at], groups[at] = "(", "("
	masks[closeAt], groups[closeAt] = ")", ")"
	return true
}

// nativeFieldWords already converted expansion results to quoted data.
// Escape the extra operators here because pattern.QuoteMeta only knows
// about shell wildcards, not Zsh repetition, exclusion and alternation.
func zPattern(cfg *expand.Config, w *syntax.Word, extended, forced, filename bool) (string, bool, error) {
	active, tilde, meta := false, false, forced
	for _, p := range w.Parts {
		switch v := p.(type) {
		case *syntax.Lit:
			s := v.Value
			meta = meta || pattern.HasMeta(s, 0)
			tilde = tilde || strings.Contains(s, "~") && !strings.HasPrefix(s, "~/")
			if (filename && strings.Contains(s, "[")) || strings.Contains(s, "[[:") || strings.ContainsAny(s, "(|") || strings.Contains(s, "<") && hasNumericPattern(s) || extended && strings.ContainsAny(s, "^#") {
				active = true
			}
		case *syntax.ExtGlob:
			active = true
		}
	}
	// NO_CASE_GLOB changes expansion only for actual filename patterns.
	// Plain command arguments must keep their spelling.
	if env, ok := cfg.Env.(wordEnv); ok && env.opts.noCaseGlob {
		active = active || meta
	}
	if !active && !(extended && meta && tilde) {
		return "", false, nil
	}
	expr, err := patternText(cfg, w, forced)
	return expr, true, err
}

// Preserve operators written in the pattern and quote expanded data.
func patternText(cfg *expand.Config, w *syntax.Word, forced bool) (string, error) {
	env, _ := cfg.Env.(wordEnv)
	var b strings.Builder
	for i, p := range w.Parts {
		switch v := p.(type) {
		case *syntax.Lit:
			if i == 0 && strings.HasPrefix(v.Value, "~/") {
				home, err := expand.Literal(cfg, &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: "~"}}})
				if err != nil {
					return "", err
				}
				b.WriteString(escapeZPattern(home))
				b.WriteString(v.Value[1:])
			} else {
				b.WriteString(v.Value)
			}
		case *syntax.ExtGlob:
			s := "(" + v.Pattern.Value + ")"
			context := argumentGroup
			if forced || env.opts.kshGlob {
				context = testGroup
			}
			if globGroup(s, context) != s || !env.opts.kshGlob && v.Op != syntax.GlobZeroOrMore && v.Op != syntax.GlobZeroOrOne {
				return "", fmt.Errorf("unsupported glob group %s", s)
			}
			b.WriteString(v.Op.String()[:1] + s)
		default:
			value, err := expand.Literal(cfg, &syntax.Word{Parts: []syntax.WordPart{p}})
			if err != nil {
				return "", err
			}
			b.WriteString(escapeZPattern(value))
		}
	}
	return b.String(), nil
}

func escapeZPattern(s string) string {
	var b strings.Builder
	for _, c := range s {
		if strings.ContainsRune("\\*?[]^#~()|<>!-", c) {
			b.WriteByte('\\')
		}
		b.WriteRune(c)
	}
	return b.String()
}

type zMatcher struct {
	scoped   func(string) bool
	include  *regexp.Regexp
	negate   bool
	exclude  []*regexp.Regexp
	captures int
	whole    bool // (#m) records the whole match
}

func (m zMatcher) matches(s string) bool {
	if m.scoped != nil {
		return m.scoped(s)
	}
	return m.include.MatchString(s) != m.negate && m.allowed(s)
}

func (m zMatcher) allowed(s string) bool {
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
	return (wordEnv{}).compilePathPattern(s, extended, false)
}

func (env wordEnv) compilePathPattern(s string, extended, fold bool) (zMatcher, error) {
	return env.compilePatternExpr(s, extended, fold, "^(?:", ")$")
}

// Find the closing bracket of a glob class starting at s[0]. A POSIX
// class such as [:blank:] has its own brackets inside the outer pair.
func globClassEnd(s string) int {
	i := 1
	if i < len(s) && (s[i] == '!' || s[i] == '^') {
		i++
	}
	// An initial ] is literal only if a later bracket closes the class.
	empty := -1
	if i < len(s) && s[i] == ']' {
		empty = i
		i++
	}
	for ; i < len(s); i++ {
		switch s[i] {
		case ']':
			return i
		case '\\':
			i++
		case '[':
			if n := namedClassLen(s[i:]); n > 0 {
				i += n - 1
			}
		}
	}
	return empty
}

func namedClassLen(s string) int {
	if strings.HasPrefix(s, "[:") {
		for i := 2; i < len(s); i++ {
			if strings.HasPrefix(s[i:], ":]") {
				return i + 2
			}
			if !(s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z') {
				break
			}
		}
	}
	return 0
}

// Format characters other than the byte order mark are controls in
// the reference locale. Some are also printable. Use the same Zsh
// display widths as parameter padding for that distinction.
var formatControls, printableFormats = func() (string, string) {
	var controls, printable strings.Builder
	add := func(lo, hi, stride rune) {
		for r := lo; r <= hi; r += stride {
			if r == 0xfeff {
				continue
			}
			controls.WriteRune(r)
			if (padMeasure{display: 1}).cells(r) > 0 {
				printable.WriteRune(r)
			}
		}
	}
	for _, v := range unicode.Cf.R16 {
		add(rune(v.Lo), rune(v.Hi), rune(v.Stride))
	}
	for _, v := range unicode.Cf.R32 {
		add(rune(v.Lo), rune(v.Hi), rune(v.Stride))
	}
	return controls.String(), printable.String()
}()

// Character classes use shell-local variables. Quote each member as
// data, including any dash, closing bracket or backslash in IFS.
func (env wordEnv) namedGlobClass(name string) string {
	value := func(key, fallback string) string {
		if v := env.Get(key); v.IsSet() {
			return v.String()
		}
		return fallback
	}
	members := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			if strings.ContainsRune("\\[]^-", r) {
				b.WriteByte('\\')
			}
			b.WriteRune(r)
		}
		return b.String()
	}
	wide := !byteLocale(env)
	alnum := "[:alnum:]"
	if wide {
		alnum = `\pL\p{Nd}`
	}
	switch name {
	case "alnum":
		return alnum
	case "IDENT":
		return alnum + "_"
	case "WORD":
		if wide {
			alnum += `\pM`
		}
		return alnum + members(value("WORDCHARS", defaultWordChars))
	case "IFS", "IFSSPACE":
		ifs := value("IFS", " \t\n\x00")
		if name == "IFS" {
			return members(ifs)
		}
		// Adjacent equal whitespace characters designate a non-space
		// separator. An unpaired occurrence still counts as whitespace.
		var spaces strings.Builder
		for i := 0; i < len(ifs); i++ {
			if strings.IndexByte(" \t\n", ifs[i]) < 0 {
				continue
			}
			if i+1 < len(ifs) && ifs[i+1] == ifs[i] {
				i++
			} else {
				spaces.WriteByte(ifs[i])
			}
		}
		return spaces.String()
	}
	if wide {
		switch name {
		case "alpha":
			return `\pL`
		case "upper":
			return `\p{Lu}`
		case "lower":
			return `\p{Ll}`
		case "space":
			return `[:space:]\v\pZ`
		case "punct":
			return `[:punct:]\pP`
		case "graph":
			return `\pL\pM\pN\pP\pS\p{Co}`
		case "print":
			return `\pL\pM\pN\pP\pS\p{Co}\p{Zs}` + printableFormats
		case "cntrl":
			return `\p{Cc}` + formatControls
		}
	}
	switch name {
	case "alpha", "ascii", "blank", "cntrl", "digit", "graph", "lower", "print", "punct", "space", "upper", "xdigit":
		return "[:" + name + ":]"
	}
	return ""
}

// Translate shell class members separately. RE2 rejects descending
// ranges and unknown classes, which contribute no characters in Zsh.
func (env wordEnv) globClassExpr(body string) string {
	neg := len(body) > 0 && (body[0] == '!' || body[0] == '^')
	if neg {
		body = body[1:]
	}
	var b strings.Builder
	next := func() rune {
		if len(body) > 1 && body[0] == '\\' {
			body = body[1:]
		}
		r, n := utf8.DecodeRuneInString(body)
		body = body[n:]
		return r
	}
	put := func(r rune) {
		if strings.ContainsRune("\\[]^-", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	for len(body) > 0 {
		if n := namedClassLen(body); n > 0 {
			b.WriteString(env.namedGlobClass(body[2 : n-2]))
			body = body[n:]
			continue
		}
		lo := next()
		if len(body) > 1 && body[0] == '-' && namedClassLen(body[1:]) == 0 {
			body = body[1:]
			hi := next()
			if lo <= hi {
				put(lo)
				b.WriteByte('-')
				put(hi)
			}
		} else {
			put(lo)
		}
	}
	if b.Len() == 0 {
		if neg {
			return "(?s:.)"
		}
		return "[^\\x00-\\x{10ffff}]"
	}
	if neg {
		return "[^" + b.String() + "]"
	}
	return "[" + b.String() + "]"
}

type invalidGlobFlag rune

func (f invalidGlobFlag) Error() string { return fmt.Sprintf("unsupported glob flag %c", f) }

// (#l) accepts an uppercase counterpart only for lowercase literals.
// (#i) folds both ways, and (#I) restores exact matching.
type globCase byte

const (
	globExact globCase = 'I'
	globFold  globCase = 'i'
	globLower globCase = 'l'
)

func globCasePrefix(s string) int {
	if !strings.HasPrefix(s, "(#") {
		return 0
	}
	for i := 2; i < len(s); i++ {
		switch s[i] {
		case 'I', 'i', 'l':
		case ')':
			if i > 2 {
				return i + 1
			}
			return 0
		default:
			return 0
		}
	}
	return 0
}

func isGlobCaseFlag(s string) bool { return s != "" && globCasePrefix(s) == len(s) }

func (env wordEnv) compilePatternExpr(s string, extended, fold bool, before, after string) (zMatcher, error) {
	if env.opts.kshGlob {
		var scoped bool
		s, extended, scoped = env.opts.lowerKsh(s, extended)
		if scoped {
			// A complement in a concatenation must test only the
			// substring consumed by the group, including an empty one.
			env.opts.kshGlob = false
			fn, err := env.compileFilenamePattern(s, true, fold)
			return zMatcher{scoped: fn}, err
		}
	}
	initial := globExact
	if fold {
		initial = globFold
	}
	return env.compileCasePattern(s, extended, initial, before, after)
}

func (env wordEnv) compileCasePattern(s string, extended bool, initial globCase, before, after string) (zMatcher, error) {
	var m zMatcher
	flags := "(?s)"
	if initial == globFold {
		flags = "(?is)"
	}
	mode := initial
	if extended && strings.HasPrefix(s, "^") {
		m.negate = true
		s = s[1:]
	}
	var b strings.Builder
	setMode := func(next globCase) {
		if next == globFold && mode != globFold {
			b.WriteString("(?i)")
		} else if next != globFold && mode == globFold {
			b.WriteString("(?-i)")
		}
		mode = next
	}
	finish := func() error {
		rx, err := regexp.Compile(flags + before + b.String() + after)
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
	// (#b) is local to the enclosing group. Only the positive
	// pattern produces submatches. Exclusions can veto the result.
	capture := false
	type groupState struct {
		capture, whole bool
		mode           globCase
	}
	var stack []groupState
	depth := 0
	for len(s) > 0 {
		var atom string
		switch {
		case extended && s[0] == '^' && m.include == nil && !m.negate:
			// For a fixed prefix, foo^bar matches foo* except foobar.
			prefix := b.String()
			rx, err := regexp.Compile(flags + "^(?:" + prefix + ").*$")
			if err != nil {
				return m, err
			}
			m.include = rx
			s = s[1:]
			continue
		// An exclusion needs a right operand within the same branch.
		case extended && s[0] == '~' && b.Len() > 0 && len(s) > 1 &&
			(depth == 0 || s[1] != '|' && s[1] != ')'):
			if err := finish(); err != nil {
				return m, err
			}
			s = s[1:]
			continue
		case extended && strings.HasPrefix(s, "(#"):
			end := strings.IndexByte(s, ')')
			if end < 3 {
				return m, fmt.Errorf("invalid glob flags")
			}
			for _, flag := range s[2:end] {
				switch flag {
				case 'i', 'I', 'l':
					setMode(globCase(flag))
				case 'b', 'B':
					capture = flag == 'b'
				case 'm', 'M':
					m.whole = flag == 'm'
				default:
					return m, invalidGlobFlag(flag)
				}
			}
			s = s[end+1:]
			continue
		case s[0] == '(':
			stack = append(stack, groupState{capture, m.whole, mode})
			depth++
			// Zsh exposes at most nine groups. Groups in a rejected
			// exclusion have positions -1 and no matching text.
			if capture && m.captures < 9 {
				m.captures++
			} else {
				b.WriteString("(?:")
				s = s[1:]
				continue
			}
			if m.include == nil {
				b.WriteByte('(')
			} else {
				b.WriteString("(?:")
			}
			s = s[1:]
			continue
		case s[0] == '|':
			// RE2 carries inline flags across alternatives. Zsh starts
			// each branch in the enclosing group's case mode.
			b.WriteByte('|')
			if depth > 0 {
				setMode(stack[depth-1].mode)
			} else {
				setMode(initial)
			}
			s = s[1:]
		case s[0] == ')' && depth > 0:
			depth--
			capture, m.whole = stack[depth].capture, stack[depth].whole
			mode = stack[depth].mode
			stack = stack[:depth]
			atom = ")"
			s = s[1:]
		case s[0] == '[':
			end := globClassEnd(s)
			if end < 0 {
				return m, fmt.Errorf("invalid glob class")
			}
			expr := env.globClassExpr(s[1:end])
			atom = expr
			// Bracket expressions match the original case even with NO_CASE_GLOB.
			if initial == globFold || extended {
				atom = "(?-i:" + expr + ")"
			}
			s = s[end+1:]
		case s[0] == '<' && numericPattern.MatchString(s):
			bounds := numericPattern.FindStringSubmatch(s)
			var err error
			atom, err = numericRangeExpr(bounds[1], bounds[2])
			if err != nil {
				return m, err
			}
			s = s[len(bounds[0]):]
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
			r, n := utf8.DecodeRuneInString(s)
			atom = regexp.QuoteMeta(s[:n])
			if mode == globLower && unicode.IsLower(r) {
				if upper := unicode.ToUpper(r); upper != r {
					atom = "[" + atom + string(upper) + "]"
				}
			}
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

// An underscore could extend the preceding $name.
func dotGroup(g string) bool {
	return g != "" && g != "let"
}
