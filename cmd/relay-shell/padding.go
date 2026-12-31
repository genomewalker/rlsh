package main

import (
	"errors"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Padding is applied after sorting and path modifiers. Zsh measures characters
// in multibyte locales and bytes otherwise, preserving the original spelling.
type paddingFlag struct {
	expr, repeat, once        string
	width, repeatLen, onceLen int
	explicitOnce              bool
}

func parsePadding(raw string, decode bool) (*paddingFlag, string) {
	p := &paddingFlag{repeat: " "}
	for i, dst := range []*string{&p.expr, &p.repeat, &p.once} {
		if len(raw) == 0 || !strings.ContainsAny(raw[:1], ":/.") {
			if i == 0 {
				return nil, raw
			}
			break
		}
		var ok bool
		*dst, raw, ok = strings.Cut(raw[1:], raw[:1])
		if !ok {
			return nil, raw
		}
		if decode && i > 0 {
			var b strings.Builder
			decodeEscapes(&b, *dst, false, false, true)
			*dst = b.String()
		}
		if i == 2 {
			p.explicitOnce = true
		}
	}
	return p, raw
}

func padLength(s string, bytes bool) int {
	if bytes {
		return len(s)
	}
	return utf8.RuneCountInString(s)
}

func padCut(s string, n int, bytes bool) (string, string) {
	if bytes {
		return s[:n], s[n:]
	}
	for i := range s {
		if n == 0 {
			return s[:i], s[i:]
		}
		n--
	}
	return s, ""
}

func (p *paddingFlag) prepare(cfg *expand.Config, sep string, bytes bool) (int, error) {
	if p == nil || p.expr == "" {
		return 0, nil
	}
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(p.expr))
	if err != nil {
		return 0, errors.New("invalid padding width")
	}
	n, err := indexNumber(cfg, expr, 0)
	if n < 0 {
		n = -n
	}
	if err != nil || n > 1<<20 {
		return 0, errors.New("invalid or oversized padding width")
	}
	p.width = int(n)
	if p.repeat == "" {
		p.repeat = sep
	}
	if p.explicitOnce && p.once == "" {
		p.once = sep
	}
	p.repeatLen = padLength(p.repeat, bytes)
	p.onceLen = padLength(p.once, bytes)
	return p.width, nil
}

// The one-time string sits next to the value. Align partial repetitions
// to the same edge, taking the suffix on the left and prefix on the right.
func (p *paddingFlag) fit(s string, n int, left, bytes bool) string {
	edge := func(v string, size, keep int) string {
		if left {
			_, end := padCut(v, size-keep, bytes)
			return end
		}
		begin, _ := padCut(v, keep, bytes)
		return begin
	}
	if n >= p.width {
		return edge(s, n, p.width)
	}
	need := p.width - n
	once := p.once
	if need < p.onceLen {
		once = edge(once, p.onceLen, need)
	}
	need -= p.onceLen
	var part, full string
	if need > 0 && p.repeatLen > 0 {
		if r := need % p.repeatLen; r != 0 {
			part = edge(p.repeat, p.repeatLen, r)
		}
		full = strings.Repeat(p.repeat, need/p.repeatLen)
	}
	if left {
		return part + full + once + s
	}
	return s + once + full + part
}

func (f paramFlags) pad(cfg *expand.Config, sep string, values []string) ([]string, error) {
	bytes := byteLocale(cfg.Env)
	l, err := f.left.prepare(cfg, sep, bytes)
	if err != nil {
		return nil, err
	}
	r, err := f.right.prepare(cfg, sep, bytes)
	if err != nil {
		return nil, err
	}
	if l+r == 0 {
		return values, nil
	}
	if len(values) > (16<<20)/(l+r) {
		return nil, errors.New("padding result too large")
	}
	out := make([]string, len(values))
	for i, s := range values {
		n := padLength(s, bytes)
		switch {
		case n == l+r:
			out[i] = s
		case r == 0:
			out[i] = f.left.fit(s, n, true, bytes)
		case l == 0:
			out[i] = f.right.fit(s, n, false, bytes)
		default:
			a, b := padCut(s, n/2, bytes)
			out[i] = f.left.fit(a, n/2, true, bytes) + f.right.fit(b, n-n/2, false, bytes)
		}
	}
	return out, nil
}
