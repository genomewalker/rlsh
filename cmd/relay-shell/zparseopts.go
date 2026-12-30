package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"
)

type optionSpec struct {
	name, target, arg string
	repeat            bool
	dest              *optionSpec
}

type optionParser struct {
	remove, extract, strict, keep, mapping bool
	array, assoc                           string
	specs                                  map[string]*optionSpec
	ordered                                []*optionSpec
}

func parseSpec(raw string) (*optionSpec, error) {
	var name strings.Builder
	rest := raw
	for len(rest) > 0 && !strings.ContainsRune("+:=", rune(rest[0])) {
		if rest[0] == '\\' && len(rest) > 1 {
			rest = rest[1:]
		}
		name.WriteByte(rest[0])
		rest = rest[1:]
	}
	s := &optionSpec{name: name.String()}
	if strings.HasPrefix(rest, "+") {
		s.repeat = true
		rest = rest[1:]
	}
	arg, target, explicit := strings.Cut(rest, "=")
	if s.name == "" || (explicit && target == "") || (arg != "" && arg != ":" && arg != ":-" && arg != "::") {
		return nil, fmt.Errorf("invalid option description: %s", raw)
	}
	s.arg, s.target = arg, target
	return s, nil
}

func (p *optionParser) configure(args []string) error {
flags:
	for len(args) > 0 {
		a := args[0]
		switch a {
		case "-D":
			p.remove = true
		case "-E":
			p.extract = true
		case "-F":
			p.strict = true
		case "-K":
			p.keep = true
		case "-M":
			p.mapping = true
		case "-", "--":
			args = args[1:]
			break flags
		default:
			if !strings.HasPrefix(a, "-a") && !strings.HasPrefix(a, "-A") {
				break flags
			}
			target := a[2:]
			if target == "" {
				if len(args) < 2 {
					return fmt.Errorf("missing destination for %s", a)
				}
				args = args[1:]
				target = args[0]
			}
			if !syntax.ValidName(target) {
				return fmt.Errorf("invalid destination: %s", target)
			}
			if a[1] == 'a' {
				if p.array != "" {
					return fmt.Errorf("default array given more than once")
				}
				p.array = target
			} else {
				if p.assoc != "" {
					return fmt.Errorf("associative array given more than once")
				}
				p.assoc = target
			}
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return fmt.Errorf("missing option descriptions")
	}
	p.specs = make(map[string]*optionSpec)
	for _, raw := range args {
		s, err := parseSpec(raw)
		if err != nil {
			return err
		}
		if p.specs[s.name] != nil {
			return fmt.Errorf("option defined more than once: %s", s.name)
		}
		if s.target == "" && p.array == "" && p.assoc == "" {
			return fmt.Errorf("no destination for %s", s.name)
		}
		p.specs[s.name] = s
		p.ordered = append(p.ordered, s)
	}
	// Follow aliases once. A self-reference such as v=v is an ordinary array.
	for _, s := range p.ordered {
		if s.dest != nil {
			continue
		}
		d := s
		var path []*optionSpec
		for p.mapping && d.dest == nil {
			next := p.specs[d.target]
			if next == nil || next == d {
				break
			}
			if len(path) >= len(p.specs) {
				return fmt.Errorf("cyclic option mapping: %s", s.name)
			}
			path = append(path, d)
			d = next
		}
		if d.dest == nil {
			d.dest = d
		}
		for _, alias := range path {
			alias.dest = d.dest
		}
	}
	for _, s := range p.specs {
		if s.dest == s && s.target == "" {
			s.target = p.array
		}
	}
	return nil
}

// Last matching spec wins, including prefixes that take arguments.
// Only single-letter options can be stacked.
func (p *optionParser) match(word string) *optionSpec {
	for i := len(p.ordered) - 1; i >= 0; i-- {
		s := p.ordered[i]
		if word == s.name || (s.arg != "" && strings.HasPrefix(word, s.name)) {
			return s
		}
	}
	return nil
}

type optionHit struct {
	spec            *optionSpec
	spelling, value string
}

func (p *optionParser) scan(args []string) ([]optionHit, []string, error) {
	var hits []optionHit
	var rest []string
	first := make(map[*optionSpec]int)
	for len(args) > 0 {
		a := args[0]
		if a == "-" || a == "--" {
			if !p.extract {
				args = args[1:]
			}
			break
		}
		word, option := strings.CutPrefix(a, "-")
		if !option {
			if !p.extract {
				break
			}
			rest = append(rest, a)
			args = args[1:]
			continue
		}
		s := p.match(word)
		args = args[1:]
		for word != "" {
			if s == nil {
				_, size := utf8.DecodeRuneInString(word)
				s = p.specs[word[:size]]
				if s == nil {
					if p.strict {
						return nil, nil, fmt.Errorf("bad option: -%s", word)
					}
					rest = append(rest, a)
					if !p.extract {
						return hits, append(rest, args...), nil
					}
					break
				}
			}
			word = word[len(s.name):]
			hit := optionHit{spec: s.dest, spelling: "-" + s.name}
			if s.arg != "" {
				hit.value = word
				word = ""
				if hit.value == "" {
					if s.arg != "::" && len(args) == 0 {
						return nil, nil, fmt.Errorf("missing argument for option: %s", hit.spelling)
					}
					if len(args) > 0 && (s.arg != "::" || !strings.HasPrefix(args[0], "-")) {
						hit.value, args = args[0], args[1:]
					}
				}
			}
			if i, found := first[s.dest]; found && !s.dest.repeat {
				hits[i].value = hit.value
			} else {
				if len(hits) >= maxArraySize {
					return nil, nil, fmt.Errorf("too many option values")
				}
				first[s.dest] = len(hits)
				hits = append(hits, hit)
			}
			s = nil
		}
	}
	return hits, append(rest, args...), nil
}

// Validate every output and finish scanning before changing the caller's
// parameters, including when -F rejects a partially matched cluster.
func (m *machine) parseOptions(args []string) error {
	var p optionParser
	if err := p.configure(args); err != nil {
		return err
	}
	arrays := make(map[string][]string)
	if p.array != "" {
		arrays[p.array] = nil
	}
	for _, s := range p.specs {
		if name := s.dest.target; name != "" {
			arrays[name] = nil
		}
	}
	for name := range arrays {
		if name == p.assoc || !syntax.ValidName(name) || m.types[name] != "" || name == "pipestatus" || name == "PIPESTATUS" {
			return fmt.Errorf("invalid array destination: %s", name)
		}
	}
	if p.assoc != "" && (m.types[p.assoc] != "" || p.assoc == "pipestatus" || p.assoc == "PIPESTATUS" || pathScalar(p.assoc) != "") {
		return fmt.Errorf("invalid associative destination: %s", p.assoc)
	}
	hits, rest, err := p.scan(m.args)
	if err != nil {
		return err
	}
	values := make(map[string]*strings.Builder)
	for _, hit := range hits {
		s := hit.spec
		if p.assoc != "" {
			if values[s.name] == nil {
				values[s.name] = new(strings.Builder)
			}
			values[s.name].WriteString(hit.value)
		}
		if s.target == "" {
			continue
		}
		list := arrays[s.target]
		if s.arg == ":" {
			list = append(list, hit.spelling, hit.value)
		} else {
			list = append(list, hit.spelling+hit.value)
		}
		if len(list) > maxArraySize {
			return fmt.Errorf("too many option values")
		}
		arrays[s.target] = list
	}
	for name, list := range arrays {
		if p.keep && len(list) == 0 {
			continue
		}
		if err := m.setArray(name, list); err != nil {
			return err
		}
	}
	if p.assoc != "" {
		pairs := make(map[string]string)
		if p.keep {
			for k, v := range m.assoc[p.assoc] {
				pairs[k] = v
			}
		}
		for name, value := range values {
			pairs["-"+name] = value.String()
		}
		if err := m.setAssoc(p.assoc, pairs); err != nil {
			return err
		}
	}
	if p.remove {
		m.args = rest
	}
	return nil
}
