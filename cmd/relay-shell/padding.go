package main

import (
	"errors"
	"sort"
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
	explicitOnce, decode      bool
}

func parsePadding(raw string, decode bool) (*paddingFlag, string) {
	p := &paddingFlag{repeat: " ", decode: decode}
	if raw == "" {
		return nil, raw
	}
	delim := raw[:1]
	valid := numericFlagText
	for i, dst := range []*string{&p.expr, &p.repeat, &p.once} {
		if !strings.HasPrefix(raw, delim) {
			break
		}
		var ok bool
		*dst, raw, ok = flagArgument(raw, valid)
		valid = separatorText
		if !ok {
			return nil, raw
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

//go:generate python3 gen_width.py

type padMeasure struct {
	bytes   bool
	display int
}

func (f paramFlags) measure(bytes bool) padMeasure {
	m := padMeasure{bytes: bytes}
	if !bytes {
		m.display = strings.Count(f.opts, "m")
	}
	return m
}

func (m padMeasure) cells(r rune) int {
	if r < utf8.RuneSelf {
		return 1
	}
	i := sort.Search(len(cellWidths), func(i int) bool { return cellWidths[i].start > r })
	n := cellWidths[i-1].cells
	if m.display > 1 {
		return min(1, n)
	}
	return n
}

func (m padMeasure) length(s string) int {
	if m.display == 0 {
		return padLength(s, m.bytes)
	}
	n := 0
	for _, r := range s {
		n += m.cells(r)
	}
	return n
}

// A wide character crossing the requested boundary is consumed whole.
// Slice the original bytes so invalid UTF-8 survives unchanged.
func (m padMeasure) cut(s string, n int) (string, string) {
	if m.display == 0 {
		return padCut(s, n, m.bytes)
	}
	for i, r := range s {
		if n <= 0 {
			return s[:i], s[i:]
		}
		n -= m.cells(r)
	}
	return s, ""
}

func (p *paddingFlag) prepare(cfg *expand.Config, sep string, m padMeasure) (int, error) {
	if p == nil || strings.TrimSpace(p.expr) == "" {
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
	if err != nil || n < 0 || n > 1<<20 {
		return 0, errors.New("invalid or oversized padding width")
	}
	p.width = int(n)
	if p.decode {
		p.repeat = flagString(p.repeat, cfg.Env, sep)
		p.once = flagString(p.once, cfg.Env, sep)
	}
	if p.repeat == "" {
		p.repeat = sep
	}
	if p.explicitOnce && p.once == "" {
		p.once = sep
	}
	p.repeatLen = m.length(p.repeat)
	p.onceLen = m.length(p.once)
	return p.width, nil
}

// The one-time string sits next to the value. Align partial repetitions
// to the same edge, taking the suffix on the left and prefix on the right.
func (p *paddingFlag) fit(s string, n int, left bool, m padMeasure) string {
	edge := func(v string, size, keep int) string {
		if left {
			_, end := m.cut(v, size-keep)
			return end
		}
		begin, _ := m.cut(v, keep)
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

// A one-cell repeat can include arbitrarily many combining marks.
// Bound its byte expansion before allocating, across both sides and all fields.
func (p *paddingFlag) reserve(n int, budget *int) bool {
	if p == nil || n >= p.width {
		return true
	}
	*budget -= len(p.once)
	if *budget < 0 {
		return false
	}
	need := p.width - n - p.onceLen
	if need > 0 && p.repeatLen > 0 {
		copies := (need-1)/p.repeatLen + 1
		if len(p.repeat) > *budget/copies {
			return false
		}
		*budget -= copies * len(p.repeat)
	}
	return true
}

func (f paramFlags) pad(cfg *expand.Config, sep string, values []string) ([]string, error) {
	m := f.measure(byteLocale(cfg.Env))
	l, err := f.left.prepare(cfg, sep, m)
	if err != nil {
		return nil, err
	}
	r, err := f.right.prepare(cfg, sep, m)
	if err != nil {
		return nil, err
	}
	if l+r == 0 {
		return values, nil
	}
	if len(values) > (16<<20)/(l+r) {
		return nil, errors.New("padding result too large")
	}
	budget := 64 << 20
	out := make([]string, len(values))
	for i, s := range values {
		n := m.length(s)
		if m.display != 0 && n != l+r {
			a, b := n, n
			if l > 0 && r > 0 {
				a, b = n/2, n-n/2
			}
			if !f.left.reserve(a, &budget) || !f.right.reserve(b, &budget) {
				return nil, errors.New("padding result too large")
			}
		}
		switch {
		case n == l+r:
			out[i] = s
		case r == 0:
			out[i] = f.left.fit(s, n, true, m)
		case l == 0:
			out[i] = f.right.fit(s, n, false, m)
		default:
			// Discard excess left cells before taking the middle.
			// Each cut rounds independently at a wide character.
			mid := n / 2
			if mid > l {
				_, s = m.cut(s, mid-l)
				mid = l
			}
			a, b := m.cut(s, mid)
			out[i] = f.left.fit(a, mid, true, m) + f.right.fit(b, n-n/2, false, m)
		}
	}
	return out, nil
}
