package main

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Formatting can amplify even tiny inputs. Bound both individual fields and
// the aggregate output, including repetitions sent to a variable.
const maxFormatField = 1 << 19
const maxFormatted = 16 << 20

type formatPass struct {
	m          *machine
	args       []string
	next, used int
	out        strings.Builder
}

func (p *formatPass) argument(pos int) (string, bool, error) {
	if pos != 0 {
		if pos > len(p.args) {
			return "", false, fmt.Errorf("%d: argument specifier out of range", pos)
		}
	} else {
		if p.next >= len(p.args) {
			return "", false, nil
		}
		p.next++
		pos = p.next
	}
	if p.used < pos {
		p.used = pos
	}
	return p.args[pos-1], true, nil
}

func (m *machine) formatNumber(s string, floating bool) (any, error) {
	s = strings.TrimSpace(s)
	if len(s) > 0 && (s[0] == '\'' || s[0] == '"') {
		n := 0
		if len(s) > 1 {
			n = int(s[1])
		}
		if floating {
			return float64(n), nil
		}
		return n, nil
	}
	if n, err := integerNumber(s); err == nil {
		if floating {
			return float64(n), nil
		}
		return n, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		if floating {
			return f, nil
		}
		return int(f), nil
	}
	env := wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc}
	n, _, err := integerValue(env, s)
	if err != nil {
		if strings.Contains(err.Error(), "division by zero") {
			return 0, fmt.Errorf("division by zero")
		}
		tail := strings.TrimLeft(s, "0123456789$")
		return 0, fmt.Errorf("bad math expression: operator expected at %c%s'", 96, tail)
	}
	if floating {
		return float64(n), nil
	}
	return n, nil
}

func formatDigits(s *string) (int, error) {
	i := 0
	for i < len(*s) && (*s)[i] >= '0' && (*s)[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, nil
	}
	n, err := strconv.Atoi((*s)[:i])
	*s = (*s)[i:]
	if err != nil || n > maxFormatField {
		return 0, fmt.Errorf("field too large")
	}
	return n, nil
}

func formatPosition(s *string) (int, error) {
	rest := *s
	n, err := formatDigits(&rest)
	if !strings.HasPrefix(rest, "$") {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, fmt.Errorf("0: argument specifier out of range")
	}
	*s = rest[1:]
	return n, nil
}

func (p *formatPass) field(s *string) (int, error) {
	if !strings.HasPrefix(*s, "*") {
		return formatDigits(s)
	}
	*s = (*s)[1:]
	pos, err := formatPosition(s)
	if err != nil {
		return 0, err
	}
	a, _, err := p.argument(pos)
	if err != nil {
		return 0, err
	}
	v, err := p.m.formatNumber(a, false)
	if err != nil {
		return 0, err
	}
	n := v.(int)
	if n < -maxFormatField || n > maxFormatField {
		return 0, fmt.Errorf("field too large")
	}
	return n, nil
}

// Parse directives before decoding escapes. A percent produced by an
// octal or hex escape must stay literal.
func (p *formatPass) run(s string, limit int) (stop bool, err error) {
	for s != "" {
		if p.out.Len() > limit {
			return true, fmt.Errorf("formatted output too large")
		}
		if s[0] != '%' {
			i := strings.IndexByte(s, '%')
			if i < 0 {
				i = len(s)
			}
			if !decodePrintBytes(&p.out, s[:i], true, false, false, formatLiteral) {
				return true, nil
			}
			s = s[i:]
			continue
		}
		start := s
		s = s[1:]
		if strings.HasPrefix(s, "%") {
			p.out.WriteByte('%')
			s = s[1:]
			continue
		}
		pos, err := formatPosition(&s)
		if err != nil {
			return true, err
		}
		flags := ""
		for s != "" && strings.IndexByte("#0-+ ", s[0]) >= 0 {
			if strings.IndexByte(flags, s[0]) < 0 {
				flags += s[:1]
			}
			s = s[1:]
		}
		width, err := p.field(&s)
		if err != nil {
			return true, err
		}
		if width < 0 {
			flags += "-"
			width = -width
		}
		prec := -1
		if strings.HasPrefix(s, ".") {
			s = s[1:]
			prec, err = p.field(&s)
			if err != nil {
				return true, err
			}
		}
		if s != "" && strings.ContainsAny(s[:1], "hlL") {
			s = s[1:]
		}
		var verb byte
		if s != "" {
			verb = s[0]
			s = s[1:]
		}
		if strings.IndexByte("sbqcnidouxXeEfgG", verb) < 0 {
			return true, fmt.Errorf("%s: invalid directive", start[:len(start)-len(s)])
		}
		a, ok, err := p.argument(pos)
		if err != nil {
			return true, err
		}
		switch verb {
		case 'n':
			if ok {
				if !namePattern.MatchString(a) {
					return true, fmt.Errorf("not an identifier: %s", a)
				}
				if err := p.m.assign(a, strconv.Itoa(p.out.Len()), p.m.types[a]); err != nil {
					return true, err
				}
			}
		case 's', 'b', 'q', 'c':
			switch verb {
			case 'b':
				var b strings.Builder
				stop = !decodePrintBytes(&b, a, true, false, false, formatArgument)
				a = b.String()
			case 'q':
				if ok {
					a = quoteParameter(a, 1)
				}
			case 'c':
				if a == "" {
					a = "\x00"
				} else {
					a = a[:1]
				}
				prec = -1
			}
			if prec >= 0 && len(a) > prec {
				a = a[:prec]
			}
			pad := ""
			if width > len(a) {
				pad = strings.Repeat(" ", width-len(a))
			}
			if strings.Contains(flags, "-") {
				p.out.WriteString(a)
				p.out.WriteString(pad)
			} else {
				p.out.WriteString(pad)
				p.out.WriteString(a)
			}
			if stop {
				return true, nil
			}
		default:
			floating := strings.IndexByte("eEfgG", verb) >= 0
			v, err := p.m.formatNumber(a, floating)
			if err != nil {
				p.out.WriteByte('0')
				p.m.reportCommandError("", err)
				return true, errFormatReported
			}
			if !floating {
				if verb == 'i' {
					verb = 'd'
				}
				if verb != 'd' {
					v = uint64(v.(int))
					flags = strings.NewReplacer("+", "", " ", "").Replace(flags)
					if verb == 'u' {
						verb = 'd'
					}
					if v == uint64(0) && verb != 'o' {
						flags = strings.ReplaceAll(flags, "#", "")
					}
				}
			} else if prec < 0 {
				prec = 6
			}
			spec := "%" + flags
			if width > 0 {
				spec += strconv.Itoa(width)
			}
			if prec >= 0 {
				spec += "." + strconv.Itoa(prec)
			}
			fmt.Fprintf(&p.out, spec+string(verb), v)
		}
	}
	return false, nil
}

var errFormatReported = fmt.Errorf("format error already reported")

func (m *machine) storeFormatted(name, value string) error {
	if namePattern.MatchString(name) {
		return m.assign(name, value, m.types[name])
	}
	key, sub, ok := strings.Cut(name, "[")
	if !ok || !namePattern.MatchString(key) || !strings.HasSuffix(sub, "]") {
		return fmt.Errorf("not an identifier: %s", name)
	}
	list := m.arrays[key]
	offset, err := arrayOffset(strings.TrimSuffix(sub, "]"), len(list))
	if err != nil || offset < 0 || m.assoc[key] != nil {
		return errIndex
	}
	list = append([]string(nil), list...)
	for len(list) <= offset {
		list = append(list, "")
	}
	list[offset] = value
	return m.setArray(key, list)
}

func (m *machine) runFormat(cmd string, args []string, out *os.File) int {
	fail := func(err error) int {
		if err != errFormatReported {
			m.reportCommandError(cmd, err)
		}
		return 1
	}
	var dest string
	save := cmd == "printf" && len(args) > 0 && args[0] == "-v"
	if save {
		if len(args) < 2 {
			return fail(fmt.Errorf("argument expected: -v"))
		}
		dest, args = args[1], args[2:]
	}
	if cmd == "printf" && len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return fail(fmt.Errorf("not enough arguments"))
	}
	format, args := args[0], args[1:]
	_, array := m.arrays[dest]
	var result strings.Builder
	var elements []string
	remaining := maxFormatted
	for {
		p := formatPass{m: m, args: args}
		stop, err := p.run(format, remaining)
		remaining -= p.out.Len()
		if remaining < 0 {
			return fail(fmt.Errorf("formatted output too large"))
		}
		if save {
			if array {
				if len(elements) >= maxArraySize {
					return fail(errIndex)
				}
				elements = append(elements, p.out.String())
			} else {
				result.WriteString(p.out.String())
			}
		} else if out != nil && p.out.Len() > 0 {
			if _, e := io.WriteString(out, p.out.String()); e != nil {
				return fail(e)
			}
		}
		if err != nil {
			return fail(err)
		}
		if stop || p.used == 0 || p.used >= len(args) {
			break
		}
		args = args[p.used:]
	}
	if save {
		if array {
			if err := m.setArray(dest, elements); err != nil {
				return fail(err)
			}
		} else if err := m.storeFormatted(dest, result.String()); err != nil {
			m.reportCommandError("", err)
			if strings.HasPrefix(err.Error(), "not an identifier:") {
				return 0
			}
			return 1
		}
	}
	return 0
}

var formatOperandName = regexp.MustCompile("[a-zA-Z_][a-zA-Z_0-9]*")

func (m *machine) formatOperands(args []string) []string {
	var env []string
	if len(m.vars) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	for _, arg := range args {
		if len(arg) > 4096 {
			continue
		}
		for _, k := range formatOperandName.FindAllString(arg, -1) {
			v, ok := m.vars[k]
			if !ok || seen[k] || len(v) > 4096 {
				continue
			}
			if _, err := integerNumber(v); err == nil {
				env = append(env, k+"="+v)
				seen[k] = true
			}
		}
	}
	return env
}
