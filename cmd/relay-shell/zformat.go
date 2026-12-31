package main

import (
	"errors"
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func (m *machine) zformat(args []string) error {
	if len(args) < 3 {
		return errors.New("not enough arguments")
	}
	op, name, format := args[0], args[1], args[2]
	if len(op) != 2 || op[0] != '-' {
		return fmt.Errorf("invalid argument: %s", op)
	}
	if op != "-a" && op != "-f" && op != "-F" {
		return fmt.Errorf("invalid option: %s", op)
	}
	if !syntax.ValidName(name) {
		return fmt.Errorf("not an identifier: %s", name)
	}
	bytes := byteLocale(wordEnv{machine: m, shell: m.vars})
	if op == "-a" {
		rows, err := alignZformat(format, args[3:], bytes)
		if err != nil {
			return err
		}
		return m.styleArray(name, rows)
	}
	p := zformatter{m: m, format: format, bytes: bytes, byLength: op == "-F", values: map[byte]string{'%': "%", ')': ")"}}
	for _, s := range args[3:] {
		if len(s) < 2 || s[1] != ':' || strings.ContainsRune("0123456789-.", rune(s[0])) {
			return fmt.Errorf("invalid argument: %s", s)
		}
		p.values[s[0]] = s[2:]
	}
	if err := p.part(0, 0, true); err != nil {
		return err
	}
	return m.setVar(name, p.out.String())
}

var errZformatLimit = errors.New("zformat output too large")

// Only the label is escaped. Unpaired labels stay out of the width calculation.
func alignZformat(sep string, specs []string, bytes bool) ([]string, error) {
	if len(specs) > maxArraySize {
		return nil, errZformatLimit
	}
	rows := make([]string, len(specs))
	right := make([]string, len(specs))
	measure := (paramFlags{opts: "m"}).measure(bytes)
	width, total := 0, 0
	for i, s := range specs {
		var label strings.Builder
		for len(s) > 0 && s[0] != ':' {
			if s[0] == '\\' && len(s) > 1 {
				s = s[1:]
			}
			label.WriteByte(s[0])
			s = s[1:]
		}
		rows[i] = label.String()
		total += len(rows[i])
		if len(s) > 1 {
			right[i] = s[1:]
			total += len(sep) + len(right[i])
			width = max(width, measure.length(rows[i]))
		}
		if total > maxFormatted {
			return nil, errZformatLimit
		}
	}
	for i, r := range right {
		if r != "" {
			pad := width - measure.length(rows[i])
			total += pad
			if pad > maxFormatField || total > maxFormatted {
				return nil, errZformatLimit
			}
			rows[i] += strings.Repeat(" ", pad) + sep + r
		}
	}
	return rows, nil
}

type zformatter struct {
	m               *machine
	format          string
	pos             int
	values          map[byte]string
	bytes, byLength bool
	encoded         [256]string
	lengths         [256]int
	out             strings.Builder
}

func (p *zformatter) number() (int, bool, error) {
	start, n := p.pos, 0
	for p.pos < len(p.format) && p.format[p.pos] >= '0' && p.format[p.pos] <= '9' {
		n = n*10 + int(p.format[p.pos]-'0')
		if n > maxFormatField {
			return 0, false, errZformatLimit
		}
		p.pos++
	}
	return n, p.pos > start, nil
}

func (p *zformatter) test(key byte, n int) (bool, error) {
	value := p.values[key]
	if p.byLength {
		if p.lengths[key] == 0 && value != "" {
			p.lengths[key] = (paramFlags{opts: "m"}).measure(p.bytes).length(value)
		}
		if n < 0 {
			return p.lengths[key] <= -n, nil
		}
		return p.lengths[key] > n, nil
	}
	env := wordEnv{machine: p.m, shell: p.m.vars, arrays: p.m.arrays, assoc: p.m.assoc, opts: p.m.options()}
	got, err := letValue(p.m, env, strings.TrimSpace(value))
	return got == n, err
}

// Parse both alternatives to consume nested delimiters. Only the selected
// alternative may evaluate arithmetic or append to the result.
func (p *zformatter) part(stop byte, depth int, emit bool) error {
	if depth > 64 {
		return errors.New("zformat nesting too deep")
	}
	for p.pos < len(p.format) {
		start := p.pos
		c := p.format[p.pos]
		p.pos++
		if depth != 0 && c == stop {
			return nil
		}
		if c != '%' {
			if emit {
				if p.out.Len() >= maxFormatted {
					return errZformatLimit
				}
				p.out.WriteByte(c)
			}
			continue
		}
		neg := p.pos < len(p.format) && p.format[p.pos] == '-'
		if neg {
			p.pos++
		}
		width, hasWidth, err := p.number()
		if err != nil {
			return err
		}
		if neg {
			width = -width
		}
		prec := -1
		if p.pos < len(p.format) && p.format[p.pos] == '.' {
			p.pos++
			v, ok, err := p.number()
			if err != nil {
				return err
			}
			if ok {
				prec = v
			}
		}
		var key byte
		if p.pos < len(p.format) {
			key = p.format[p.pos]
			p.pos++
		}
		if key == '(' && p.pos+1 < len(p.format) {
			minus := p.format[p.pos] == '-'
			if minus {
				p.pos++
			}
			test, ok, err := p.number()
			if err != nil {
				return err
			}
			if !hasWidth && (ok || minus) {
				width = test
				if minus {
					width = -max(1, width)
				}
			}
			if p.pos+1 >= len(p.format) {
				return errors.New("incomplete zformat condition")
			}
			which, delim := p.format[p.pos], p.format[p.pos+1]
			p.pos += 2
			yes := false
			if emit {
				yes, err = p.test(which, width)
				if err != nil {
					return err
				}
			}
			if err := p.part(delim, depth+1, emit && yes); err != nil {
				return err
			}
			if err := p.part(')', depth+1, emit && !yes); err != nil {
				return err
			}
			continue
		}
		if !emit {
			continue
		}
		value, ok := p.values[key]
		if !ok {
			value = p.format[start:p.pos]
			width = 0
			prec = -1
		}
		if ok {
			// Field widths use Zsh's internal encoded bytes, unlike -F conditions.
			if p.encoded[key] == "" && value != "" {
				p.encoded[key] = metaEncode(value)
			}
			value = p.encoded[key]
		}
		if prec >= 0 && len(value) > prec {
			value = value[:prec]
		}
		pad := max(0, max(width, -width)-len(value))
		if len(value)+pad > maxFormatted-p.out.Len() {
			return errZformatLimit
		}
		if width < 0 {
			p.out.WriteString(strings.Repeat(" ", pad))
		}
		if ok {
			value = metaDecode(value)
		}
		p.out.WriteString(value)
		if width > 0 {
			p.out.WriteString(strings.Repeat(" ", pad))
		}
	}
	if depth != 0 {
		return errors.New("incomplete zformat condition")
	}
	return nil
}
