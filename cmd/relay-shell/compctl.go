package main

import (
	"bufio"
	_ "embed"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// Definitions are data, including when inherited by an internal child.
// The special contexts are separate from commands actually named DEFAULT etc.
type compctlTable struct {
	Commands       map[string][]ctlSpec
	Patterns       []string
	Special        map[string][]ctlSpec
	Matchers       []string
	CustomContexts bool
	users          []string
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
	Test ctlCondition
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

const ctlOrder = "afcqovbAIFpEjrzBudeNOZUnQRGmw/"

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
						test, err := parseCtlCondition(v)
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
		opts = append(opts, sep, styleQuote(c.Test.String()))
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
	if c.inControl {
		m.status = 1
		return nil
	}
	c.inControl = true
	defer func() { c.inControl = false }()
	dispatch := controlDispatch{target: c, remaining: 64}
	m.status = dispatch.run(m, controlContext{widgetCompletion: c}, flags)
	return nil
}

// Bound the total number of nested lookups per request. A cycle can
// involve several commands or branch into multiple fallback rules.
type controlDispatch struct {
	target    *widgetCompletion
	remaining int
}

type controlContext struct {
	*widgetCompletion
	lead string
	part bool
}

func (d *controlDispatch) run(m *machine, c controlContext, flags string) int {
	if d.remaining == 0 {
		return 1
	}
	d.remaining--
	t := m.controls()
	status := 0
	run := func(rules []ctlSpec) bool {
		if status == 0 {
			status = 1
		}
		start := d.target.count
		matchers := t.Matchers
		if len(matchers) == 0 {
			matchers = []string{""}
		}
		for _, matcher := range matchers {
			for _, r := range rules {
				span := controlRange(c.widgetCompletion)
				for _, branch := range r.Conditions {
					if n, ok := branch.Test.matches(c.widgetCompletion); ok {
						span = n
						r = branch.Spec
						break
					}
				}
				if cmd, ok := r.Args["l"]; ok {
					d.nest(m, c, span, cmd, false)
				}
				if cmd, ok := r.Args["h"]; ok {
					d.nest(m, c, span, cmd, true)
				}
				m.addControl(c, r, matcher, span.skip)
				if r.Args["t"] == "n" {
					return true
				}
				if d.target.count > start && r.Args["t"] != "+" {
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
	return status
}

// Only the rule lookup sees the inner command. A -K callback still sees
// the original widget's words, CURRENT and PREFIX. compadd also writes
// into the original widget, so nested candidates share its match groups.
func (d *controlDispatch) nest(m *machine, c controlContext, span ctlRange, cmd string, split bool) {
	inner := controlContext{widgetCompletion: &widgetCompletion{word: c.word}, lead: c.lead, part: c.part}
	inner.word.text = c.word.text[span.skip:]
	if split {
		// Split data only. Do not execute or expand text from the editor.
		text := inner.word.text
		i := strings.LastIndexAny(text, " \t\n") + 1
		inner.words = append(strings.Fields(text[:i]), text[i:])
		inner.current = len(inner.words)
		inner.word.text = text[i:]
		left, _ := c.word.quoteSuffix(text[:i], true)
		if c.word.quote == 0 {
			// Escapes belong to both the embedded and the outer word.
			left, _ = c.word.quoteSuffix(left, true)
		}
		inner.lead += left
		inner.part = true
	} else {
		if c.current <= span.first || c.current > span.end {
			return
		}
		inner.words = c.words[span.first:span.end]
		inner.current = c.current - span.first
	}
	if cmd != "" {
		inner.words = append([]string{cmd}, inner.words...)
		inner.current++
	}
	d.run(m, inner, "D")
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

// Completion advertises Zsh's spellings (including aliases), independently
// of which options change the native evaluator. Generated with
// /bin/zsh -fc 'print -rl -- ${(ko)options}' on Zsh 5.9.
//
//go:embed compctl_options.txt
var controlOptions string

func controlUsers(add func(string)) {
	// Include the login account even on systems using a directory service.
	seen := make(map[string]bool)
	if u, err := user.Current(); err == nil {
		seen[u.Username] = true
		add(u.Username)
	}
	file, err := os.Open("/etc/passwd")
	if err != nil {
		return
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		name, _, ok := strings.Cut(scanner.Text(), ":")
		if ok && name != "" && !strings.HasPrefix(name, "#") && !seen[name] {
			add(name)
			seen[name] = true
		}
	}
}

func (m *machine) controlNames(flags, prefix string, add func(string)) {
	has := func(f string) bool { return strings.ContainsAny(flags, f) }
	if has("o") {
		for _, k := range strings.Fields(controlOptions) {
			add(k)
		}
	}
	if has("b") {
		for k := range m.widgets.table() {
			add(k)
		}
	}
	if has("n") {
		for k := range m.namedDirectories() {
			add(k)
		}
	}
	if has("un") {
		t := m.controls()
		if has("u") && t.users == nil {
			controlUsers(func(k string) { t.users = append(t.users, k) })
		}
		for _, k := range t.users {
			if _, exists := m.namedDirectories()[k]; !exists || !has("n") {
				add(k)
			}
		}
	}
	if has("jrz") {
		for _, j := range m.jobTable().entries {
			if has("j") || j.stopped && has("z") || !j.stopped && has("r") {
				// The job leader's display text excludes other commands
				// on the input line and later pipeline stages.
				if len(j.stages) != 0 {
					add(strings.TrimSuffix(j.stages[0].text, " | "))
				}
			}
		}
	}
	if has("cm") {
		m.completeExecutables(prefix, add)
	}
	for _, disabled := range []bool{false, true} {
		if disabled && !has("d") || !disabled && has("d") && !has("e") {
			continue
		}
		if has("Bc") {
			for _, k := range m.builtinNames(disabled) {
				add(k)
			}
		}
		if has("Fc") {
			for _, k := range m.allFunctionNames() {
				if m.disabledFunctions[k] == disabled {
					add(k)
				}
			}
		}
		if has("caR") {
			for k := range m.aliasText {
				if m.disabledAliases[k] == disabled {
					add(k)
				}
			}
		}
		if has("caG") {
			for k := range m.globalAliases {
				if m.disabledAliases[k] == disabled {
					add(k)
				}
			}
		}
		if has("cw") {
			for _, k := range m.reservedNames(disabled) {
				add(k)
			}
		}
	}
	// In Zsh 5.9 -p selects non-exported parameters and -N alone
	// produces no matches, even for explicitly declared scalars.
	if has("vpZAIOE") {
		env := wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc}
		for k, kind := range env.parameterTable("", false) {
			exported := strings.Contains(kind, "-export")
			if has("v") || has("p") && !exported || has("E") && exported ||
				has("Z") && strings.Contains(kind, "-special") ||
				has("A") && strings.HasPrefix(kind, "array") ||
				has("I") && strings.HasPrefix(kind, "integer") ||
				has("O") && strings.Contains(kind, "-readonly") {
				add(k)
			}
		}
	}
}

// Only the registered -s template is shell syntax. Never parse the
// buffer, a match, or an expansion result as a command. Validate the
// complete word list before running any explicit command substitutions.
func (m *machine) controlExpansion(template string) []string {
	var words []*syntax.Word
	err := syntax.NewParser().Words(strings.NewReader(template), func(w *syntax.Word) bool {
		words = append(words, w)
		return true
	})
	if err != nil {
		return nil
	}
	var env wordEnv
	var status int
	var substituted bool
	values, err := arrayFields(m.expansionConfig(&env, &status, &substituted), words...)
	if err != nil {
		return nil
	}
	return values
}

// -H counts history lines, not matches. Read the active history only.
// Lex and unquote words as data without running expansions from old input.
func (m *machine) controlHistory(limit int, pat string, add func(string)) {
	events := m.events.events
	if limit > 0 && limit < len(events) {
		events = events[len(events)-limit:]
	}
	var match *regexp.Regexp
	if pat != "" && pat != "*" {
		expr, err := pattern.Regexp(pat, pattern.EntireString)
		if err != nil {
			return
		}
		match, err = regexp.Compile(expr)
		if err != nil {
			return
		}
	}
	for i := len(events) - 1; i >= 0; i-- {
		fields, err := scanCommandText(events[i].text, true, maxArraySize, "")
		if err != nil {
			continue
		}
		for _, raw := range fields {
			v, err := scanCommandText(raw, false, 1, "")
			if err == nil && len(v) == 1 && (match == nil || match.MatchString(v[0])) {
				add(v[0])
			}
		}
	}
}

func (m *machine) addControl(c controlContext, r ctlSpec, matcher string, skip int) {
	var words []string
	add := func(v string) { words = append(words, v) }
	prefix := c.word.text
	if skip != 0 {
		ignored := prefix[:skip]
		prefix = prefix[skip:]
		old, _ := m.lookupVar("PREFIX")
		prev, _ := m.lookupVar("IPREFIX")
		m.setShell("PREFIX", prefix)
		m.setShell("IPREFIX", prev+ignored)
		defer m.setShell("PREFIX", old)
		defer m.setShell("IPREFIX", prev)
	}
	m.controlNames(r.Flags, prefix, add)
	if n, ok := r.Args["H"]; ok {
		limit, _ := strconv.Atoi(n)
		m.controlHistory(limit, r.Args["pattern"], add)
	}
	files := strings.ContainsAny(r.Flags, "f/")
	if files {
		base := r.Args["W"]
		if base != "" && !strings.HasSuffix(base, "/") {
			base += "/"
		}
		all := strings.Contains(r.Flags, "f")
		completeFiles(base+prefix, false, func(v string) {
			if all || strings.HasSuffix(v, "/") {
				name := strings.TrimPrefix(v, base)
				if !filepath.IsAbs(name) {
					name = strings.TrimSuffix(name, "/")
				}
				add(name)
			}
		})
	}
	if v, ok := r.Args["k"]; ok {
		if len(v) >= 2 && v[0] == '(' && v[len(v)-1] == ')' {
			words = append(words, controlWords(v[1:len(v)-1])...)
		} else {
			words = append(words, m.arrays[v]...)
		}
	}
	if template := r.Args["s"]; template != "" {
		words = append(words, m.controlExpansion(template)...)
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
	if c.widgetCompletion != m.editing.completion {
		old, _ := m.lookupVar("PREFIX")
		prev, _ := m.lookupVar("IPREFIX")
		m.setShell("PREFIX", prefix)
		m.setShell("IPREFIX", prev+c.lead)
		defer m.setShell("PREFIX", old)
		defer m.setShell("IPREFIX", prev)
		if c.part {
			opts = append(opts, "-S", "")
		}
	}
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
