package main

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Subscript separators keep $name literal. A doubled source backslash
// includes a quoting token that cannot occur in the value. With (p),
// Zsh compares decoded bytes up to NUL against its escaped representation
// of the value. Return true when no value can contain that separator.
func wordSeparator(arg string, decode, bytes bool) (string, bool, error) {
	if strings.Contains(arg, "\\\\") {
		return "", true, nil
	}
	if !decode {
		return metaEncode(arg), false, nil
	}
	out := parameterEscapeWriter{byteMode: bytes}
	if !decodeEscapes(&out, arg, false, false, true) {
		return "", false, errCharacterRange
	}
	sep, _, _ := strings.Cut(out.String(), "\x00")
	return sep, false, nil
}

// A separator may end inside an escape pair or UTF-8 sequence. Keep
// exact offsets for slicing, even though (i) counts complete characters.
type wordCut struct {
	source string
	wordSpan
}

// A mixed range can have one ordinary endpoint. Resolve it only after
// the caller has normalized negative and out-of-range indices.
func (w wordCut) bounds(start, end int, bytes bool) (int, int) {
	offset := func(n int) int {
		i := 0
		for ; n > 0 && i < len(w.source); n-- {
			i += metaWidth(w.source[i:], bytes)
		}
		return i
	}
	if w.lo < 0 {
		w.lo = offset(start)
	}
	if w.hi < 0 {
		w.hi = offset(end)
	}
	return w.lo, w.hi
}

// Size of the first character in a metafied string, including escapes.
func metaWidth(s string, bytes bool) int {
	if s[0] < utf8.RuneSelf || bytes && s[0] != 0x83 {
		return 1
	}
	var buf [utf8.UTFMax]byte
	var ends [utf8.UTFMax]int
	i := 0
	for n := range buf {
		c := s[i]
		i++
		if c == 0x83 && i < len(s) {
			c = s[i] ^ 0x20
			i++
		}
		buf[n], ends[n] = c, i
		if bytes || i == len(s) || utf8.FullRune(buf[:n+1]) {
			_, size := utf8.DecodeRune(buf[:n+1])
			return ends[size-1]
		}
	}
	return ends[0]
}

func metaCount(s string, end int, bytes bool) (int, bool) {
	n := 0
	for i := 0; i < end; {
		i += metaWidth(s[i:], bytes)
		if i > end {
			return n, false
		}
		n++
	}
	return n, true
}

func (f searchFlags) encodedSeparator() bool {
	// ASCII separators can only start and end on character boundaries
	// in the original value. Keep the common case on strings.SplitN.
	return f.custom && !f.unmatchable && strings.IndexFunc(f.separator, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0
}

func splitMetaWords(s, sep string, bytes bool) []string {
	var fields []string
	start := 0
	for i := 0; i < len(s); {
		match := strings.Index(s[i:], sep)
		if match < 0 {
			break
		}
		match += i
		for i < match {
			i += metaWidth(s[i:], bytes)
		}
		if i != match {
			continue // inside a character or an escape pair
		}
		fields = append(fields, s[start:i])
		if len(fields) >= maxArraySize {
			break
		}
		i += len(sep)
		start = i
	}
	return append(fields, s[start:])
}

// Search counts empty fields. Zsh then applies that ordinal to a walk
// that skips separators, keeping the length of the original match.
type wordSpan struct{ lo, hi int }

func (f searchFlags) spans(cfg *expand.Config, s string) ([]wordSpan, []string, error) {
	var fields []string
	bytes := byteLocale(cfg.Env)
	switch {
	case f.unmatchable:
		fields = []string{s}
	case f.custom && f.separator == "":
		for rest := s; len(rest) > 0 && len(fields) <= maxArraySize; {
			_, n := utf8.DecodeRuneInString(rest)
			if bytes {
				n = 1
			}
			fields = append(fields, rest[:n])
			rest = rest[n:]
		}
	case f.encodedSeparator():
		fields = splitMetaWords(s, f.separator, bytes)
	case f.custom:
		fields = strings.SplitN(s, f.separator, maxArraySize+1)
	default:
		ifs := " \t\n\x00"
		if v := cfg.Env.Get("IFS"); v.IsSet() {
			ifs = v.String()
		}
		// Ignore edge whitespace, retaining empty fields adjacent to
		// hard separators (including doubled whitespace in IFS).
		trimmed := strings.TrimRightFunc(s, func(r rune) bool { return ifsSpace(ifs, r) })
		if trimmed != "" {
			fields = ifsFields(trimmed, ifs, true, bytes, maxArraySize+1, true)
		}
	}
	if len(fields) > maxArraySize {
		return nil, nil, errors.New("too many words")
	}
	spans := make([]wordSpan, 0, len(fields))
	offset := 0
	for i, field := range fields {
		if i > 0 && f.custom {
			offset += len(f.separator)
		}
		if field == "" && i < len(fields)-1 {
			continue
		}
		if !f.custom {
			if field == "" {
				offset = len(s)
			} else {
				skip := strings.Index(s[offset:], field)
				if skip < 0 {
					return nil, nil, errIndex
				}
				offset += skip
			}
		}
		spans = append(spans, wordSpan{offset, offset + len(field)})
		offset += len(field)
	}
	return spans, fields, nil
}

// Numeric word subscripts clamp to the outermost word. A pattern search
// returns the entire matching word or its starting character position.
func wordIndex(cfg *expand.Config, p *syntax.ParamExp, v expand.Variable, f searchFlags) (string, *wordCut, error) {
	var pos int
	if f.mode == 'w' {
		raw, err := shortIndexText(cfg, f.pattern)
		if err != nil || v.Kind == expand.Indexed || !f.words {
			return raw, nil, err
		}
		pos, err = strconv.Atoi(raw)
		if err != nil {
			return "", nil, errIndex
		}
	}
	source := v.Str
	encoded := f.encodedSeparator()
	if encoded {
		source = metaEncode(source)
	}
	spans, fields, err := f.spans(cfg, source)
	if err != nil {
		return "", nil, err
	}
	size := len(fields)
	if f.mode == 'w' {
		if f.custom {
			size = len(spans)
		}
		if size == 0 || v.Str == "" {
			return "0,0", nil, nil
		}
		if pos < 0 {
			pos += size + 1
		}
		pos = min(size, max(1, pos)) - 1
		if pos >= len(spans) {
			return "0,0", nil, nil
		}
	} else {
		if size == 0 && f.custom {
			return "0", nil, nil
		}
		pat, err := searchPattern(cfg, p, f.pattern)
		if err != nil {
			return "", nil, err
		}
		env, _ := cfg.Env.(wordEnv)
		match, err := f.matcher(pat, env.opts.extendedGlob)
		if err != nil {
			return "", nil, err
		}
		last := f.mode == 'I' || f.mode == 'R'
		step := 1
		if last {
			step = -1
		}
		pos = f.start(size, last)
		if pos < 0 || pos >= size {
			if last {
				return "0", nil, nil
			}
			return strconv.Itoa(size + 1), nil, nil
		}
		for ; pos >= 0 && pos < size; pos += step {
			field := fields[pos]
			if encoded {
				field = metaDecode(field)
			}
			if match(field) {
				f.nth--
				if f.nth == 0 {
					break
				}
			}
		}
		if pos < 0 || pos >= len(spans) || spans[pos].lo >= len(source) {
			return "0", nil, nil
		}
	}
	w := spans[pos]
	if f.mode != 'w' {
		w.hi = min(len(source), w.lo+len(fields[pos]))
	}
	bytes := byteLocale(cfg.Env)
	var cut *wordCut
	var lo, hi int
	if encoded {
		var startOK, endOK bool
		lo, startOK = metaCount(source, w.lo, bytes)
		hi, endOK = metaCount(source, w.hi, bytes)
		if !startOK || !endOK {
			cut = &wordCut{source, w}
		}
	} else {
		lo = padLength(source[:w.lo], bytes)
		hi = padLength(source[:w.hi], bytes)
	}
	left := strconv.Itoa(lo + 1)
	if f.mode == 'i' || f.mode == 'I' {
		return left, nil, nil
	}
	return left + "," + strconv.Itoa(hi), cut, nil
}
