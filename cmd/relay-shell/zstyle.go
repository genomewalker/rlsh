package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Keep definitions in lookup order, including the original position on
// replacement. Only -e definitions are interpreted as shell code.
type styleRule struct {
	Pattern, Name     string
	Values            []string
	Eval, Extended    bool
	matcher           zMatcher
	components, score int
}

func (s *styleRule) compile() error {
	if len(s.Values) > maxArraySize {
		return errors.New("too many style values")
	}
	matcher, err := compileZPattern(s.Pattern, s.Extended)
	if err != nil {
		return err
	}
	s.matcher = matcher
	s.components, s.score = 0, 0
	for part := range strings.SplitSeq(s.Pattern, ":") {
		s.components++
		switch {
		case part == "*":
		case strings.ContainsAny(part, "*?[(<") || s.Extended && strings.ContainsAny(part, "^#~"):
			s.score++
		default:
			s.score += 2
		}
	}
	return nil
}

func styleOrder(a, b styleRule) int {
	return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(b.components, a.components), cmp.Compare(b.score, a.score))
}

func (m *machine) defineStyle(s styleRule) error {
	if err := s.compile(); err != nil {
		return err
	}
	at := len(m.styles)
	for i, old := range m.styles {
		if old.Name == s.Name && old.Pattern == s.Pattern {
			m.styles[i] = s
			slices.SortStableFunc(m.styles, styleOrder)
			return nil
		}
		if at == len(m.styles) && styleOrder(s, old) < 0 {
			at = i
		}
	}
	if len(m.styles) >= maxArraySize {
		return errors.New("too many style definitions")
	}
	m.styles = slices.Insert(m.styles, at, s)
	return nil
}

// Send definitions in the native child header, never via an inherited
// environment variable or executable shell prelude.
func (m *machine) childStyles() string {
	raw, _ := json.Marshal(m.styles)
	return "@styles:" + string(raw) + "\n"
}
func (m *machine) loadStyles(header string) error {
	var rules []styleRule
	if json.Unmarshal([]byte(header), &rules) != nil || len(rules) > maxArraySize {
		return errors.New("invalid child styles")
	}
	for i := range rules {
		if err := rules[i].compile(); err != nil {
			return err
		}
	}
	m.styles = rules
	return nil
}

func (m *machine) styleValues(context, name string) ([]string, bool, error) {
	for _, s := range m.styles {
		if s.Name != name || !s.matcher.matches(context) {
			continue
		}
		if !s.Eval {
			return s.Values, true, nil
		}
		if err := m.unsetVar("reply"); err != nil {
			return nil, false, err
		}
		defer m.unsetVar("reply")
		if err := m.runBuiltinText([]string{"eval", "--", strings.Join(s.Values, " ")}); err != nil {
			return nil, false, err
		}
		if v, ok := m.arrays["reply"]; ok {
			return v, true, nil
		}
		if v, ok := m.lookupVar("reply"); ok {
			return []string{v}, true, nil
		}
		break
	}
	return nil, false, nil
}

func styleQuote(v string) string {
	if v != "" && strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_./:,+-@%!") == "" {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'"
}

func (m *machine) listStyles(list bool, args []string) error {
	var filter zMatcher
	if len(args) > 0 {
		var err error
		filter, err = compileZPattern(args[0], m.options().extendedGlob)
		if err != nil {
			return err
		}
	}
	if len(args) == 2 {
		m.status = 1
	}
	for i, s := range m.styles {
		if len(args) == 2 && args[1] != s.Name {
			continue
		}
		m.status = 0
		if len(args) > 0 && !filter.matches(s.Pattern) {
			continue
		}
		if list {
			fmt.Print("zstyle ")
			if s.Eval {
				fmt.Print("-e ")
			}
			fmt.Print(styleQuote(s.Pattern), " ", styleQuote(s.Name))
		} else {
			if i == 0 || s.Name != m.styles[i-1].Name {
				fmt.Println(s.Name)
			}
			if s.Eval {
				fmt.Print("(eval)  ")
			} else {
				fmt.Print("        ")
			}
			fmt.Print(s.Pattern)
		}
		for _, v := range s.Values {
			fmt.Print(" ", styleQuote(v))
		}
		fmt.Println()
	}
	return nil
}

func (m *machine) styleArray(name string, values []string) error {
	if _, ok := m.assoc[name]; !ok {
		return m.setArray(name, slices.Clone(values))
	}
	if len(values)%2 != 0 {
		return errMissingPair
	}
	pairs := make(map[string]string, len(values)/2)
	for i := 0; i < len(values); i += 2 {
		pairs[values[i]] = values[i+1]
	}
	return m.setAssoc(name, pairs)
}

func (m *machine) getStyle(args []string) error {
	seen := make(map[string]bool)
	var values []string
	if len(args) == 3 {
		m.status = 1
	}
	for _, s := range m.styles {
		key := s.Pattern
		if len(args) > 1 {
			if args[1] != s.Pattern {
				continue
			}
			key = s.Name
			if len(args) == 3 {
				if args[2] != s.Name {
					continue
				}
				m.status = 0
				values = s.Values
				break
			}
		}
		if !seen[key] {
			seen[key] = true
			values = append(values, key)
		}
	}
	return m.styleArray(args[0], values)
}

func styleTrue(v string) bool { return v == "1" || v == "on" || v == "yes" || v == "true" }

func (m *machine) zstyle(a []string) error {
	if len(a) == 0 {
		return m.listStyles(false, nil)
	}
	op := a[0]
	if strings.HasPrefix(op, "-") {
		a = a[1:]
	} else {
		op = ""
	}
	invalid := errors.New("invalid zstyle arguments")
	switch op {
	case "", "-", "--", "-e":
		if len(a) < 2 || strings.HasPrefix(a[0], "-") {
			return invalid
		}
		return m.defineStyle(styleRule{Pattern: a[0], Name: a[1], Values: slices.Clone(a[2:]), Eval: op == "-e", Extended: m.options().extendedGlob})
	case "-L":
		if len(a) > 2 {
			return invalid
		}
		return m.listStyles(true, a)
	case "-d":
		m.styles = slices.DeleteFunc(m.styles, func(s styleRule) bool {
			return len(a) == 0 || s.Pattern == a[0] && (len(a) == 1 || slices.Contains(a[1:], s.Name))
		})
		return nil
	case "-g":
		if len(a) < 1 || len(a) > 3 || !syntax.ValidName(a[0]) {
			return invalid
		}
		return m.getStyle(a)
	case "-a", "-b", "-s":
		if len(a) < 3 || len(a) > 3 && (op != "-s" || len(a) != 4) || !syntax.ValidName(a[2]) || m.types[a[2]] != "" || a[2] == "pipestatus" || a[2] == "PIPESTATUS" {
			return invalid
		}
	case "-t", "-T":
		if len(a) < 2 {
			return invalid
		}
	case "-m":
		if len(a) != 3 {
			return invalid
		}
	default:
		return invalid
	}
	values, found, err := m.styleValues(a[0], a[1])
	if err != nil {
		return err
	}
	m.status = 1
	switch op {
	case "-a":
		if found {
			m.status = 0
		}
		return m.styleArray(a[2], values)
	case "-b":
		if len(values) == 1 && styleTrue(values[0]) {
			m.status = 0
			return m.setVar(a[2], "yes")
		}
		return m.setVar(a[2], "no")
	case "-s":
		sep := " "
		if len(a) == 4 {
			sep = a[3]
		}
		if len(values) > 0 {
			m.status = 0
		}
		return m.setVar(a[2], strings.Join(values, sep))
	case "-t", "-T":
		if op == "-T" && len(values) == 0 {
			m.status = 0
		} else if !found {
			m.status = 2
		} else if len(a) == 2 {
			if len(values) > 0 && styleTrue(values[0]) {
				m.status = 0
			}
		} else {
			for _, v := range values {
				if slices.Contains(a[2:], v) {
					m.status = 0
					break
				}
			}
		}
	case "-m":
		match, err := compileZPattern(a[2], m.options().extendedGlob)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(values, match.matches) {
			m.status = 0
		}
	}
	return nil
}
