package main

import (
	"errors"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"regexp"
	"sort"
	"strings"
)

// Keep the grammar deliberately small. The text is restored to the AST
// before printing child programs. No expansion value becomes source.
var flagPrefix = regexp.MustCompile("^([+]|[(]([kvULoOu@fF]|[js](:[^:\\n()$\\x60\\\\]*:|/[^/\\n()$\\x60\\\\]*/|[.][^.\\n()$\\x60\\\\]*[.]))+[)])")

type paramFlags struct {
	opts        string
	join, split *string
}

func parseFlags(s string) (paramFlags, string) {
	var f paramFlags
	if strings.HasPrefix(s, "+") {
		f.opts = "+"
		return f, s[1:]
	}
	if !strings.HasPrefix(s, "(") {
		return f, s
	}
	raw, name, _ := strings.Cut(s[1:], ")")
	for len(raw) > 0 {
		c := raw[0]
		raw = raw[1:]
		switch c {
		case 'j', 's', 'f', 'F':
			arg := "\n"
			if c == 'j' || c == 's' {
				arg, raw, _ = strings.Cut(raw[1:], raw[:1])
			}
			if c == 's' || c == 'f' {
				f.split = &arg
			} else {
				f.join = &arg
			}
		default:
			f.opts += string(c)
		}
	}
	return f, name
}

func (f paramFlags) has(c string) bool { return strings.Contains(f.opts, c) }
func (f paramFlags) apply(values []string) ([]string, error) {
	out := append([]string(nil), values...)
	if f.join != nil {
		out = []string{strings.Join(out, *f.join)}
	}
	if f.split != nil {
		var parts []string
		for _, s := range out {
			fields := strings.SplitN(s, *f.split, maxArraySize+1)
			if len(fields) > maxArraySize-len(parts) {
				return nil, errors.New("too many split fields")
			}
			parts = append(parts, fields...)
		}
		out = parts
	}
	for i, s := range out {
		if f.has("U") {
			out[i] = strings.ToUpper(s)
		} else if f.has("L") {
			out[i] = strings.ToLower(s)
		}
	}
	if f.has("u") {
		seen := map[string]bool{}
		unique := out[:0]
		for _, v := range out {
			if !seen[v] {
				seen[v] = true
				unique = append(unique, v)
			}
		}
		out = unique
	}
	if f.has("O") {
		sort.Sort(sort.Reverse(sort.StringSlice(out)))
	} else if f.has("o") {
		sort.Strings(out)
	}
	return out, nil
}

func (f paramFlags) entries(a map[string]string) []string {
	keys := make([]string, 0, len(a))
	for k := range a {
		keys = append(keys, k)
	}
	sort.Strings(keys)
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

// Evaluate the fallback lazily, including any command substitutions.
func elementDefault(cfg *expand.Config, e *syntax.Expansion, value string, set bool) (string, error) {
	use := !set
	switch e.Op {
	case syntax.DefaultUnsetOrNull, syntax.AlternateUnsetOrNull:
		use = use || value == ""
	case syntax.DefaultUnset, syntax.AlternateUnset:
	default:
		return "", errors.New("unsupported array element expansion")
	}
	if e.Op == syntax.AlternateUnset || e.Op == syntax.AlternateUnsetOrNull {
		use = !use
		value = ""
	}
	if use {
		return arrayLiteral(cfg, e.Word)
	}
	return value, nil
}
