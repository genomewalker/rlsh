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
		return arg, false, nil
	}
	out := parameterEscapeWriter{byteMode: bytes}
	if !decodeEscapes(&out, arg, false, false, true) {
		return "", false, errCharacterRange
	}
	sep, _, _ := strings.Cut(out.String(), "\x00")
	var literal strings.Builder
	for i := 0; i < len(sep); i++ {
		c := sep[i]
		if c == 0x83 && i+1 < len(sep) {
			i++
			c = sep[i] ^ 0x20
			if c != 0 && (c < 0x83 || c > 0xa2) {
				return "", true, nil
			}
		} else if c >= 0x83 && c <= 0xa2 {
			return "", true, nil
		}
		literal.WriteByte(c)
	}
	return literal.String(), false, nil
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
func wordIndex(cfg *expand.Config, p *syntax.ParamExp, v expand.Variable, f searchFlags) (string, error) {
	var pos int
	if f.mode == 'w' {
		raw, err := shortIndexText(cfg, f.pattern)
		if err != nil || v.Kind == expand.Indexed || !f.words {
			return raw, err
		}
		pos, err = strconv.Atoi(raw)
		if err != nil {
			return "", errIndex
		}
	}
	spans, fields, err := f.spans(cfg, v.Str)
	if err != nil {
		return "", err
	}
	size := len(fields)
	if f.mode == 'w' {
		if f.custom {
			size = len(spans)
		}
		if size == 0 || v.Str == "" {
			return "0,0", nil
		}
		if pos < 0 {
			pos += size + 1
		}
		pos = min(size, max(1, pos)) - 1
		if pos >= len(spans) {
			return "0,0", nil
		}
	} else {
		if size == 0 && f.custom {
			return "0", nil
		}
		pat, err := searchPattern(cfg, p, f.pattern)
		if err != nil {
			return "", err
		}
		env, _ := cfg.Env.(wordEnv)
		match, err := f.matcher(pat, env.opts.extendedGlob)
		if err != nil {
			return "", err
		}
		last := f.mode == 'I' || f.mode == 'R'
		step := 1
		if last {
			step = -1
		}
		pos = f.start(size, last)
		if pos < 0 || pos >= size {
			if last {
				return "0", nil
			}
			return strconv.Itoa(size + 1), nil
		}
		for ; pos >= 0 && pos < size; pos += step {
			if match(fields[pos]) {
				f.nth--
				if f.nth == 0 {
					break
				}
			}
		}
		if pos < 0 || pos >= len(spans) || spans[pos].lo >= len(v.Str) {
			return "0", nil
		}
	}
	w := spans[pos]
	if f.mode != 'w' {
		w.hi = min(len(v.Str), w.lo+len(fields[pos]))
	}
	bytes := byteLocale(cfg.Env)
	left := strconv.Itoa(padLength(v.Str[:w.lo], bytes) + 1)
	if f.mode == 'i' || f.mode == 'I' {
		return left, nil
	}
	return left + "," + strconv.Itoa(padLength(v.Str[:w.hi], bytes)), nil
}
