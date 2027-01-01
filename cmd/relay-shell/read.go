package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

type invalidReadName string

func (name invalidReadName) Error() string { return "not an identifier: " + string(name) }

type readOptions struct {
	buffer                     bool
	raw, array, echo, echoOnly bool
	delimiter                  string
	fd                         int
	explicitFD, keys, silent   bool
	count                      int
}

func parseRead(args []string, getln bool) (readOptions, []string, error) {
	o := readOptions{delimiter: "\n"}
	if getln {
		o.raw, o.buffer = true, true
	}
	completion := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if args[0] == "-" {
			if getln {
				args = args[1:]
			}
			break
		}
		if getln && startsWithDigit(args[0][1:]) {
			break
		}
		flags := args[0][1:]
		args = args[1:]
		if flags == "-" {
			break
		}
		for len(flags) > 0 {
			f := flags[0]
			flags = flags[1:]
			if getln {
				switch f {
				case 'n':
					continue
				case 'c', 'l':
					completion = true
					continue
				case 'A', 'e', 'E':
				default:
					return o, nil, fmt.Errorf("bad option: -%c", f)
				}
			}
			switch f {
			case 'z':
				o.buffer = true
			case 'r':
				o.raw = true
			case 'A':
				o.array = true
			case 'e', 'E':
				o.echo = true
				o.echoOnly = f == 'e' || (getln && o.echoOnly)
			case 's':
				o.silent = true
			case 'k':
				o.keys, o.count = true, 1
				value := flags
				if value == "" && len(args) > 0 {
					value = args[0]
				}
				if value != "" && value[0] >= '0' && value[0] <= '9' {
					count, err := strconv.Atoi(value)
					if err != nil {
						return o, nil, fmt.Errorf("read: number expected after -k: %s", value)
					}
					o.count = count
					if flags == "" {
						args = args[1:]
					} else {
						flags = ""
					}
				}
			case 'd', 'u':
				value := flags
				flags = ""
				if value == "" {
					if len(args) == 0 {
						return o, nil, fmt.Errorf("read: argument expected: -%c", f)
					}
					value, args = args[0], args[1:]
				}
				if f == 'd' {
					if value == "" {
						value = "\x00"
					}
					_, n := utf8.DecodeRuneInString(value)
					o.delimiter = value[:n]
				} else {
					fd, err := strconv.Atoi(value)
					if err != nil || fd < 0 {
						return o, nil, fmt.Errorf("read: invalid descriptor: %s", value)
					}
					o.fd, o.explicitFD = fd, true
				}
			default:
				return o, nil, fmt.Errorf("read: bad option: -%c", f)
			}
		}
	}
	if completion {
		return o, nil, fmt.Errorf("no loaded module provides read for completion context")
	}
	if getln && len(args) > 0 {
		if name, _, ok := strings.Cut(args[0], "?"); ok {
			args = append([]string{name}, args[1:]...)
		}
	}
	if len(args) == 0 {
		if o.array {
			args = []string{"reply"}
		} else {
			args = []string{"REPLY"}
		}
	}
	if o.keys {
		args = args[:1]
	}
	if o.array && len(args) > 1 {
		if getln {
			return o, nil, fmt.Errorf("only one array argument allowed")
		}
		return o, nil, fmt.Errorf("read: only one array argument allowed")
	}
	if o.echoOnly {
		return o, args, nil
	}
	for _, name := range args {
		base, sub, indexed := strings.Cut(name, "[")
		if !syntax.ValidName(base) || indexed && (len(sub) < 2 || strings.IndexByte(sub, ']') != len(sub)-1) {
			return o, nil, invalidReadName(name)
		}
	}
	return o, args, nil
}

// Never read ahead. A subsequent command can inherit this pipe or descriptor.
func readRecord(in io.Reader, o readOptions) (string, int, error) {
	var line []byte
	var ch [1]byte
	escaped := false
	for {
		_, err := io.ReadFull(in, ch[:])
		if err == io.EOF {
			return string(line), 1, nil
		}
		if err != nil {
			return "", 1, err
		}
		line = append(line, ch[0])
		if len(line) >= len(o.delimiter) && string(line[len(line)-len(o.delimiter):]) == o.delimiter {
			at := len(line) - len(o.delimiter)
			if len(o.delimiter) > 1 {
				escaped = false
				for j := at - 1; !o.raw && j >= 0 && line[j] == '\\'; j-- {
					escaped = !escaped
				}
			}
			if !escaped {
				return string(line[:at]), 0, nil
			}
			line = line[:at-1]
			escaped = false
			continue
		}
		escaped = !o.raw && !escaped && ch[0] == '\\'
	}
}

// A non-whitespace IFS character and adjacent IFS whitespace form one
// separator. Doubled whitespace in IFS behaves like a non-space separator.
// A scalar's final slot gets the remainder. An array gets every field,
// including the empty field after a trailing separator.
func readFields(line, ifs string, raw, byteMode bool, limit int) []string {
	return ifsFields(line, ifs, raw, byteMode, limit, true)
}

func ifsSpace(ifs string, r rune) bool {
	return (r == ' ' || r == '\t' || r == '\n') && strings.ContainsRune(ifs, r) && !strings.Contains(ifs, string(r)+string(r))
}

func ifsFields(line, ifs string, raw, byteMode bool, limit int, trimLeading bool) []string {
	space := func(r rune) bool { return ifsSpace(ifs, r) }
	var fields []string
	var word strings.Builder
	quoted, skipSpace, afterSpace := false, trimLeading, false
	for i := 0; i < len(line); {
		r, size := rune(line[i]), 1
		if !byteMode && r >= utf8.RuneSelf {
			r, size = utf8.DecodeRuneInString(line[i:])
		}
		part := line[i : i+size]
		i += size
		if !quoted && !raw && r == '\\' {
			quoted = true
			continue
		}
		if !quoted && strings.Contains(ifs, part) {
			ws := space(r)
			if ws && skipSpace {
				continue
			}
			if !ws && afterSpace {
				afterSpace = false
				continue
			}
			if len(fields)+1 != limit {
				fields = append(fields, word.String())
				word.Reset()
				skipSpace, afterSpace = true, ws
				continue
			}
		}
		quoted, skipSpace, afterSpace = false, false, false
		word.WriteString(part)
	}
	last := word.String()
	if len(fields)+1 == limit {
		last = strings.TrimRightFunc(last, space)
	}
	return append(fields, last)
}

func (m *machine) assignRead(cfg *expand.Config, name string, fields []string, array bool) error {
	base, sub, indexed := strings.Cut(name, "[")
	if !indexed {
		if array {
			return m.setArray(name, fields)
		}
		return m.assign(name, fields[0], m.types[name])
	}
	// The target can itself come from an expansion. Use the same
	// bounded, side-effect-free selectors as indirect parameters.
	index, err := indirectSubscript("["+sub, cfg.Env.Get(base).Kind == expand.Associative)
	if err != nil {
		return err
	}
	e := elementDecl{cfg: *cfg, key: name, assign: syntax.Assign{Name: &syntax.Lit{Value: base}, Index: index}}
	if array {
		e.setArrayValues(fields)
	} else {
		e.setValue(fields[0])
	}
	return m.declareElement("", declOptions{}, false, &e)
}

func (m *machine) readLine(cfg *expand.Config, args, assignments []string, files [descriptorLimit]*os.File) error {
	o, names, err := parseRead(args[1:], args[0] == "getln")
	if err != nil {
		return err
	}
	var input *os.File
	fromStack := o.buffer && !o.keys
	if !fromStack {
		if o.fd >= len(files) || files[o.fd] == nil {
			m.status = 1
			return nil
		}
		input = files[o.fd]
	}
	ifs := " \t\n\x00"
	if v := cfg.Env.Get("IFS"); v.IsSet() {
		ifs = v.String()
	}
	for _, a := range assignments {
		if value, ok := strings.CutPrefix(a, "IFS="); ok {
			ifs = value
		}
	}
	// In the C locale Zsh treats both IFS and -d as bytes.
	byteMode := true
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		value, _ := m.lookupVar(key)
		for _, a := range assignments {
			if v, ok := strings.CutPrefix(a, key+"="); ok {
				value = v
			}
		}
		if value != "" {
			byteMode = value == "C" || value == "POSIX"
			break
		}
	}
	if byteMode {
		o.delimiter = o.delimiter[:1]
	}
	var line string
	if fromStack {
		m.status = 1
		if n := len(m.bufferStack); n != 0 {
			line = string(m.bufferStack[n-1])
			m.bufferStack[n-1] = nil
			m.bufferStack = m.bufferStack[:n-1]
			if o.array {
				// Array reads stop at the record delimiter and report EOF
				// for a final unterminated record, even on the buffer stack.
				line, m.status, err = readRecord(strings.NewReader(line), o)
				if err != nil {
					return m.readError(err)
				}
			} else if line != "" {
				m.status = 0
			}
		}
	} else {
		line, m.status, err = readInput(input, o, byteMode, m.signals)
		if err != nil {
			return m.readError(err)
		}
	}
	if o.keys {
		if o.echo {
			if _, err := fmt.Fprint(os.Stdout, line); err != nil {
				return err
			}
			if o.echoOnly {
				return nil
			}
		}
		return m.assignRead(cfg, names[0], []string{line}, false)
	}
	limit := len(names)
	if o.array {
		limit = 0
	}
	fields := readFields(line, ifs, o.raw, byteMode, limit)
	for len(fields) < limit {
		fields = append(fields, "")
	}
	if o.echo {
		for _, v := range fields {
			fmt.Fprintln(os.Stdout, v)
		}
		if o.echoOnly {
			return nil
		}
	}
	if o.array {
		return m.assignRead(cfg, names[0], fields, true)
	}
	for i, name := range names {
		if err := m.assignRead(cfg, name, fields[i:i+1], false); err != nil {
			return err
		}
	}
	return nil
}
