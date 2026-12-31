package main

import (
	"strconv"
	"strings"
)

// Justification changes expansions, not the value used by appends, exports
// or typeset -p. -L and -Z may coexist (strip zeroes, then left justify).
type justifyMode uint8

const (
	justifyLeft justifyMode = 1 << iota
	justifyRight
	justifyZeros
	maxJustifyWidth = 1 << 20
)

type justification struct {
	Mode  justifyMode
	Width int
}

func justifyBit(c byte) justifyMode {
	switch c {
	case 'L':
		return justifyLeft
	case 'R':
		return justifyRight
	case 'Z':
		return justifyZeros
	}
	return 0
}

func widthFlag(s string) bool {
	return len(s) > 1 && s[0] == '-' && justifyBit(s[len(s)-1]) != 0
}

func (opts *declOptions) parseJustify(variant, f string) (string, error) {
	var rest strings.Builder
	rest.WriteByte(f[0])
	for i := 1; i < len(f); i++ {
		bit := justifyBit(f[i])
		if bit == 0 {
			rest.WriteByte(f[i])
			continue
		}
		if f[0] == '+' {
			opts.clearJustify |= bit
			continue
		}
		opts.justify.Mode |= bit
		if startsWithDigit(f[i+1:]) {
			n, err := strconv.Atoi(f[i+1:])
			if err != nil || n > maxJustifyWidth {
				return "", declarationOptionError{variant, "bad width value: " + f[i+1:]}
			}
			opts.justify.Width = n
			break
		}
	}
	return rest.String(), nil
}

func (m *machine) markJustify(k string, j justification) {
	if j == (justification{}) {
		delete(m.justifications, k)
		return
	}
	if m.justifications == nil {
		m.justifications = make(map[string]justification)
	}
	m.justifications[k] = j
}

func (m *machine) changeJustify(k string, opts declOptions) {
	j := m.justifications[k]
	j.Mode &^= opts.clearJustify
	add := opts.justify.Mode
	switch {
	case add&justifyRight != 0 && add != justifyRight:
		j.Mode = 0
	case add == justifyRight:
		j.Mode = justifyRight
	case add != 0:
		j.Mode = j.Mode&^justifyRight | add
	}
	if opts.justify.Width > 0 {
		j.Width = opts.justify.Width
	}
	m.markJustify(k, j)
}

func (j justification) format(v string, bytes bool) string {
	if j.Mode == 0 || j.Width <= 0 || j.Width > maxJustifyWidth {
		return v
	}
	if j.Mode&justifyLeft != 0 {
		strip := " \t"
		if j.Mode&justifyZeros != 0 {
			strip = "0"
		}
		v = strings.TrimLeft(v, strip)
		if n := padLength(v, bytes); n < j.Width {
			return v + strings.Repeat(" ", j.Width-n)
		}
		s, _ := padCut(v, j.Width, bytes)
		return s
	}
	n := padLength(v, bytes)
	if n >= j.Width {
		_, s := padCut(v, n-j.Width, bytes)
		return s
	}
	if j.Mode == justifyZeros {
		trimmed := strings.TrimLeft(v, " \t")
		if startsWithDigit(trimmed) {
			return v[:len(v)-len(trimmed)] + strings.Repeat("0", j.Width-n) + trimmed
		}
	}
	return strings.Repeat(" ", j.Width-n) + v
}

func (j justification) flags() string {
	var flags []string
	for _, c := range []byte("LRZ") {
		if j.Mode&justifyBit(c) == 0 {
			continue
		}
		f := string(c)
		if j.Width > 0 {
			f += strconv.Itoa(j.Width)
		}
		flags = append(flags, f)
	}
	return strings.Join(flags, " -")
}

func (j justification) description() string {
	var desc string
	if j.Mode&justifyLeft != 0 {
		desc += "-left"
	}
	if j.Mode&justifyRight != 0 {
		desc += "-right_blanks"
	}
	if j.Mode&justifyZeros != 0 {
		desc += "-right_zeros"
	}
	return desc
}

// An omitted width is fixed on the first assignment. Zsh measures the
// internal escaped byte representation here, even in a multibyte locale.
func inferredWidth(v string) int {
	n := len(v)
	for i := 0; i < len(v) && n < maxJustifyWidth; i++ {
		if c := v[i]; c == 0 || c >= 0x83 && c <= 0xa2 {
			n++
		}
	}
	return min(n, maxJustifyWidth)
}
