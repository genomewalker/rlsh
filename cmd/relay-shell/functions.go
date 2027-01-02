package main

import (
	"fmt"
	"mvdan.cc/sh/v3/syntax"
	"strings"
)

const functionBuckets = 7

// Both parameter views traverse the same table. Replacing a definition
// keeps its position, while unfunction followed by a definition reinserts it.
func (m *machine) recordFunction(name string) {
	delete(m.disabledFunctions, name)
	_, lazy := m.lazy[name]
	_, native := m.functions[name]
	if !lazy && !native && m.procedures[name] == nil {
		m.functionOrder.addKey(name, functionBuckets)
	}
}

func (m *machine) hasFunction(name string) bool {
	_, lazy := m.lazy[name]
	_, native := m.functions[name]
	return !m.disabledFunctions[name] && (lazy || native || m.procedures[name] != nil)
}

func (m *machine) functionNames() []string {
	return m.visibleFunctions(false)
}

func (m *machine) visibleFunctions(disabled bool) []string {
	names := m.allFunctionNames()
	out := names[:0]
	for _, name := range names {
		if m.disabledFunctions[name] == disabled {
			out = append(out, name)
		}
	}
	return out
}

func (m *machine) allFunctionNames() []string {
	names := map[string]bool{}
	for k := range m.lazy {
		names[k] = true
	}
	for k := range m.procedures {
		names[k] = true
	}
	for k := range m.functions {
		names[k] = true
	}
	return sortedKeys(names)
}

// Render nested declarations with Zsh's indentation. Leave compound
// statements with their own redirects or modifiers to the shell printer.
func printFunctionBody(b *strings.Builder, printer *syntax.Printer, stmt *syntax.Stmt, indent string) error {
	list := []*syntax.Stmt{stmt}
	if block, ok := stmt.Cmd.(*syntax.Block); ok {
		list = block.Stmts
	}
	if len(list) == 0 {
		b.WriteString(indent)
	}
	for i, s := range list {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(indent)
		if f, ok := s.Cmd.(*syntax.FuncDecl); ok && !s.Background && !s.Negated && !s.Coprocess && len(s.Redirs) == 0 && len(f.Body.Redirs) == 0 {
			b.WriteString(f.Name.Value + " () {\n")
			if err := printFunctionBody(b, printer, f.Body, indent+"\t"); err != nil {
				return err
			}
			b.WriteString("\n" + indent + "}")
		} else if err := printer.Print(b, s); err != nil {
			return err
		}
	}
	return nil
}

// This rendering is for introspection only. Copies retain the parsed
// definition and never execute a string produced by the display printer.
func (m *machine) functionBody(name string) (string, bool) {
	if stmt := m.procedures[name]; stmt != nil {
		var b strings.Builder
		if err := printFunctionBody(&b, syntax.NewPrinter(), stmt, "\t"); err != nil {
			return "", false
		}
		if m.lazy[name].pendingCall() {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString("\t" + name + ` "$@"`)
		}
		return b.String(), true
	}
	if spec, ok := m.lazy[name]; ok {
		body := "builtin autoload -X"
		if spec.unalias {
			body += "U"
		}
		return body, true
	}
	f, ok := m.functions[name]
	return f.body, ok
}

func (m *machine) showFunction(name string) bool {
	return m.showFunctionWidth(name, -1)
}

func (m *machine) showFunctionWidth(name string, width int) bool {
	body, ok := m.functionBody(name)
	if !ok {
		return false
	}
	if _, lazy := m.lazy[name]; lazy && m.procedures[name] == nil {
		body = "\t# undefined\n\t" + body
		spec := m.lazy[name]
		body += spec.mode
		if spec.dir != "" {
			body += " " + spec.dir
		}
	}
	if width >= 0 && width <= 4096 && (width == 0 || strings.Count(body, "\t") <= (8<<20)/width) {
		lines := strings.Split(body, "\n")
		for i, line := range lines {
			leading := len(line) - len(strings.TrimLeft(line, "\t"))
			if leading > 0 && leading*width <= 4096 {
				lines[i] = strings.Repeat(" ", leading*width) + line[leading:]
			}
		}
		body = strings.Join(lines, "\n")
	}
	fmt.Printf("%s () {\n%s\n}\n", quoteMinimal(name, true, byteLocale(wordEnv{machine: m, shell: m.vars})), body)
	return true
}

func (m *machine) copyFunction(from, to string) int {
	// Copy destinations are runtime strings. Keep the restricted grammar
	// independent of the quoting accepted in literal declarations.
	if to == "." || to == ".." || !copyFunctionName.MatchString(to) {
		m.reportCommandError("functions", fmt.Errorf("invalid function name: %s", to))
		return 1
	}
	if m.disabledFunctions[from] {
		m.reportCommandError("functions", fmt.Errorf("no such function: %s", from))
		return 1
	}
	if _, ok := m.lazy[from]; ok && m.procedures[from] == nil {
		if err := m.prepareFunction(from, false, true); err != nil {
			m.reportCommandError("", err)
			return 1
		}
		// Copy needs the actual definition, so ksh setup runs in the caller.
		if spec := m.lazy[from]; spec.init {
			setup := m.procedures[from]
			delete(m.procedures, from)
			spec.init = false
			m.lazy[from] = spec
			saved := m.suppressAliases
			m.suppressAliases = spec.unalias
			pop := m.pushContext("evalautofunc")
			base := m.sourceBase
			m.evalFunctionBody(setup, m.functionFiles[from], from)
			m.sourceBase = base
			pop()
			m.suppressAliases = saved
			if m.procedures[from] == nil {
				if remaining, ok := m.lazy[from]; ok {
					remaining.copyFailed = true
					m.lazy[from] = remaining
				}
				m.reportCommandError("", fmt.Errorf("%s: function not defined by file", from))
				return 1
			}
		}
	}
	body := m.procedures[from]
	if body == nil {
		m.reportCommandError("functions", fmt.Errorf("no such function: %s", from))
		return 1
	}
	m.recordFunction(to)
	m.procedures[to] = body
	origin := m.functionFiles[from]
	origin.Autoload = false
	m.setFunctionFile(to, origin)
	if spec, ok := m.lazy[from]; ok {
		m.lazy[to] = spec
	} else {
		delete(m.lazy, to)
	}
	return 0
}

// With no names, Zsh lists functions matching any requested attribute.
// -k and -z test the same attribute (an explicit loading style).
func (m *machine) listAutoloads(undefined, unalias, style, brief bool) {
	for _, name := range m.functionNames() {
		spec, ok := m.lazy[name]
		if !ok || !(undefined && m.procedures[name] == nil || unalias && spec.unalias || style && spec.mode != "") {
			continue
		}
		if brief {
			fmt.Println(name)
		} else {
			m.showFunction(name)
		}
	}
}

func (m *machine) functionCommand(cmd string, args []string) int {
	width := -1
	remove := cmd == "unfunction"
	var undefined, unalias, clearAlias bool
	var style string
	match, brief, copyDef := false, false, false
	fail := func(format string, a ...any) int { m.reportCommandError(cmd, fmt.Errorf(format, a...)); return 1 }
	for len(args) > 0 && (strings.HasPrefix(args[0], "-") || strings.HasPrefix(args[0], "+")) {
		flag := args[0]
		args = args[1:]
		if flag == "--" || flag == "-" || flag == "+" {
			brief = brief || flag == "+"
			break
		}
	flags:
		for i, ch := range flag[1:] {
			switch {
			case !remove && ch == 'u' && flag[0] == '-':
				undefined = true
			case !remove && ch == 'U':
				unalias, clearAlias = flag[0] == '-', flag[0] == '+'
			case !remove && (ch == 'k' || ch == 'z') && flag[0] == '-':
				if style != "" && style != string(ch) {
					return fail("invalid option(s)")
				}
				style = string(ch)
			case ch == 'x' && cmd == "functions":
				var err error
				width, args, err = functionTabWidth(flag[2+i:], args)
				if err != nil {
					return fail("%s", err)
				}
				break flags
			case ch == 'm':
				match = true
			case !remove && ch == 'c' && cmd == "functions":
				copyDef = true
			case !remove && ch == 'f' && cmd != "functions":
				brief = flag[0] == '+'
			case !remove && ch == 'p' && cmd != "functions":
			default:
				return fail("bad option: %c%c", flag[0], ch)
			}
		}
	}
	attrs := undefined || unalias || clearAlias || style != ""
	if copyDef && attrs {
		return fail("invalid option(s)")
	}
	if copyDef {
		if len(args) != 2 {
			return fail("-c: requires two arguments")
		}
		return m.copyFunction(args[0], args[1])
	}
	if len(args) == 0 {
		if remove {
			return fail("not enough arguments")
		}
		if attrs {
			m.listAutoloads(undefined, unalias || clearAlias, style != "", brief || clearAlias)
			return 0
		}
		args = m.functionNames()
	} else if match {
		all := m.functionNames()
		if remove {
			all = m.allFunctionNames()
		}
		var names []string
		for _, pat := range args {
			matcher, err := m.options().compilePattern(pat)
			if err != nil {
				return fail("bad pattern : %s", pat)
			}
			for _, k := range all {
				if matcher.matches(k) {
					names = append(names, k)
				}
			}
		}
		if remove && len(names) == 0 {
			return 1
		}
		args = names
	}
	if len(args) > 0 && (undefined || unalias) {
		flags := "-" + style
		if unalias {
			flags += "U"
		}
		if err := m.autoload(append([]string{flags, "--"}, args...)); err != nil {
			return fail("%s", err)
		}
		if !clearAlias {
			return 0
		}
	}
	rc := 0
	for _, name := range args {
		_, lazy := m.lazy[name]
		_, native := m.functions[name]
		if (!remove && m.disabledFunctions[name]) || (!lazy && !native && m.procedures[name] == nil) {
			if remove && match {
				continue
			}
			if remove {
				fail("no such hash table element: %s", name)
			}
			rc = 1
			continue
		}
		if remove {
			m.removeFunction(name)
		} else if attrs {
			spec := m.lazy[name]
			if clearAlias {
				spec.unalias = false
			}
			if style != "" {
				spec.mode = style
			}
			if m.lazy == nil {
				m.lazy = map[string]autoloadSpec{}
			}
			m.lazy[name] = spec
		} else if brief {
			fmt.Println(name)
		} else if !m.showFunctionWidth(name, width) {
			rc = 1
		}
	}
	return rc
}

func (m *machine) removeFunction(name string) {
	delete(m.disabledFunctions, name)
	m.functionOrder.removeKey(name)
	delete(m.lazy, name)
	delete(m.procedures, name)
	delete(m.functionFiles, name)
	delete(m.functions, name)
}
