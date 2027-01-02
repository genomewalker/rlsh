package main

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// _values keeps a specification and queries the resulting state several
// times in one widget. Preserve definition order for _describe.
type valueCompletion struct {
	maxName                  int
	description, sep, argSep string
	separated, words         bool
	specs                    []*valueSpec
	index                    map[string]*valueSpec
	seen                     map[string]string
	current                  *valueSpec
}

type valueSpec struct {
	name, display string
	exclude       []string
	group         int // -V array: plain, required, optional
	arg           argumentAction
	inactive      bool
}

func parseValueSpecs(args []string) (*valueCompletion, error) {
	v := &valueCompletion{argSep: "=", index: make(map[string]*valueSpec), seen: make(map[string]string)}
options:
	for len(args) > 1 {
		switch args[0] {
		case "-w":
			v.words = true
			args = args[1:]
		case "-s", "-S":
			_, n := utf8.DecodeRuneInString(args[1])
			if args[0] == "-s" {
				v.separated, v.sep = true, args[1][:n]
			} else {
				v.argSep = args[1][:n]
			}
			args = args[2:]
		default:
			break options
		}
	}
	if len(args) < 2 {
		return nil, fmt.Errorf("compvalues: not enough arguments")
	}
	v.description = args[0]
	for _, raw := range args[1:] {
		spec := &valueSpec{}
		s := raw
		if strings.HasPrefix(s, "(") {
			list, rest, ok := strings.Cut(s[1:], ")")
			if !ok {
				return nil, fmt.Errorf("compvalues: invalid argument: %s", raw)
			}
			spec.exclude = strings.Fields(list)
			s = rest
		}
		s, repeat := strings.CutPrefix(s, "*")
		i := valueDelimiter(s, "[:")
		spec.name, s = s[:i], s[i:]
		if v.separated && v.sep == "" && len(strings.TrimPrefix(spec.name, "\\")) > 1 {
			return nil, fmt.Errorf("compvalues: no multi-letter values with empty separator allowed")
		}
		if !repeat {
			spec.exclude = append(spec.exclude, spec.name)
		}
		spec.display = spec.name
		if strings.HasPrefix(s, "[") {
			j := valueDelimiter(s, "]")
			if j == len(s) {
				return nil, fmt.Errorf("compvalues: invalid value definition: %s", raw)
			}
			spec.display += ":" + s[1:j]
			s = s[j+1:]
		}
		if s != "" {
			if s[0] != ':' {
				return nil, fmt.Errorf("compvalues: invalid value definition: %s", raw)
			}
			if v.separated && v.sep == "" {
				return nil, fmt.Errorf("compvalues: no value with argument with empty separator allowed")
			}
			spec.group = 1
			if strings.HasPrefix(s, "::") {
				spec.group = 2
			}
			desc, act := argumentField(s[spec.group:], ':')
			spec.arg = argumentAction{desc, strings.ReplaceAll(act, "\\:", ":"), spec.name}
		}
		v.specs = append(v.specs, spec)
		if v.index[spec.name] == nil {
			v.index[spec.name] = spec
			v.maxName = max(v.maxName, len(spec.name))
		}
	}
	return v, nil
}

func valueDelimiter(s, delims string) int {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if strings.IndexByte(delims, s[i]) >= 0 {
			return i
		}
	}
	return len(s)
}

// A negative argument offset means the argument separator hasn't appeared.
// With an empty separator, each recognized name ends a value immediately.
func (v *valueCompletion) next(s string) (spec *valueSpec, arg, end, next int) {
	arg, end, next = -1, len(s), -1
	if v.argSep == "" || v.separated && v.sep == "" {
		// Adjacent values or arguments use the shortest matching name.
		if v.sep != "" {
			if i := strings.Index(s, v.sep); i >= 0 {
				end, next = i, i+len(v.sep)
			}
		}
		for i := 1; i <= min(end, v.maxName); i++ {
			if spec = v.index[s[:i]]; spec != nil {
				if v.argSep != "" && strings.HasPrefix(s[i:], v.argSep) {
					return spec, i + len(v.argSep), len(s), -1
				}
				if v.sep == "" {
					next = i
				}
				if spec.group != 0 {
					arg = i
				}
				break
			}
		}
		return
	}
	i := strings.IndexAny(s, v.sep+v.argSep)
	if i < 0 {
		return v.index[s], -1, len(s), -1
	}
	spec = v.index[s[:i]]
	if !strings.HasPrefix(s[i:], v.argSep) {
		return spec, -1, i, i + len(v.sep)
	}
	arg = i + len(v.argSep)
	if v.separated {
		if spec == nil || spec.group == 0 {
			return spec, arg, len(s), arg
		}
		if j := strings.Index(s[arg:], v.sep); j >= 0 {
			end, next = arg+j, arg+j+len(v.sep)
		}
	}
	return
}

type valuePosition int

const (
	beforeValue valuePosition = iota
	atValue
	afterValue
	laterWord
)

// Return the part of PREFIX to ignore and whether the cursor is inside
// an argument. An exact match at the cursor remains available for completion.
func (v *valueCompletion) scan(s, suffix string, pos valuePosition) (ignore int, inside bool) {
	for offset := 0; offset < len(s); {
		part := s[offset:]
		spec, arg, end, next := v.next(part)
		if spec != nil {
			val := ""
			if arg >= 0 {
				val = part[arg:end]
				if next < 0 {
					val += suffix
				}
			}
			v.seen[spec.name] = val
			if pos != laterWord {
				for _, name := range spec.exclude {
					if other := v.index[name]; other != nil {
						other.inactive = true
					}
				}
			}
			if pos == atValue {
				if next < 0 {
					spec.inactive = false
					if arg >= 0 {
						if spec.group != 0 {
							v.current = spec
						}
						return offset + arg, true
					}
				} else {
					ignore = offset + next
				}
			}
		}
		if next < 0 {
			if pos == atValue && !v.separated && arg >= 0 {
				ignore = offset + arg
			}
			break
		}
		offset += next
	}
	return ignore, false
}

func (m *machine) initValues(v *valueCompletion) error {
	if v.words {
		cur, _ := m.lookupVar("CURRENT")
		current, _ := strconv.Atoi(cur)
		for i, word := range m.arrays["words"] {
			if i == 0 || i+1 == current {
				continue
			}
			pos := beforeValue
			if i+1 > current {
				pos = laterWord
			}
			v.scan(word, "", pos)
		}
	}
	prefix, _ := m.lookupVar("PREFIX")
	suffix, _ := m.lookupVar("SUFFIX")
	ignore, inside := v.scan(prefix, suffix, atValue)
	if ignore > 0 {
		if err := m.compset([]string{"-p", strconv.Itoa(utf8.RuneCountInString(prefix[:ignore]))}); err != nil {
			return err
		}
	}
	if v.separated && !inside && suffix != "" {
		end, more := len(suffix), ""
		if v.sep == "" {
			end, more = 0, suffix
		} else {
			if i := strings.Index(suffix, v.sep); i >= 0 {
				end, more = i, suffix[i+len(v.sep):]
			}
			if v.argSep != "" {
				if i := strings.Index(suffix, v.argSep); i >= 0 && i < end {
					end = i
				}
			}
		}
		if end < len(suffix) {
			if err := m.compset([]string{"-s", strconv.Itoa(utf8.RuneCountInString(suffix[end:]))}); err != nil {
				return err
			}
		}
		v.scan(more, suffix[:end], afterValue)
	}
	m.editing.completion.values = v
	return nil
}

func (m *machine) compvalues(args []string) error {
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("compvalues: can only be called from completion function")
	}
	m.status = 1
	if len(args) == 0 {
		return fmt.Errorf("compvalues: not enough arguments")
	}
	op, args := args[0], args[1:]
	c := m.editing.completion
	v := c.values
	if len(op) != 2 || op[0] != '-' {
		return fmt.Errorf("compvalues: invalid argument: %s", op)
	}
	if op != "-i" && v == nil {
		return fmt.Errorf("compvalues: no parsed state")
	}
	min, max := 1, 1
	switch op {
	case "-i":
		min, max = 2, len(args)
	case "-D":
		min, max = 2, 2
	case "-V":
		min, max = 3, 3
	case "-L":
		min, max = 3, 4
	case "-C", "-s", "-S", "-d", "-v":
	default:
		return fmt.Errorf("compvalues: invalid option: %s", op)
	}
	if len(args) < min {
		return fmt.Errorf("compvalues: not enough arguments")
	}
	if len(args) > max {
		return fmt.Errorf("compvalues: too many arguments")
	}
	var out []string
	switch op {
	case "-i":
		c.values = nil
		parsed, err := parseValueSpecs(args)
		if err != nil {
			return err
		}
		if err = m.initValues(parsed); err != nil {
			return err
		}
	case "-D", "-C", "-L":
		spec := v.current
		if op == "-L" {
			spec = v.index[args[0]]
			args = args[1:]
		}
		if spec == nil || spec.group == 0 {
			return nil
		}
		if op == "-C" {
			out = []string{spec.name}
		} else {
			out = []string{spec.arg.description, spec.arg.action, spec.name}[:len(args)]
		}
	case "-V":
		var groups [3][]string
		for _, spec := range v.specs {
			if !spec.inactive {
				groups[spec.group] = append(groups[spec.group], spec.display)
			}
		}
		for i, list := range groups {
			if err := m.setArray(args[i], list); err != nil {
				return err
			}
		}
	case "-s":
		if !v.separated {
			return nil
		}
		out = []string{v.sep}
	case "-S":
		out = []string{v.argSep}
	case "-d":
		out = []string{v.description}
	case "-v":
		seen := make(map[string]string, len(v.seen))
		for k, val := range v.seen {
			seen[k] = val
		}
		if err := m.setAssoc(args[0], seen); err != nil {
			return err
		}
	}
	for i, value := range out {
		if err := m.setVar(args[i], value); err != nil {
			return err
		}
	}
	m.status = 0
	return nil
}
