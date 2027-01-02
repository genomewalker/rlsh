package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// A braced modifier is parsed as a slice by the Bash grammar. Keep
// its exact source, including literal replacement text, in a word.
type parameterModifier struct {
	kind     byte
	count    int
	from, to string
	all      bool
}

func parseModifiers(s string, braced bool) ([]parameterModifier, int) {
	mods, i := scanModifiers(s, braced)
	if braced && i != len(s) {
		return nil, 0
	}
	return mods, i
}

func scanModifiers(s string, braced bool) ([]parameterModifier, int) {
	var mods []parameterModifier
	i := 0
	for i+1 < len(s) && s[i] == ':' {
		c := s[i+1]
		if strings.IndexByte("htreulaAqQ", c) >= 0 {
			i += 2
			m := parameterModifier{kind: c}
			// Only braced expansions consume a component count.
			if braced && (c == 'h' || c == 't') {
				start := i
				for i < len(s) && s[i] >= '0' && s[i] <= '9' {
					i++
				}
				if i > start {
					n, _ := strconv.ParseUint(s[start:i], 10, 31) // saturates on overflow
					m.count = int(n)
				}
			}
			mods = append(mods, m)
			continue
		}
		j := i + 1
		all := c == 'g'
		if all {
			j++
		}
		if j < len(s) && s[j] == '&' {
			mods = append(mods, parameterModifier{kind: '&', all: all})
			i = j + 1
			continue
		}
		if j+1 >= len(s) || s[j] != 's' {
			break
		}
		sep := s[j+1]
		if sep <= 32 || sep >= 127 || strings.IndexByte("\\\"'{}", sep) >= 0 {
			break
		}
		j += 2
		field := func(last bool) (string, bool) {
			var out strings.Builder
			for j < len(s) {
				c := s[j]
				j++
				switch {
				case c == sep:
					return out.String(), true
				case c == '\\' && j < len(s):
					if last {
						out.WriteByte('\\')
					}
					out.WriteByte(s[j])
					j++
				default:
					out.WriteByte(c)
				}
			}
			return out.String(), last
		}
		from, ok := field(false)
		if !ok {
			break
		}
		to, ok := field(true)
		if !ok {
			break
		}
		mods = append(mods, parameterModifier{kind: 's', from: from, to: to, all: all})
		i = j
	}
	return mods, i
}

func modifierStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '&'
}

// A modifier can follow an offset in the slot normally used for length.
// Split off the modifier without changing the parsed slice on later calls.
func bracedModifiers(slice *syntax.Slice) (*syntax.Slice, []parameterModifier, error) {
	if slice == nil {
		return nil, nil, nil
	}
	for i, x := range []syntax.ArithmExpr{slice.Offset, slice.Length} {
		w, ok := x.(*syntax.Word)
		if !ok {
			continue
		}
		raw := w.Lit()
		if raw == "" {
			continue
		}
		var bounds *syntax.Slice
		if i == 1 {
			bounds = &syntax.Slice{Offset: slice.Offset}
		}
		if !modifierStart(raw[0]) {
			// Keep each masked bound with its original suffix so a child
			// can print and reparse it. Evaluate only the bound as math.
			bound, suffix, found := cutSliceBound(raw)
			if !found {
				continue
			}
			if strings.TrimSpace(bound) == "" {
				bound = "0"
			}
			expr, err := parseZshArithmetic(bound, false)
			if err != nil || expr == nil || int(expr.End().Offset()) != len(strings.TrimRight(bound, " \t")) {
				return nil, nil, errIndex
			}
			if i == 0 {
				// With no length to mask, the placeholder spans the
				// offset too. A blank is zero, a bare colon is an error.
				bounds = &syntax.Slice{Offset: expr}
				if suffix != "" && strings.TrimSpace(suffix) == "" {
					bounds.Length = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: "0"}}}
					return bounds, nil, nil
				}
			} else {
				bounds.Length = expr
			}
			raw = suffix
		}
		chain := ":" + raw
		mods, used := scanModifiers(chain, true)
		if used != len(chain) {
			msg := "unrecognized modifier"
			if chain[used] == ':' && used+1 < len(chain) {
				c := chain[used+1]
				if c == 's' || strings.HasPrefix(chain[used:], ":gs") {
					msg = "bad substitution"
				} else {
					msg += " `" + string(c) + "'"
				}
			}
			return bounds, nil, declarationError{"", msg}
		}
		return bounds, mods, nil
	}
	return slice, nil, nil
}

var errNoSub = errors.New("no previous substitution")

// Resolve history once for each expansion, even for an empty array.
// Subshells inherit a snapshot. Values are literal data, never shell input.
func resolveSubstitutions(mods []parameterModifier, shell *machine) error {
	var last [2]string
	if shell != nil {
		last = shell.lastSub
	}
	for i := range mods {
		m := &mods[i]
		switch m.kind {
		case '&':
			if last[0] != "" {
				m.kind, m.from, m.to = 's', last[0], last[1]
			}
		case 's':
			if m.from == "" {
				m.from = last[0]
			}
			if m.from == "" {
				return errNoSub
			}
			var out strings.Builder
			for j := 0; j < len(m.to); j++ {
				switch {
				case m.to[j] == '\\' && j+1 < len(m.to):
					j++
					out.WriteByte(m.to[j])
				case m.to[j] == '&':
					out.WriteString(m.from)
				default:
					out.WriteByte(m.to[j])
				}
				if out.Len() > 1<<20 {
					return errors.New("substitution result too large")
				}
			}
			m.to = out.String()
			last = [2]string{m.from, m.to}
		}
	}
	if shell != nil {
		shell.lastSub = last
	}
	return nil
}

func (m parameterModifier) apply(s string, bytes bool) (string, error) {
	if len(s) > 16<<20 {
		return "", errors.New("modifier result too large")
	}
	switch m.kind {
	case 'q':
		return quoteParameterLocale(s, 0, bytes), nil
	case 'u':
		return parameterCase(s, 'U', bytes), nil
	case 'l':
		return parameterCase(s, 'L', bytes), nil
	case '&':
		return s, nil
	case 'Q':
		v, err := commandText(s, false, 1)
		if err != nil {
			return "", err
		}
		return v[0], nil
	case 's':
		n := 1
		if m.all {
			n = strings.Count(s, m.from)
		}
		if growth := len(m.to) - len(m.from); growth > 0 && n > (16<<20-len(s))/growth {
			return "", errors.New("substitution result too large")
		}
		return strings.Replace(s, m.from, m.to, n), nil
	}
	return modifyPath(s, rune(m.kind), m.count), nil
}

func nestedModifier(src string, start int) (int, string) {
	if start >= len(src) || src[start] != ':' {
		return 0, ""
	}
	tail, _, ok := strings.Cut(src[start:min(len(src), start+16385)], "}")
	if !ok || strings.ContainsAny(tail, "\r\n{") || strings.Contains(tail, "$(") || strings.ContainsRune(tail, 96) {
		return 0, ""
	}
	if mods, _ := parseModifiers(tail, true); len(mods) > 0 {
		return start + 1, tail[1:]
	}
	return 0, ""
}

// Reserve ternary colons for the arithmetic parser. Bare ternaries
// still get Zsh's missing-colon diagnostic at expansion time.
func cutSliceBound(s string) (string, string, bool) {
	pending := 0
	for i, c := range s {
		switch c {
		case '?':
			pending++
		case ':':
			if pending == 0 {
				return s[:i], s[i+1:], true
			}
			pending--
		}
	}
	return s, "", false
}

var plainBoundParam = regexp.MustCompile(`\$\{#?(?:[a-zA-Z_][a-zA-Z0-9_]*|[0-9]+)\}`)
var sliceBoundText = regexp.MustCompile(`^[a-zA-Z0-9_.$() +*/%&|^~!<>=\t?:\[\]-]*$`)
var commandInBound = regexp.MustCompile(`\$\((?:[^(]|$)`)

// Locate the enclosing expansion across simple parameter reads in
// either bound. Keep all offsets relative to the original source.
func modifierBody(src string, at int) (int, string) {
	lo := max(0, at-16386)
	hi := min(len(src), at+16385)
	window := src[lo:hi]
	if strings.Contains(window, "}") {
		window = plainBoundParam.ReplaceAllStringFunc(window, func(s string) string { return strings.Repeat("_", len(s)) })
	}
	start := strings.LastIndex(window[:at-lo], "${")
	if start < 0 {
		return 0, ""
	}
	start += 2
	end := strings.IndexByte(window[start:], '}')
	if end < 0 || end > 16384 || lo+start+end < at || strings.ContainsAny(window[start:start+end], "{}\r\n") {
		return 0, ""
	}
	return lo + start, src[lo+start : lo+start+end]
}

var incompleteSubstitution = regexp.MustCompile(`^:g?s/[a-zA-Z0-9_ .-]*$`)
var simpleModifierText = regexp.MustCompile(`^[a-zA-Z0-9_ :&\t]*$`)

// Mask a modifier chain or the length field containing it. Check
// the parser offset and require an exact AST match during restoration.
func modifierMask(src string, at int) (int, string) {
	start, body := modifierBody(src, at)
	if body == "" {
		return 0, ""
	}
	skip := len(flagPrefix(body))
	start += skip
	body = body[skip:]
	name, tail, ok := strings.Cut(body, ":")
	if !ok || strings.ContainsAny(name, "{}") {
		return 0, ""
	}
	base, sub, has := strings.Cut(strings.TrimPrefix(name, "#"), "[")
	if !(namePattern.MatchString(base) || positionalName(base)) || has && !strings.HasSuffix(sub, "]") {
		return 0, ""
	}
	pos := start + len(name) + 1
	if pos > at {
		return 0, ""
	}
	if mods, _ := parseModifiers(":"+tail, true); len(mods) > 0 && !strings.ContainsAny(tail, "{}") {
		return pos, tail
	}
	// Leave the offset to the normal parser when possible. A colon after a length
	// (or a second modifier after an offset) is outside Bash syntax.
	offset, field, ok := cutSliceBound(tail)
	if !ok || offset == "" || modifierStart(offset[0]) || pos+len(offset) > at ||
		strings.ContainsRune(field, 96) {
		return 0, ""
	}
	if strings.TrimSpace(field) == "" && sliceBoundText.MatchString(plainBoundParam.ReplaceAllString(offset, "x")) && !commandInBound.MatchString(offset) {
		return pos, tail
	}
	pos += len(offset) + 1
	if pos > at {
		return 0, ""
	}
	chain := field
	if field != "" && !modifierStart(field[0]) {
		length, rest, more := cutSliceBound(field)
		if !more || !sliceBoundText.MatchString(plainBoundParam.ReplaceAllString(length, "x")) || commandInBound.MatchString(length) {
			return 0, ""
		}
		chain = rest
	}
	if strings.Contains(chain, "$(") || strings.ContainsAny(chain, "{}") {
		return 0, ""
	}
	// Keep simple invalid modifiers for expansion-time diagnostics,
	// after any offset and length errors have been reported.
	rest := ":" + chain
	_, used := scanModifiers(rest, true)
	if simpleModifierText.MatchString(rest[used:]) || incompleteSubstitution.MatchString(rest[used:]) {
		return pos, field
	}
	return 0, ""
}

// Do not let a malformed substitution fall back to arithmetic evaluation
// or expansion of the individual words inside its operands.
func startsSubstitution(s string) bool {
	for _, prefix := range []string{":s", ":gs"} {
		if strings.HasPrefix(s, prefix) && len(s) > len(prefix) {
			c := s[len(prefix)]
			return c > 32 && c < 127 && !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_')
		}
	}
	return false
}

func restoreModifiers(p *syntax.ParamExp, src string, masked map[int]bool) error {
	if p.Short || p.Slice == nil || p.Slice.Offset == nil {
		return nil
	}
	j := int(p.End().Offset()) - 1
	if j < 1 || j >= len(src) || src[j] != '}' {
		return nil
	}
	for _, field := range []*syntax.ArithmExpr{&p.Slice.Offset, &p.Slice.Length} {
		if *field == nil {
			continue
		}
		start := (*field).Pos()
		i := int(start.Offset())
		if i < 1 || i >= j || !masked[i] && !modifierStart(src[i]) {
			continue
		}
		if src[i-1] != ':' {
			// Preserve a space before a named arithmetic operand when the
			// printer regenerates a function or a native child's source.
			*field = groupedArithmetic(*field)
			continue
		}
		raw := src[i-1 : j]
		if masked[i] && field == &p.Slice.Length && !modifierStart(src[i]) {
			if bound, _, ok := cutSliceBound(src[i:j]); ok {
				raw = src[i+len(bound) : j]
			}
		}
		mods, used := scanModifiers(raw, true)
		// A masked length has already passed modifierMask. Keep its
		// diagnostics until expansion so an invalid bound takes priority.
		if used != len(raw) && !(masked[i] && field == &p.Slice.Length) {
			if startsSubstitution(raw[used:]) {
				return errors.New("bad substitution")
			}
			for _, mod := range mods {
				if mod.kind == 's' {
					return errors.New("unrecognized modifier")
				}
			}
		}
		*field = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{ValuePos: start, ValueEnd: p.Rbrace, Value: src[i:j]}}}
		if field == &p.Slice.Offset {
			p.Slice.Length = nil
		}
		delete(masked, i)
		break
	}
	return nil
}

func modifyPath(s string, mod rune, count int) string {
	switch mod {
	case 'a', 'A':
		if s == "" {
			return ""
		}
		path := filepath.Clean(s)
		if !filepath.IsAbs(s) {
			// Start at the physical directory even when PWD is a symlink.
			base, err := os.Getwd()
			if err != nil {
				return s
			}
			if real, err := filepath.EvalSymlinks(base); err == nil {
				base = real
			}
			path = filepath.Join(base, s)
		}
		if mod == 'A' {
			return resolveExistingPrefix(path)
		}
		return path
	case 'h', 't':
		path := strings.TrimRight(s, "/")
		if mod == 't' {
			end := len(path)
			for {
				last := strings.LastIndexByte(path[:end], '/')
				if last < 0 || count <= 1 {
					return path[last+1:]
				}
				end = len(strings.TrimRight(path[:last], "/"))
				if end == 0 {
					return path
				}
				count--
			}
		}
		if path == "" && s != "" {
			return "/"
		}
		if count > 0 {
			// The root counts as one component. Preserve separators
			// inside the retained prefix and trailing slashes on a full hit.
			if strings.HasPrefix(s, "/") {
				if count == 1 {
					return "/"
				}
				count--
			}
			for i := 1; i < len(path); i++ {
				if path[i] == '/' && path[i-1] != '/' {
					count--
					if count == 0 {
						return s[:i]
					}
				}
			}
			return s
		}
		last := strings.LastIndexByte(path, '/')
		if last < 0 {
			return "."
		}
		head := strings.TrimRight(path[:last], "/")
		if head == "" {
			if last == 1 {
				return "//"
			}
			return "/"
		}
		return head
	case 'r', 'e':
		dot := strings.LastIndexByte(s, '.')
		if dot > strings.LastIndexByte(s, '/') {
			if mod == 'e' {
				return s[dot+1:]
			}
			return s[:dot]
		}
		if mod == 'e' {
			return ""
		}
	}
	return s
}

// Zsh :A cleans dot segments before following symlinks. When the tail
// does not exist, resolve the longest existing prefix and keep the rest.
func resolveExistingPrefix(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	// Bound filesystem probes even for a long missing suffix.
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	resolved := "/"
	firstMissing := sort.Search(len(parts), func(i int) bool {
		prefix, err := filepath.EvalSymlinks("/" + strings.Join(parts[:i+1], "/"))
		if err != nil {
			return true
		}
		resolved = prefix
		return false
	})
	return filepath.Join(resolved, strings.Join(parts[firstMissing:], "/"))
}

// A short substitution may span several syntax nodes. Its operands
// are literal source, even when the Bash parser saw a parameter or a
// command. Merge only the nodes covered by the substitution.
func joinShortModifiers(parts []syntax.WordPart, src string) ([]syntax.WordPart, error) {
	parts = joinPositionals(parts, src)
	for i := 0; i+2 < len(parts); i++ {
		p, ok := parts[i].(*syntax.ParamExp)
		if !ok || !p.Short {
			continue
		}
		lit, ok := parts[i+1].(*syntax.Lit)
		if !ok {
			continue
		}
		anchor := i + 1
		suffix := lit.Value
		if p.Param.Value == "#" {
			suffix = strings.TrimLeft(suffix, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_")
		}
		if strings.HasPrefix(suffix, "[") {
			// A computed subscript spans several nodes. Leave those
			// intact for shortIndex and start at its closing literal.
			for ; anchor < len(parts) && anchor <= i+129; anchor++ {
				var found bool
				if lit, ok = parts[anchor].(*syntax.Lit); ok {
					_, suffix, found = strings.Cut(lit.Value, "]")
					if found {
						break
					}
				}
			}
			if anchor >= len(parts) || anchor > i+129 || lit == nil {
				continue
			}
		}
		if !strings.HasPrefix(suffix, ":") || !(strings.Contains(suffix, ":s") || strings.Contains(suffix, ":gs")) {
			continue
		}
		start, end := int(lit.Pos().Offset()), int(parts[len(parts)-1].End().Offset())
		if end > len(src) || end < start || !strings.HasPrefix(src[start:end], lit.Value) {
			return nil, errors.New("invalid modifier span")
		}
		pos := start + len(lit.Value) - len(suffix)
		_, used := parseModifiers(src[pos:end], false)
		if startsSubstitution(src[pos+used : end]) {
			return nil, errors.New("bad substitution")
		}
		if used <= len(suffix) {
			continue
		}
		last := anchor + 1
		for last < len(parts) && int(parts[last].End().Offset()) < pos+used {
			last++
		}
		if last >= len(parts) {
			return nil, errors.New("invalid modifier operand")
		}
		stop := parts[last].End()
		if int(stop.Offset()) > pos+used {
			if _, ok := parts[last].(*syntax.Lit); !ok {
				return nil, errors.New("invalid modifier boundary")
			}
		}
		if int(stop.Offset()) > end {
			return nil, errors.New("invalid modifier end")
		}
		parts[anchor] = &syntax.Lit{ValuePos: lit.Pos(), ValueEnd: stop, Value: src[start:stop.Offset()]}
		parts = append(parts[:anchor+1], parts[last+1:]...)
	}
	return parts, nil
}
