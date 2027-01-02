package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Definitions are data, including when inherited by an internal child.
// The special contexts are separate from commands actually named DEFAULT etc.
type compctlTable struct {
	Commands       map[string][]ctlSpec
	Patterns       []string
	Special        map[string][]ctlSpec
	Matchers       []string
	CustomContexts bool
}

func (t *compctlTable) active() bool {
	return t != nil && (t.CustomContexts || len(t.Commands) != 0 || len(t.Matchers) != 0)
}

type ctlSpec struct {
	Flags      string
	Args       map[string]string
	Conditions []ctlCase
}
type ctlCase struct {
	Test string
	Spec ctlSpec
}

func (m *machine) controls() *compctlTable {
	if m.compctls == nil {
		m.compctls = &compctlTable{Commands: map[string][]ctlSpec{}, Special: map[string][]ctlSpec{
			"C": {{Flags: "c", Args: map[string]string{"t": "n"}}},
			"D": {{Flags: "f", Args: map[string]string{"t": "n"}}},
			"T": {{}},
		}}
	}
	return m.compctls
}

const ctlOrder = "afcqovbAIFpEjrzBudeNOZUnQRGmw"

var ctlArg = map[string]string{
	"k": "variable name", "g": "glob pattern", "s": "command string", "K": "function name", "H": "number", "P": "string", "S": "string", "W": "path", "l": "command name", "h": "command name", "y": "function/variable", "X": "string", "Y": "string", "t": "retry specification", "J": "group name", "V": "group name", "M": "match specification", "x": "condition",
}

type ctlParser struct {
	rest     []string
	contexts string
	list     bool
}

func (p *ctlParser) take() string { s := p.rest[0]; p.rest = p.rest[1:]; return s }

func (p *ctlParser) parse(spec *ctlSpec, nested bool) error {
	spec.Args = map[string]string{}
	for len(p.rest) > 0 && strings.HasPrefix(p.rest[0], "-") {
		if p.rest[0] == "-" || nested && p.rest[0] == "--" {
			break
		}
		opts := p.take()[1:]
		for len(opts) > 0 {
			k := opts[:1]
			opts = opts[1:]
			switch {
			case strings.Contains(ctlOrder, k):
				if !strings.Contains(spec.Flags, k) {
					spec.Flags += k
				}
			case !nested && k == "L":
				p.list = true
			case !nested && (strings.Contains("CDT", k) || p.list && k == "M"):
				if !strings.Contains(p.contexts, k) {
					p.contexts += k
				}
			case ctlArg[k] == "" || nested && k == "x":
				return fmt.Errorf("bad option: -%s", k)
			default:
				v := opts
				opts = ""
				if v == "" {
					if len(p.rest) == 0 {
						return fmt.Errorf("%s expected after -%s", ctlArg[k], k)
					}
					v = p.take()
				}
				switch k {
				case "x":
					for {
						test, err := ctlCondition(v)
						if err != nil {
							return err
						}
						branch := ctlCase{Test: test}
						if err = p.parse(&branch.Spec, true); err != nil {
							return err
						}
						spec.Conditions = append(spec.Conditions, branch)
						if len(p.rest) == 0 {
							break
						}
						sep := p.take()
						if sep == "--" {
							break
						}
						if sep != "-" || len(p.rest) == 0 {
							return fmt.Errorf("missing command names")
						}
						v = p.take()
					}
					return nil
				case "H":
					if len(p.rest) == 0 {
						return fmt.Errorf("missing pattern after -%s", v)
					}
					n, _ := strconv.Atoi(v)
					v = strconv.Itoa(n)
					spec.Args["pattern"] = p.take()
				case "t":
					if v == "" || !strings.Contains("n+-t", v[:1]) {
						return fmt.Errorf("invalid retry specification character %c%s'", 96, v)
					}
					if len(v) > 1 {
						return fmt.Errorf("too many retry specification characters: %c%s'", 96, v[1:])
					}
				case "J", "V":
					delete(spec.Args, "V")
					delete(spec.Args, "J")
				case "X", "Y":
					delete(spec.Args, "X")
					delete(spec.Args, "Y")
				}
				spec.Args[k] = v
			}
		}
	}
	return nil
}

func ctlCondition(v string) (string, error) {
	if len(v) == 0 || !strings.Contains("pwnNcCsSrRmW", v[:1]) {
		return "", fmt.Errorf("unknown condition code: %.1s", v)
	}
	if !strings.HasSuffix(v, "]") || len(v) < 3 || v[1] != '[' {
		return "", fmt.Errorf("invalid condition: %s", v)
	}
	if v[0] == 'p' && !strings.ContainsAny(v[2:len(v)-1], ",]") {
		v = v[:len(v)-1] + "," + v[2:]
	}
	return v, nil
}

func (s ctlSpec) String() string {
	var opts []string
	flags := s.Flags
	if strings.Contains(flags, "a") || strings.Contains(flags, "G") && strings.Contains(flags, "R") {
		flags = strings.NewReplacer("R", "", "G", "").Replace(flags) + "a"
	}
	var ordered string
	for _, f := range ctlOrder {
		if strings.ContainsRune(flags, f) {
			ordered += string(f)
		}
	}
	if ordered != "" || s.Args["Y"] != "" {
		opts = append(opts, "-"+ordered)
	}
	if v := s.Args["t"]; v != "" {
		opts = append(opts, "-t"+v)
	}
	for _, f := range "MJVkKXYyPSgslhWH" {
		k := string(f)
		if v, ok := s.Args[k]; ok {
			opts = append(opts, "-"+k, styleQuote(v))
			if k == "H" {
				opts = append(opts, styleQuote(s.Args["pattern"]))
			}
		}
	}
	for i, c := range s.Conditions {
		sep := "-"
		if i == 0 {
			sep = "-x"
		}
		opts = append(opts, sep, styleQuote(c.Test))
		if child := c.Spec.String(); child != "" {
			opts = append(opts, child)
		}
	}
	if len(s.Conditions) > 0 {
		opts = append(opts, "--")
	}
	return strings.Join(opts, " ")
}

func (m *machine) compctl(args []string) error {
	t := m.controls()
	p := ctlParser{rest: args}
	remove := len(args) > 0 && args[0] == "+"
	if remove || len(args) > 0 && args[0] == "--" {
		p.take()
	}
	if len(args) > 0 && args[0] == "-M" {
		for _, v := range args[1:] {
			if v == "" {
				continue
			}
			if !strings.Contains("mMlLrRbBeE", v[:1]) {
				return fmt.Errorf("compctl: unknown match specification character %c%s'", 96, v[:1])
			}
			if !strings.HasPrefix(v[1:], ":") {
				return fmt.Errorf("compctl: missing %c:'", 96)
			}
		}
		t.Matchers = slices.Clone(args[1:])
		return nil
	}
	var rules []ctlSpec
	for {
		var s ctlSpec
		if !remove {
			if err := p.parse(&s, false); err != nil {
				return fmt.Errorf("compctl: %w", err)
			}
		}
		rules = append(rules, s)
		if len(p.rest) == 0 || p.rest[0] != "+" || remove {
			break
		}
		p.take()
	}
	if len(p.rest) > 0 && p.rest[0] == "-" {
		p.take()
	}
	if p.list || len(p.rest) == 0 && p.contexts == "" {
		return m.listControls(p, rules[0].Flags)
	}
	if len(p.contexts) > 1 {
		return fmt.Errorf("compctl: can't set -D, -T, and -C simultaneously")
	}
	if p.contexts != "" {
		if len(p.rest) > 0 {
			m.reportCommandError("compctl", fmt.Errorf("extraneous commands ignored"))
		}
		t.CustomContexts = true
		t.Special[p.contexts] = rules
		return nil
	}
	for _, name := range p.rest {
		pattern := strings.ContainsAny(name, "*?[")
		if pattern {
			t.Patterns = slices.DeleteFunc(t.Patterns, func(n string) bool { return n == name })
		}
		if remove {
			delete(t.Commands, name)
			continue
		}
		if pattern {
			t.Patterns = append([]string{name}, t.Patterns...)
		}
		t.Commands[name] = rules
	}
	return nil
}

func (m *machine) listControls(p ctlParser, filter string) error {
	t := m.controls()
	all := len(p.rest) == 0 && p.contexts == ""
	show := func(name, context string, rules []ctlSpec) {
		if len(rules) == 0 || filter != "" && !strings.ContainsAny(rules[0].Flags, filter) {
			return
		}
		parts := make([]string, len(rules))
		for i, r := range rules {
			parts[i] = r.String()
		}
		body := strings.TrimSpace(strings.Join(parts, " + "))
		if p.list {
			line := "compctl"
			if context != "" {
				line += " -" + context
			}
			if body != "" {
				line += " " + body
			}
			if context == "" {
				if strings.HasPrefix(name, "-") {
					line += " -"
				}
				line += " " + styleQuote(strings.ReplaceAll(name, " ", "\\ "))
			}
			fmt.Println(line)
		} else {
			if body != "" {
				body = " " + body
			}
			fmt.Println(styleQuote(strings.ReplaceAll(name, " ", "\\ ")) + body)
		}
	}
	names := p.rest
	if all {
		var simple []string
		for k := range t.Commands {
			if !strings.ContainsAny(k, "*?[") {
				simple = append(simple, k)
			}
		}
		slices.Sort(simple)
		names = append(slices.Clone(t.Patterns), simple...)
	}
	for _, name := range names {
		if r, ok := t.Commands[name]; ok {
			show(name, "", r)
		} else {
			m.reportCommandError("compctl", fmt.Errorf("no compctl defined for %s", name))
			m.status = 1
		}
	}
	for i, k := range []string{"C", "D", "T"} {
		if all || strings.Contains(p.contexts, k) {
			show([]string{"COMMAND", "DEFAULT", "FIRST"}[i], k, t.Special[k])
		}
	}
	if (all || strings.Contains(p.contexts, "M")) && len(t.Matchers) > 0 {
		label := "MATCH"
		if p.list {
			label = "compctl -M"
		}
		for _, v := range t.Matchers {
			label += " " + styleQuote(v)
		}
		fmt.Println(label)
	}
	return nil
}

func (m *machine) compcall(args []string) error {
	var flags string
	for i, a := range args {
		if !strings.HasPrefix(a, "-") {
			return fmt.Errorf("compcall: too many arguments")
		}
		if a == "-" || a == "--" {
			if i+1 < len(args) {
				return fmt.Errorf("compcall: too many arguments")
			}
			break
		}
		for _, f := range a[1:] {
			if f != 'D' && f != 'T' {
				return fmt.Errorf("compcall: bad option: -%c", f)
			}
			flags += string(f)
		}
	}
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("compcall: can only be called from completion function")
	}
	return m.useControls(m.editing.completion, flags)
}

func (m *machine) useControls(c *widgetCompletion, flags string) error {
	t := m.controls()
	if c.inControl {
		m.status = 1
		return nil
	}
	c.inControl = true
	defer func() { c.inControl = false }()
	status := 0
	run := func(rules []ctlSpec) bool {
		if status == 0 {
			status = 1
		}
		start := c.count
		matchers := t.Matchers
		if len(matchers) == 0 {
			matchers = []string{""}
		}
		for _, matcher := range matchers {
			for _, r := range rules {
				for _, branch := range r.Conditions {
					if branch.matches(c) {
						r = branch.Spec
						break
					}
				}
				m.addControl(c, r, matcher)
				if r.Args["t"] == "n" {
					return true
				}
				if c.count > start && r.Args["t"] != "+" {
					return false
				}
			}
		}
		return false
	}
	stop := false
	if strings.Contains(flags, "T") && len(t.Special["T"]) > 0 && t.Special["T"][0].String() != "" {
		stop = run(t.Special["T"])
	}
	if !stop && c.current == 1 {
		if strings.Contains(flags, "D") {
			run(t.Special["C"])
		}
	} else if !stop {
		name := c.words[0]
		for _, pat := range t.Patterns {
			if ok, _ := filepath.Match(pat, name); ok {
				status = 2
				stop = run(t.Commands[pat])
				break
			}
		}
		if !stop {
			rules := t.Commands[name]
			if rules == nil {
				rules = t.Commands[filepath.Base(name)]
			}
			if rules != nil {
				run(rules)
			} else if strings.Contains(flags, "D") {
				run(t.Special["D"])
			}
		}
	}
	m.status = status
	return nil
}

func (b ctlCase) matches(c *widgetCompletion) bool {
	if len(b.Test) < 3 {
		return false
	}
	a, z, _ := strings.Cut(b.Test[2:len(b.Test)-1], ",")
	n, _ := strconv.Atoi(a)
	switch b.Test[0] {
	case 'p':
		last, _ := strconv.Atoi(z)
		if last < 0 {
			last += len(c.words)
		}
		if n < 0 {
			n += len(c.words)
		}
		return c.current-1 >= n && c.current-1 <= last
	case 's', 'S':
		return strings.HasPrefix(c.word.text, a)
	case 'c', 'C', 'w', 'W':
		if b.Test[0] == 'c' || b.Test[0] == 'C' {
			n += c.current
		}
		if n < 1 || n > len(c.words) {
			return false
		}
		if b.Test[0] == 'C' || b.Test[0] == 'W' {
			ok, _ := filepath.Match(z, c.words[n-1])
			return ok
		}
		return c.words[n-1] == z
	}
	return false
}

// Parenthesized -k lists use backslashes to protect blanks. Quotes are
// literal characters here. Never evaluate this text as a command.
func controlWords(list string) []string {
	var words []string
	var word strings.Builder
	escaped := false
	for _, ch := range list {
		switch {
		case escaped:
			word.WriteRune(ch)
			escaped = false
		case ch == '\\':
			escaped = true
		case ch == ' ' || ch == '\t' || ch == '\n':
			if word.Len() > 0 {
				words = append(words, word.String())
				word.Reset()
			}
		default:
			word.WriteRune(ch)
		}
	}
	if escaped {
		word.WriteByte('\\')
	}
	if word.Len() > 0 {
		words = append(words, word.String())
	}
	return words
}

func (m *machine) addControl(c *widgetCompletion, r ctlSpec, matcher string) {
	var words []string
	add := func(v string) { words = append(words, v) }
	prefix := c.word.text
	files := false
	for _, f := range r.Flags {
		switch f {
		case 'f':
			files = true
			base := r.Args["W"]
			if base != "" && !strings.HasSuffix(base, "/") {
				base += "/"
			}
			completeFiles(base+prefix, false, func(v string) { add(strings.TrimPrefix(v, base)) })
		case 'B', 'F', 'c', 'a', 'R', 'G', 'm', 'w':
			if f == 'B' || f == 'c' {
				words = append(words, m.builtinNames(false)...)
			}
			if f == 'F' || f == 'c' {
				words = append(words, m.functionNames()...)
			}
			if f == 'm' || f == 'c' {
				completeExecutables(prefix, add)
			}
			if f == 'a' || f == 'c' || f == 'R' {
				for k := range m.aliasText {
					if !m.disabledAliases[k] {
						add(k)
					}
				}
			}
			if f == 'a' || f == 'c' || f == 'G' {
				for k := range m.globalAliases {
					if !m.disabledAliases[k] {
						add(k)
					}
				}
			}
			if f == 'w' || f == 'c' {
				words = append(words, strings.Fields(promptCommands)...)
			}
		case 'A':
			for k := range m.arrays {
				add(k)
			}
		case 'v', 'N', 'I', 'O', 'E':
			for k, kind := range (wordEnv{machine: m, shell: m.vars}).parameterTable("", false) {
				if f == 'v' || strings.Contains(kind, map[rune]string{'N': "scalar", 'I': "integer", 'O': "readonly", 'E': "export"}[f]) {
					add(k)
				}
			}
		}
	}
	if v, ok := r.Args["k"]; ok {
		if len(v) >= 2 && v[0] == '(' && v[len(v)-1] == ')' {
			words = append(words, controlWords(v[1:len(v)-1])...)
		} else {
			words = append(words, m.arrays[v]...)
		}
	}
	if fn := r.Args["K"]; fn != "" {
		saved := map[string]savedLocal{}
		m.saveBinding(saved, "reply")
		defer m.restoreLocals(saved)
		m.callWidget(fn, []string{prefix, ""})
		words = append(words, m.arrays["reply"]...)
	}
	if glob := r.Args["g"]; glob != "" {
		for _, pat := range strings.Fields(glob) {
			matches, _ := filepath.Glob(pat)
			words = append(words, matches...)
		}
	}
	if len(words) == 0 {
		return
	}
	var opts []string
	for _, f := range "qQU" {
		if strings.ContainsRune(r.Flags, f) {
			opts = append(opts, "-"+string(f))
		}
	}
	for _, k := range []string{"P", "S", "W", "J", "V"} {
		if v, ok := r.Args[k]; ok {
			opts = append(opts, "-"+k, v)
		}
	}
	if s := strings.TrimSpace(matcher + " " + r.Args["M"]); s != "" {
		opts = append(opts, "-M", s)
	}
	if files {
		opts = append(opts, "-f")
	}
	opts = append(opts, "--")
	if err := m.compadd(append(opts, words...)); err != nil {
		m.fail(err)
	}
}

func controlWidget(name string) bool {
	switch strings.TrimPrefix(name, ".") {
	case "expand-or-complete", "complete-word", "list-choices", "menu-complete", "menu-expand-or-complete":
		return true
	}
	return false
}
