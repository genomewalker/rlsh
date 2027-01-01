package main

import (
	"fmt"
	"strconv"
	"strings"
)

// _arguments initializes a specification once, then queries it while
// switching tags. Keep parsed command-line data local to the widget.
type argumentCompletion struct {
	matcher, ignore      string
	stack, stop          bool
	options              []argumentOption
	positions            map[int]argumentAction
	line                 []string
	values               map[string][]string
	excluded             map[string]bool
	normal, optionStatus int
	current              argumentAction
	attached             string
	single               bool
	singleKind           string
}

type argumentAction struct{ description, action, tag string }
type argumentOption struct {
	name, description string
	group             int // -O output order: separate, attached, either, equals
	repeat            bool
	exclude           []string
	args              []argumentAction
}

func argumentField(s string, sep byte) (string, string) {
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' {
			i++
			continue
		}
		if s[i] == sep {
			return strings.ReplaceAll(s[:i], "\\"+string(sep), string(sep)), s[i+1:]
		}
	}
	return s, ""
}

func parseArgumentSpecs(args []string) *argumentCompletion {
	if len(args) < 2 {
		return nil
	}
	a := &argumentCompletion{matcher: "r:|[_-]=* r:|=*", positions: make(map[int]argumentAction), values: make(map[string][]string), excluded: make(map[string]bool)}
	auto := args[0]
	args = args[1:]
	for len(args) > 0 && args[0] != ":" {
		flag := args[0]
		args = args[1:]
		switch {
		case flag == "-s":
			a.stack = true
		case flag == "-S":
			a.stop = true
		case strings.HasPrefix(flag, "-A"), strings.HasPrefix(flag, "-M"):
			val := flag[2:]
			if val == "" {
				if len(args) == 0 {
					return nil
				}
				val = args[0]
				args = args[1:]
			}
			if flag[1] == 'M' {
				a.matcher = val
			} else {
				a.ignore = val
			}
		default:
			return nil
		}
	}
	if len(args) < 2 {
		return nil
	}
	next := 1
	for _, s := range args[1:] {
		var o argumentOption
		if strings.HasPrefix(s, "(") {
			group, rest, ok := strings.Cut(s[1:], ")")
			if !ok {
				return nil
			}
			o.exclude = strings.Fields(group)
			s = rest
		}
		if strings.HasPrefix(s, "*-") || strings.HasPrefix(s, "*+") {
			o.repeat = true
			s = s[1:]
		}
		if strings.HasPrefix(s, "-") || strings.HasPrefix(s, "+") {
			if i := strings.IndexByte(s, '['); i >= 0 && !strings.Contains(s[:i], ":") {
				desc, tail := argumentField(s[i+1:], ']')
				o.description = desc
				s = s[:i] + tail
			}
			name, fields := argumentField(s, ':')
			if len(name) > 1 {
				switch name[len(name)-1] {
				case '-':
					o.group = 1
				case '+':
					o.group = 2
				case '=':
					o.group = 3
				}
				if o.group != 0 {
					name = name[:len(name)-1]
				}
			}
			o.name = name
			for fields != "" {
				fields = strings.TrimPrefix(fields, ":")
				desc, rest := argumentField(fields, ':')
				act, tail := argumentField(rest, ':')
				o.args = append(o.args, argumentAction{desc, act, fmt.Sprintf("option%s-%d", name, len(o.args)+1)})
				fields = tail
			}
			if o.description == "" && auto != "" && len(o.args) > 0 {
				o.description = strings.ReplaceAll(auto, "%d", o.args[0].description)
			}
			a.options = append(a.options, o)
			continue
		}
		number, fields := argumentField(s, ':')
		idx := next
		switch number {
		case "*":
			idx = 0
		case "":
		default:
			n, err := strconv.Atoi(number)
			if err != nil || n < 1 {
				continue
			}
			idx = n
		}
		desc, act := argumentField(strings.TrimLeft(fields, ":"), ':')
		tag := "argument-rest"
		if idx != 0 {
			tag = "argument-" + strconv.Itoa(idx)
			next = idx + 1
		}
		a.positions[idx] = argumentAction{desc, act, tag}
	}
	return a
}

type argumentUse struct {
	option *argumentOption
	prefix string
}

// Resolve a cluster completely before recording any exclusions. An unknown
// suffix can turn the whole word into an ordinary argument.
func (a *argumentCompletion) recognize(word string) []argumentUse {
	if len(word) < 2 || (word[0] != '-' && word[0] != '+') {
		return nil
	}
	var uses []argumentUse
	for pos := 1; pos < len(word); {
		var best *argumentOption
		for i := range a.options {
			o := &a.options[i]
			if len(o.name) < 2 || o.name[0] != word[0] || !strings.HasPrefix(word[pos:], o.name[1:]) {
				continue
			}
			end := pos + len(o.name) - 1
			if o.group == 3 && !strings.HasPrefix(word[end:], "=") {
				continue
			}
			if end < len(word) && o.group == 0 && (!a.stack || len(o.name) != 2 || len(o.args) > 0) {
				continue
			}
			if best == nil || len(o.name) > len(best.name) {
				best = o
			}
		}
		if best == nil {
			return nil
		}
		pos += len(best.name) - 1
		if best.group == 3 {
			pos++
		}
		uses = append(uses, argumentUse{best, word[:pos]})
		if best.group != 0 {
			break
		}
	}
	return uses
}

func (a *argumentCompletion) scan(words []string, current int) {
	a.normal = 2
	for i := 1; i < current; i++ {
		word := words[i]
		here := i == current-1
		if !here && a.stop && word == "--" && a.optionStatus == 0 {
			a.optionStatus = 1
			continue
		}
		if a.optionStatus == 0 {
			if uses := a.recognize(word); len(uses) > 0 {
				a.normal = current
				for _, use := range uses {
					o := use.option
					a.single = here && a.stack && len(o.name) == 2 && len(word) == len(use.prefix)
					if a.single && o.group == 0 && len(o.args) > 0 {
						a.singleKind = "next"
					}
					if !o.repeat && !(here && (o.group == 3 || a.singleKind == "next")) {
						a.excluded[o.name] = true
					}
					for _, name := range o.exclude {
						a.excluded[name] = true
					}
					if _, ok := a.values[o.name]; !ok {
						a.values[o.name] = nil
					}
					for j, arg := range o.args {
						val := ""
						if j == 0 && o.group != 0 && (len(word) > len(use.prefix) || o.group != 2 || here) {
							val = word[len(use.prefix):]
							// For a stacked option Zsh saves the full cluster after the
							// dash in opt_args, while PREFIX skips the entire cluster.
							if val != "" && len(use.prefix) > len(o.name) && o.group != 3 {
								val = word[1:]
							}
							if here {
								a.attached = use.prefix
							}
						} else {
							i++
							if i >= current {
								break
							}
							val = words[i]
							here = i == current-1
							if here {
								a.optionStatus = 2
								a.single = a.stack && len(o.name) == 2
							}
						}
						a.values[o.name] = append(a.values[o.name], val)
						if here {
							a.current = arg
						}
					}
				}
				continue
			}
			if !here && a.ignore != "" {
				if caseMatch(a.ignore, word) {
					continue
				}
				a.optionStatus = 1
			}
		}
		if len(a.line) == 0 && len(a.values) > 0 {
			a.normal = i + 1
		}
		a.line = append(a.line, word)
		if here {
			var ok bool
			a.current, ok = a.positions[len(a.line)]
			if !ok {
				a.current = a.positions[0]
			}
		}
	}
}

func (m *machine) comparguments(args []string) error {
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("comparguments: can only be called from completion function")
	}
	m.status = 1
	if len(args) == 0 {
		return nil
	}
	c := m.editing.completion
	op, args := args[0], args[1:]
	if op == "-i" {
		c.arguments = nil
		val, _ := m.lookupVar("CURRENT")
		cur, err := strconv.Atoi(val)
		words := m.arrays["words"]
		if err != nil || cur < 2 || cur > len(words) {
			return nil
		}
		a := parseArgumentSpecs(args)
		if a == nil {
			return nil
		}
		a.scan(words, cur)
		c.arguments = a
		m.status = 0
		return nil
	}
	a := c.arguments
	if a == nil {
		return nil
	}
	var result [][]string
	switch op {
	case "-a":
		if len(a.positions) == 0 {
			return nil
		}
	case "-s":
		if !a.single || len(args) != 1 {
			return nil
		}
		if a.singleKind != "" {
			if err := m.setVar(args[0], a.singleKind); err != nil {
				return err
			}
		}
	case "-M", "-n":
		if len(args) != 1 {
			return nil
		}
		value := a.matcher
		if op == "-n" {
			value = strconv.Itoa(a.normal)
		}
		if err := m.setVar(args[0], value); err != nil {
			return err
		}
	case "-D", "-L":
		action := a.current
		if op == "-L" {
			if len(args) != 4 {
				return nil
			}
			action = argumentAction{}
			for _, o := range a.options {
				if o.name == args[0] && len(o.args) > 0 {
					action = o.args[0]
					break
				}
			}
			args = args[1:]
		}
		if len(args) != 3 || action.tag == "" {
			return nil
		}
		if op == "-D" && a.attached != "" {
			prefix, _ := m.lookupVar("PREFIX")
			ignored, _ := m.lookupVar("IPREFIX")
			if strings.HasPrefix(prefix, a.attached) {
				if err := m.setVar("IPREFIX", ignored+a.attached); err != nil {
					return err
				}
				if err := m.setVar("PREFIX", prefix[len(a.attached):]); err != nil {
					return err
				}
			}
		}
		result = [][]string{{action.description}, {action.action}, {action.tag}}
	case "-O":
		if len(args) != 4 || len(a.options) == 0 {
			return nil
		}
		if a.optionStatus != 0 {
			m.status = a.optionStatus
			return nil
		}
		result = make([][]string, 4)
		for _, o := range a.options {
			if a.excluded[o.name] || a.excluded["-"] {
				continue
			}
			item := o.name
			if o.description != "" {
				item += ":" + o.description
			}
			result[o.group] = append(result[o.group], item)
		}
	case "-W":
		if len(args) != 3 {
			return nil
		}
		opts := make(map[string]string)
		for name, values := range a.values {
			if args[2] == "1" {
				opts[name] = strings.Join(values, "\x00")
				continue
			}
			var quoted []string
			for _, v := range values {
				quoted = append(quoted, strings.NewReplacer("\\", "\\\\", ":", "\\:").Replace(v))
			}
			opts[name] = strings.Join(quoted, ":")
		}
		if err := m.setAssoc(args[1], opts); err != nil {
			return err
		}
		result = [][]string{append([]string(nil), a.line...)}
	default:
		return nil
	}
	for i, list := range result {
		if err := m.setArray(args[i], list); err != nil {
			return err
		}
	}
	m.status = 0
	return nil
}
