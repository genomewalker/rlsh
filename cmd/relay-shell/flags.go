package main

import (
	"errors"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Keep the grammar deliberately small. The text is restored to the AST
// before printing child programs. No expansion value becomes source.
// Separators permit simple references and literal text. Accept escapes, but
// never consume a delimiter or the start of an expansion as an escape.
var (
	separatorText = regexp.MustCompile(`^(?:[^\n()$\x60\\]|\$(?:[a-zA-Z0-9_]+|\{[a-zA-Z0-9_]+\}|[$?*#@!-])|\\[a-zA-Z0-9\\])*\$?$`)
	// Widths and match numbers use the same read-only arithmetic subset.
	// Permit only simple parameters, never substitutions or assignments.
	numericFlagText = regexp.MustCompile(`^(?:[a-zA-Z0-9_ +*/%~<>()&|^!-]|[0-9]+#[a-zA-Z0-9_]+|\$(?:[a-zA-Z0-9_]+|\{#?[a-zA-Z0-9_]+\}))*$`)
	escapeText      = regexp.MustCompile(`^[oce]*$`)
	tokenText       = regexp.MustCompile(`^[cCn]*$`)
)

// Brackets close with their partner. Other delimiters close with
// themselves. Never scan past the first closing delimiter.
func flagArgument(raw string, valid *regexp.Regexp) (string, string, bool) {
	if raw == "" || !strings.ContainsRune(":/.[<(|+,;!=~#_%@", rune(raw[0])) {
		return "", raw, false
	}
	end := raw[:1]
	switch end {
	case "[":
		end = "]"
	case "<":
		end = ">"
	case "(":
		end = ")"
	}
	arg, rest, ok := strings.Cut(raw[1:], end)
	if !ok || !valid.MatchString(arg) {
		return "", raw, false
	}
	if valid == numericFlagText {
		depth := 0
		for _, c := range arg {
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth < 0 || depth > 64 {
				return "", raw, false
			}
		}
		if depth != 0 {
			return "", raw, false
		}
	}
	return arg, rest, true
}

// Recognize only the source prefix. The closing parenthesis may also
// terminate an argument, so it cannot be found with a simple IndexByte.
func flagPrefix(s string) string {
	raw := s
	switch {
	case strings.HasPrefix(s, "+"):
		raw = s[1:]
	case strings.HasPrefix(s, "("):
		raw = s[1:]
		for len(raw) != 0 && raw[0] != ')' {
			c := raw[0]
			raw = raw[1:]
			var valid *regexp.Regexp
			switch c {
			case 'j', 's':
				valid = separatorText
			case 'I':
				valid = numericFlagText
			case 'g':
				valid = escapeText
			case 'Z':
				valid = tokenText
			case 'l', 'r':
				pad, rest := parsePadding(raw, false)
				if pad == nil {
					return ""
				}
				raw = rest
				continue
			case 'q':
				if len(raw) > 0 && (raw[0] == '-' || raw[0] == '+') {
					raw = raw[1:]
				}
				continue
			default:
				if !strings.ContainsRune("AXbkvVULCoOu@fFMRBENSzQtP%inacwmWp-#D~", rune(c)) {
					return ""
				}
				continue
			}
			var ok bool
			_, raw, ok = flagArgument(raw, valid)
			if !ok {
				return ""
			}
		}
		if len(raw) == 0 || len(raw) == len(s)-1 {
			return ""
		}
		raw = raw[1:]
	}
	return s[:len(s)-len(strings.TrimLeft(raw, "~=^"))]
}

type paramFlags struct {
	occurrence              int
	occurrenceExprs         []string
	left, right             *paddingFlag
	rc, noRC                bool
	prompt                  *promptContext
	opts                    string
	quoteStyle              byte
	escapeOpts, textOpts    string
	byteMode                bool
	collate                 string
	forceSplit, noSplit     bool
	join, split             *string
	decodeJoin, decodeSplit bool
}

// Zsh evaluates every I flag, even when another I overrides it or
// the expansion has no pattern operator.
func (f *paramFlags) prepareOccurrence(cfg *expand.Config) error {
	for _, raw := range f.occurrenceExprs {
		f.occurrence = 0
		if strings.TrimSpace(raw) == "" {
			continue
		}
		expr, err := syntax.NewParser().Arithmetic(strings.NewReader(raw))
		if err != nil {
			return errors.New("invalid match number")
		}
		n, err := indexNumber(cfg, expr, 0)
		if err != nil {
			return errors.New("invalid match number")
		}
		if n < 0 {
			n = -n
		}
		f.occurrence = int(n)
	}
	return nil
}

func parseFlags(s string) (paramFlags, string) {
	var f paramFlags
	if strings.HasPrefix(s, "+") {
		f.opts = "+"
		return f, s[1:]
	}
	if !strings.HasPrefix(s, "(") {
		return expansionFlags(f, s)
	}
	raw := s[1:]
	decode := false
	for len(raw) > 0 && raw[0] != ')' {
		c := raw[0]
		raw = raw[1:]
		switch c {
		case 'q':
			f.opts += "q"
			if len(raw) != 0 && (raw[0] == '-' || raw[0] == '+') {
				f.quoteStyle = raw[0]
				raw = raw[1:]
				if strings.Contains(f.opts, "Q") {
					f.quoteStyle = '!'
				}
			}
		case 'b':
			if strings.Contains(f.opts, "Q") {
				f.quoteStyle = '!'
			} else {
				f.quoteStyle = 'b'
			}
			f.opts += "b"
		case 'z':
			f.textOpts = ""
			f.opts += "z"
		case 'g', 'Z':
			valid := escapeText
			if c == 'Z' {
				valid = tokenText
			}
			arg, rest, ok := flagArgument(raw, valid)
			if !ok {
				return paramFlags{}, s
			}
			raw = rest
			if c == 'g' {
				f.opts += "g"
				f.escapeOpts += arg
			} else if arg != "" {
				f.opts += "z"
				f.textOpts += arg
			}
		case 'I':
			if len(raw) < 2 {
				return paramFlags{}, s
			}
			arg, rest, ok := flagArgument(raw, numericFlagText)
			if !ok {
				return paramFlags{}, s
			}
			f.occurrenceExprs = append(f.occurrenceExprs, arg)
			raw = rest
		case 'l', 'r':
			var pad *paddingFlag
			pad, raw = parsePadding(raw, decode)
			if pad == nil {
				return paramFlags{}, s
			}
			if c == 'l' {
				f.left = pad
			} else {
				f.right = pad
			}
		case 'p':
			decode = true
		case 'j', 's', 'f', 'F':
			arg := "\n"
			if c == 'j' || c == 's' {
				if len(raw) == 0 {
					return paramFlags{}, s
				}
				var ok bool
				arg, raw, ok = flagArgument(raw, separatorText)
				if !ok {
					return paramFlags{}, s
				}
			}
			if c == 's' || c == 'f' {
				f.split, f.decodeSplit = &arg, decode && c == 's'
			} else {
				f.join, f.decodeJoin = &arg, decode && c == 'j'
			}
		default:
			f.opts += string(c)
		}
	}
	if raw == "" {
		return paramFlags{}, s
	}
	name := raw[1:]
	if strings.HasPrefix(name, "+") && len(name) > 1 {
		f.opts += "+"
		name = name[1:]
	}
	return expansionFlags(f, name)
}

// With (p), only a complete $name argument names a parameter. A
// missing name stays literal. Never decode escapes in the value or
// feed it back into the parser.
func flagString(arg string, env expand.Environ, sep string) string {
	if name, ok := strings.CutPrefix(arg, "$"); ok {
		if namePattern.MatchString(name) {
			v := env.Get(name)
			if v.IsSet() {
				switch v.Kind {
				case expand.Indexed:
					return strings.Join(v.List, sep)
				case expand.Associative:
					return strings.Join(paramFlags{}.entries(env, name, v.Map), sep)
				}
				return v.String()
			}
		} else if name != "" && strings.Trim(name, "0123456789") == "" {
			return env.Get(name).String()
		}
	}
	var out strings.Builder
	decodeEscapes(&out, arg, false, false, true)
	return out.String()
}

// A separator read from a variable can be much larger than the source.
func (f paramFlags) joinFields(fields []string, sep string) (string, error) {
	if f.join != nil {
		sep = *f.join
	}
	if len(fields) > 1 && len(sep) > (64<<20)/(len(fields)-1) {
		return "", errors.New("join separator result too large")
	}
	return strings.Join(fields, sep), nil
}

// Prefix switches apply after parenthesized flags. Doubling a switch
// disables it for this expansion even if its shell option is enabled.
func expansionFlags(f paramFlags, name string) (paramFlags, string) {
	base := strings.TrimLeft(name, "~=^")
	prefix := name[:len(name)-len(base)]
	if strings.Count(prefix, "~")%2 != 0 {
		f.opts += "~"
	}
	if n := strings.Count(prefix, "^"); n != 0 {
		f.rc, f.noRC = n%2 != 0, n%2 == 0
	}
	if n := strings.Count(prefix, "="); n != 0 {
		if n%2 != 0 {
			f.forceSplit = true
		} else {
			f.noSplit = true
		}
	}
	return f, base
}

func (f paramFlags) has(c string) bool { return strings.Contains(f.opts, c) }
func (f paramFlags) splits() bool      { return f.split != nil || f.has("z") || f.forceSplit }

func (f paramFlags) quoteLevel() (int, error) {
	level := strings.Count(f.opts, "q") + strings.Count(f.opts, "b")
	if level > 4 || f.quoteStyle == '!' || f.quoteStyle != 0 && level > 1 {
		return 0, errors.New("invalid quoting flags")
	}
	return level, nil
}

var errSplitLimit = errors.New("too many split fields")

func (f paramFlags) apply(values []string) ([]string, error) {
	return f.applyWithWarnings(values, nil)
}

func (f paramFlags) applyWithWarnings(values []string, warn func(error)) ([]string, error) {
	out := append([]string(nil), values...)
	if f.join != nil {
		joined, err := f.joinFields(out, "")
		if err != nil {
			return nil, err
		}
		out = []string{joined}
	}
	if f.split != nil {
		var parts []string
		for _, s := range out {
			// In the C locale an empty separator selects individual
			// bytes, including bytes within a valid UTF-8 sequence.
			if *f.split == "" && f.byteMode {
				if len(s) > maxArraySize-len(parts) {
					return nil, errSplitLimit
				}
				for i := 0; i < len(s); i++ {
					parts = append(parts, s[i:i+1])
				}
				continue
			}
			fields := strings.SplitN(s, *f.split, maxArraySize-len(parts)+1)
			if len(fields) > maxArraySize-len(parts) {
				return nil, errSplitLimit
			}
			parts = append(parts, fields...)
		}
		// With no fields the expansion remains an empty scalar. Later
		// quoting flags still see that value.
		if len(parts) == 0 {
			parts = []string{""}
		}
		out = parts
	}
	if last := strings.LastIndexAny(f.opts, "ULC"); last >= 0 {
		for i, s := range out {
			out[i] = parameterCase(s, f.opts[last], f.byteMode)
		}
	}
	if f.prompt != nil {
		for i, s := range out {
			out[i] = f.prompt.render(s)
		}
	}
	// q and Q cancel each other. The number of q flags still selects
	// the quoting style if the net operation is positive.
	level, err := f.quoteLevel()
	if err != nil {
		return nil, err
	}
	net := level - strings.Count(f.opts, "Q")
	if f.has("g") {
		for i, s := range out {
			decoded, err := parameterEscapes(s, f.escapeOpts, f.byteMode)
			if err != nil {
				return nil, err
			}
			out[i] = decoded
		}
	}
	if net < 0 {
		// Zsh scans every field before aborting. Preserve specific
		// diagnostics in order and issue the generic failure only once.
		var diagnostics unquoteError
		failed := false
		for i, s := range out {
			for n := -net; n > 0; n-- {
				v, err := scanCommandText(s, false, 1, f.opts)
				if messages, ok := err.(unquoteError); ok {
					// A following field resets a bare missing-brace error.
					// Keep its diagnostic even though expansion can proceed.
					if len(v) > 0 && i+1 < len(out) && !failed && warn != nil {
						warn(messages)
						s = v[0]
						break
					}
					failed = true
					for _, msg := range messages {
						if msg != invalidValue {
							diagnostics = append(diagnostics, msg)
						}
					}
					if i == len(out)-1 && messages.Error() == invalidValue {
						diagnostics = append(diagnostics, invalidValue)
					}
					break
				}
				if err != nil {
					return nil, err
				}
				if failed && i == len(out)-1 {
					diagnostics = append(diagnostics, invalidValue)
					break
				}
				if v[0] == s {
					break
				}
				s = v[0]
			}
			out[i] = s
		}
		if failed {
			return nil, diagnostics
		}
	}
	if net > 0 {
		for i, s := range out {
			switch f.quoteStyle {
			case 'b':
				out[i] = quotePattern(s)
			case '-', '+':
				out[i] = quoteMinimal(s, f.quoteStyle == '+', f.byteMode)
			default:
				out[i] = quoteParameterLocale(s, level, f.byteMode)
			}
		}
	}
	// Directory abbreviation needs the modified path. Defer the
	// final transformations until the caller has resolved it.
	if f.has("D") {
		return out, nil
	}
	return f.finish(out)
}

func (f paramFlags) finish(out []string) ([]string, error) {
	if f.has("V") {
		for i, s := range out {
			out[i] = visibleParameter(s, f.byteMode)
		}
	}
	// Tokenization sees the result of quoting and visibility conversion.
	if f.has("z") {
		var fields []string
		for _, s := range out {
			v, err := scanCommandText(s, true, maxArraySize-len(fields), f.textOpts)
			if err != nil {
				return nil, err
			}
			fields = append(fields, v...)
		}
		out = fields
	}
	if f.has("u") {
		multiple := len(out) > 1
		out = uniqueValues(out)
		// Removing duplicates from a multi-field expansion drops
		// the result when every field was empty.
		if multiple && len(out) == 1 && out[0] == "" {
			out = nil
		}
	}
	f.sortValues(out)
	return out, nil
}

func (f paramFlags) entries(env expand.Environ, name string, a map[string]string) []string {
	keys := make([]string, 0, len(a))
	for k := range a {
		keys = append(keys, k)
	}
	// Special tables without insertion history use deterministic ties.
	buckets := uint32(17)
	switch name {
	case "aliases", "galiases", "dis_aliases", "dis_galiases":
		buckets = aliasBuckets
	case "saliases", "dis_saliases":
		buckets = suffixBuckets
	case "functions", "dis_functions", "functions_source", "dis_functions_source":
		buckets = functionBuckets
	case "parameters":
		buckets = 151
	}
	for len(keys) >= int(buckets)*2 {
		buckets *= 4
	}
	jobOrder, historyOrder := false, false
	var groupOrder []string
	var order assocOrder
	if e, ok := env.(wordEnv); ok && e.machine != nil {
		jobOrder = jobParameterName(name) && e.machine.readonlyModuleParameter(name)
		historyOrder = name == "history" && !e.machine.localParameter(name)
		m := e.machine
		if name == "usergroups" && m.readonlyModuleParameter(name) && len(keys) == len(m.groupOrder) {
			groupOrder = m.groupOrder
		} else if m.aliasParameter(name) {
			order = m.aliasOrder
			if name == "saliases" || name == "dis_saliases" {
				order = m.suffixOrder
			}
		} else if name == "functions" || name == "dis_functions" || m.functionSourceParameter(name) {
			order = m.functionOrder
		} else if o := m.assocOrders[name]; len(o.Keys) == len(keys) {
			order = o
		}
	}
	if groupOrder != nil {
		copy(keys, groupOrder)
	} else if jobOrder {
		sortJobNumbers(keys)
	} else if historyOrder {
		sort.Slice(keys, func(i, j int) bool {
			a, _ := strconv.Atoi(keys[i])
			b, _ := strconv.Atoi(keys[j])
			return a > b
		})
	} else {
		order.sortKeys(keys, buckets)
	}
	if f.has("k") && !f.has("v") {
		return keys
	}
	var values []string
	for _, k := range keys {
		if f.has("k") {
			values = append(values, k)
		}
		values = append(values, a[k])
	}
	return values
}

func (o assocOrder) sortKeys(keys []string, buckets uint32) {
	var rank map[string]int
	if o.Buckets != 0 {
		buckets = o.Buckets
		rank = make(map[string]int, len(o.Keys))
		for i, k := range o.Keys {
			rank[k] = i + 1
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		x, y := parameterHash(a)%buckets, parameterHash(b)%buckets
		if x != y {
			return x < y
		}
		if rank[a] != rank[b] {
			return rank[a] > rank[b]
		}
		return a < b
	})
}

func defaultOperator(e *syntax.Expansion) bool {
	if e == nil {
		return false
	}
	switch e.Op {
	case syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AlternateUnset, syntax.AlternateUnsetOrNull,
		syntax.ErrorUnset, syntax.ErrorUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull:
		return true
	}
	return false
}

// The operator's word inherits outer double quotes. Only its direct
// literals treat \} as an escaped delimiter. Quoted subexpressions and
// values produced by substitutions have their own quoting rules.
var defaultEscapes = strings.NewReplacer("\\\\", "\\\\", "\\}", "}")

func defaultWord(w *syntax.Word, quoted bool) *syntax.Word {
	if !quoted || w == nil {
		return literalEscapes(w)
	}
	parts := make([]syntax.WordPart, 0, len(w.Parts))
	for _, part := range w.Parts {
		if v, ok := part.(*syntax.Lit); ok {
			lit := *v
			lit.Value = defaultEscapes.Replace(v.Value)
			part = &lit
		}
		parts = append(parts, part)
	}
	return &syntax.Word{Parts: []syntax.WordPart{&syntax.DblQuoted{Parts: parts}}}
}

// Keep source patterns separate from substitution data until the outer
// word is complete. A pattern can span several defaults and surrounding
// literals, so expanding filenames at the selection site would be early.
type defaultPattern []syntax.WordPart

func defaultField(cfg *expand.Config, w *syntax.Word) (string, defaultPattern, error) {
	active := false
	for _, part := range w.Parts {
		if lit, ok := part.(*syntax.Lit); ok && strings.ContainsAny(lit.Value, "*?[(|^#~<") {
			active = true
			break
		}
	}
	if !active {
		s, err := expand.Literal(cfg, w)
		return s, nil, err
	}
	var text strings.Builder
	var pattern defaultPattern
	for i, part := range w.Parts {
		if lit, ok := part.(*syntax.Lit); ok && (i != 0 || !strings.HasPrefix(lit.Value, "~")) {
			text.WriteString(lit.Value)
			pattern = append(pattern, lit)
			continue
		}
		// Substitutions run only once. Their output stays quoted even
		// when adjacent source text contains the same wildcard bytes.
		s, err := expand.Literal(cfg, &syntax.Word{Parts: []syntax.WordPart{part}})
		if err != nil {
			return "", nil, err
		}
		text.WriteString(s)
		pattern = append(pattern, &syntax.SglQuoted{Value: s})
	}
	return text.String(), pattern, nil
}

// Only carry a pattern through operations that preserve its field and
// quoting boundaries. Never infer wildcard positions from expanded data.
func (pat defaultPattern) converted(value string, flags paramFlags) defaultPattern {
	if len(pat) == 0 {
		return nil
	}
	var text strings.Builder
	var out defaultPattern
	mode := strings.LastIndexAny(flags.opts, "ULC")
	for _, part := range pat {
		lit, source := part.(*syntax.Lit)
		var s string
		if source {
			s = lit.Value
		} else {
			s = part.(*syntax.SglQuoted).Value
		}
		if mode >= 0 {
			s = parameterCase(s, flags.opts[mode], flags.byteMode)
		}
		text.WriteString(s)
		if source {
			out = appendPatternValue(out, s, false)
		} else {
			out = append(out, &syntax.SglQuoted{Value: s})
		}
	}
	if text.String() != value {
		return nil
	}
	return out
}

// A producer, background command or external redirect expands in a
// temporary scope. Later words there see writes until the stage is built.
func (env wordEnv) rememberDefault(name string) {
	if env.stageWrites != nil {
		env.machine.rememberVariable(env.stageWrites, name)
	}
}

// Assign the selected operand before applying display flags. An explicit
// split acts on the entire operand, even when (@) preserves output fields.
func (f paramFlags) assignArrayDefault(cfg *expand.Config, name, sep string, fields []string, associative, bytes bool) ([]string, error) {
	env, ok := cfg.Env.(wordEnv)
	if !ok || env.machine == nil || env.assignDefault == nil {
		return nil, errors.New("read-only environment")
	}
	m := env.machine
	if f.split != nil {
		value, err := f.joinFields(fields, sep)
		if err != nil {
			return nil, err
		}
		fields = nil
		if value != "" {
			fields, err = (paramFlags{split: f.split, byteMode: bytes}).apply([]string{value})
			if err != nil {
				return nil, err
			}
			// Boundary separators delimit the list. Repeated separators
			// inside it still produce empty elements.
			if len(fields) > 0 && fields[0] == "" {
				fields = fields[1:]
			}
			if n := len(fields); n > 0 && fields[n-1] == "" {
				fields = fields[:n-1]
			}
		}
	}
	if len(fields) > maxArraySize {
		return nil, errSplitLimit
	}
	env.rememberDefault(name)
	if associative || m.assoc[name] != nil {
		if len(fields)%2 != 0 {
			return nil, declarationError{message: "bad set of key/value pairs for associative array"}
		}
		pairs := make(map[string]string, len(fields)/2)
		var order assocOrder
		for i := 0; i < len(fields); i += 2 {
			k := fields[i]
			if _, ok := pairs[k]; !ok {
				order.insert(k)
			}
			pairs[k] = fields[i+1]
		}
		if err := m.setOrderedAssoc(name, pairs, order); err != nil {
			return nil, err
		}
		if associative {
			return f.entries(cfg.Env, name, pairs), nil
		}
	} else if err := m.setArray(name, append([]string(nil), fields...)); err != nil {
		return nil, err
	}
	return fields, nil
}

// Evaluate only the chosen branch. A substitution in the other branch
// must never run. Keep an existing array as separate fields until quoting
// and flags have been applied. Assign the original value before conversion.
func (result *wordResult) parameterDefault(cfg *expand.Config, p *syntax.ParamExp, name, sep string, values []string, set, arraySubject, assignable, quoted, forceSplit bool, arrayMode int, element *elementWrite) ([]string, bool, error) {
	e := p.Exp
	missing := !set
	switch e.Op {
	case syntax.DefaultUnsetOrNull, syntax.AlternateUnsetOrNull, syntax.ErrorUnsetOrNull, syntax.AssignUnsetOrNull:
		missing = missing || len(values) == 0 || !arraySubject && len(values) == 1 && values[0] == ""
	}
	if e.Op == syntax.AlternateUnset || e.Op == syntax.AlternateUnsetOrNull {
		if missing {
			return []string{""}, true, nil
		}
	} else if !missing {
		return values, false, nil
	}
	assigning := e.Op == syntax.AssignUnset || e.Op == syntax.AssignUnsetOrNull
	if assigning && !assignable && element == nil {
		return nil, false, errors.New("expected a scalar for default assignment")
	}
	if e.Op == syntax.ErrorUnset || e.Op == syntax.ErrorUnsetOrNull {
		message := ""
		if e.Word != nil {
			message = e.Word.Lit()
			if message == "" {
				// For a synthetic tree without a source span, print
				// the syntax. Never evaluate a diagnostic.
				var buf strings.Builder
				if err := syntax.NewPrinter().Print(&buf, e.Word); err != nil {
					return nil, false, err
				}
				message = buf.String()
			}
		}
		if message == "" {
			message = "parameter not set"
		}
		// The diagnostic names the selected parameter without display flags.
		node, param := *p, *p.Param
		param.Value = name
		if strings.HasPrefix(name, "$") {
			param.Value = ""
		}
		if raw := errorSubscript(e); raw != "" {
			param.Value += raw
		} else if p.Index != nil {
			// Print the index in parameter context so compound arithmetic
			// is rendered without evaluating it a second time.
			ref := &syntax.ParamExp{Dollar: p.Dollar, Param: &syntax.Lit{Value: "v"}, Index: p.Index}
			var index strings.Builder
			if err := syntax.NewPrinter(syntax.Minify(true)).Print(&index, ref); err != nil {
				return nil, false, err
			}
			param.Value += strings.TrimSuffix(strings.TrimPrefix(index.String(), "${v"), "}")
		}
		node.Param = &param
		return nil, false, expand.UnsetParameterError{Node: &node, Message: message}
	}
	word := defaultWord(e.Word, quoted)
	var value string
	env, _ := cfg.Env.(wordEnv)
	expandBraces := !quoted && !env.ignoreBraces() && word != nil && hasBrace(word)
	if e.Word != nil {
		// Evaluate substitutions once before distributing the resulting
		// fields over literal brace alternatives in the selected operand.
		// A split scalar assignment stores the unsplit value. Split only
		// the result, after command lookup and assignment.
		mode := defaultOperand
		if assigning && arrayMode == 0 && forceSplit {
			mode = unsplitAssignment
		}
		// Apply an explicit split to unquoted substitutions in the operand
		// so adjacent quoted text remains intact.
		operand := cfg
		if forceSplit && !assigning && !env.opts.shWordSplit {
			local := *cfg
			env.opts.shWordSplit = true
			local.Env = env
			operand = &local
		}
		words, err := result.expandWords(operand, !quoted && mode != unsplitAssignment, mode, word)
		if err != nil {
			return nil, false, err
		}
		values := make([]string, 0, len(words))
		for _, w := range words {
			variants := []*syntax.Word{w}
			if expandBraces && hasBrace(w) {
				variants, err = braceWords(w)
				if err != nil {
					return nil, false, err
				}
			}
			for _, v := range variants {
				if assigning && !expandBraces {
					v, err = directoryWord(cfg, v, false)
					if err != nil {
						return nil, false, err
					}
				}
				var field string
				var pattern defaultPattern
				// Look up a literal leading '=' in each selected variant
				// before assignment, flag conversion or outer concatenation.
				// Quoted and substituted '=' bytes remain data.
				if !quoted && !env.opts.noEquals && env.machine != nil && equalsWord(v) {
					field, err = expand.Literal(cfg, v)
					if err == nil {
						field, err = lookupEquals(field, env)
					}
				} else if !quoted && !assigning {
					field, pattern, err = defaultField(cfg, v)
				} else {
					field, err = expand.Literal(cfg, v)
				}
				if !quoted && !assigning {
					if pattern != nil || result.patterns != nil {
						if result.patterns == nil {
							result.patterns = make([]defaultPattern, len(values))
						}
						result.patterns = append(result.patterns, pattern)
					}
				}
				if err != nil {
					return nil, false, err
				}
				values = append(values, field)
			}
		}
		if !assigning {
			return values, true, nil
		}
		if arrayMode > 0 {
			// An unquoted null scalar supplies no key/value pairs.
			// Keep quoted empties and distinguish a zero-element array.
			if arrayMode > 1 && !result.keepEmpty && len(values) == 1 && values[0] == "" {
				values = nil
			}
			*result = wordResult{array: true}
			return values, true, nil
		}
		// Assignment stores and returns a scalar, even when its word
		// split into several fields. It loses quoted empty markers.
		*result = wordResult{}
		value = strings.Join(values, sep)
	} else {
		var err error
		value, err = arrayLiteral(cfg, word)
		if err != nil {
			return nil, false, err
		}
	}
	if assigning && arrayMode > 0 {
		if arrayMode == 1 {
			*result = wordResult{array: true}
			return []string{""}, true, nil
		}
		*result = wordResult{array: true}
		return nil, true, nil
	}
	if assigning {
		env, ok := cfg.Env.(wordEnv)
		if !ok || env.assignDefault == nil {
			return nil, false, errors.New("read-only environment")
		}
		env.rememberDefault(name)
		assign := env.assignDefault
		if element != nil {
			assign = func(name, value string) error { return element.assign(cfg, name, value) }
		}
		if err := assign(name, value); err != nil {
			return nil, false, err
		}
	}
	return []string{value}, true, nil
}

// A selected explicit array expansion keeps its boundaries even inside
// a quoted default. A bare array in the same position joins with spaces.
func explicitFields(w *syntax.Word) bool {
	if w == nil || len(w.Parts) != 1 {
		return false
	}
	p, ok := w.Parts[0].(*syntax.ParamExp)
	if !ok {
		return false
	}
	flags, name := parseFlags(p.Param.Value)
	idx, ok := p.Index.(*syntax.Word)
	return name == "@" || flags.has("@") || ok && idx.Lit() == "@"
}

func uniqueValues(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
