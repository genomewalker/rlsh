package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const nativeBuiltins = ": . alias unalias autoload functions unfunction emulate source eval exec trap return break continue shift getopts zparseopts zstyle zformat zregexparse zcompile zmodload log sched setopt unsetopt set cd chdir dirs hash unhash rehash pushd popd exit bye logout times disable enable suspend ttyctl zle vared compctl compcall compadd compset comptags comptry compfiles compquote comparguments compvalues compgroups compdescribe bindkey pushln getln unset fg bg jobs wait disown kill ulimit limit unlimit echoti echotc fc history r echo print printf read test [ true false pwd export readonly local private typeset declare integer float let command builtin noglob - whence type which where umask"
const reservedWords = "if export declare function else float end do typeset then integer { select readonly coproc } ! case [[ repeat done for while time esac until local fi nocorrect foreach elif"

func listed(words, name string) bool {
	for _, w := range strings.Fields(words) {
		if w == name {
			return true
		}
	}
	return false
}

type resolution struct{ kind, value string }

func (m *machine) resolveName(name string, pathOnly, all, system bool) []resolution {
	var found []resolution
	add := func(kind, value string) { found = append(found, resolution{kind, value}) }
	if system {
		// Reporting under command -p checks only builtins and the
		// standard search path, even for operands containing slashes.
		if m.hasBuiltin(name) {
			add("builtin", name)
		} else {
			for _, dir := range filepath.SplitList(standardCommandPath) {
				if path, err := exec.LookPath(dir + "/" + name); err == nil {
					add("command", path)
					break
				}
			}
		}
		return found
	}
	if !pathOnly {
		if v, ok := m.aliasValue(name); ok && !m.disabledAliases[name] {
			add("alias", v)
		} else if v, ok := m.activeSuffix(aliasSuffix(name)); ok {
			add("suffix alias", v)
		}
		// Loading zsh/param/private adds a declaration keyword to command
		// lookup, without adding an entry to the reswords parameter.
		keyword := listed(reservedWords, name) || name == "private" && m.loadedModules["zsh/param/private"] != nil
		if !m.disabledReserved[name] && keyword {
			add("reserved", name)
		}
		if m.hasFunction(name) {
			add("function", name)
		}
		if m.hasBuiltin(name) {
			add("builtin", name)
		}
		if len(found) > 0 && !all {
			return found[:1]
		}
	}
	if !strings.Contains(name, "/") {
		h := m.hashes()
		if h.Explicit[name] {
			if !pathOnly {
				add("hashed", h.Entries[name])
				if !all {
					return found
				}
			} else if !all {
				if path, err := m.findCommand(command{argv: []string{name}}, false); err == nil {
					add("command", path)
				}
				return found
			}
		}
	}
	if all && !filepath.IsAbs(name) {
		for _, dir := range filepath.SplitList(m.commandSearchPath()) {
			if !filepath.IsAbs(dir) {
				continue
			}
			if path, err := exec.LookPath(dir + "/" + name); err == nil {
				add("command", path)
			}
		}
	} else if path, err := m.commandPath(command{argv: []string{name}}); err == nil {
		add("command", path)
	}
	return found
}

// Zsh searches the system directories for command -p, including when
// reporting a name with -v or -V. Unknown options leave the command intact.
const standardCommandPath = "/usr/bin:/bin:/usr/sbin:/sbin"

func commandOptions(words []string) (args []string, mode byte, system bool) {
	args = words
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		flag := args[0]
		args = args[1:]
		if flag == "--" || flag == "-" {
			break
		}
		for _, ch := range flag[1:] {
			switch ch {
			case 'p':
				system = true
			case 'v':
				if mode == 0 {
					mode = 'C'
				}
			case 'V':
				mode = 'v'
			default:
				return words, 0, false
			}
		}
	}
	return
}

// Display external command links only. Never feed a display path back
// into execution. -S preserves the spelling of each link target, even
// when it contains . or .., then resolves the remaining path components.
func describeLinks(path string, chain bool) string {
	if !filepath.IsAbs(path) {
		return path
	}
	if !chain {
		if final, err := filepath.EvalSymlinks(path); err == nil {
			return path + " -> " + final
		}
		return path
	}
	var out strings.Builder
	out.WriteString(path)
	pending := path[1:]
	dir := "/"
	hops := 0
	for pending != "" {
		part, rest, more := strings.Cut(pending, "/")
		pending = rest
		switch part {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		next := filepath.Join(dir, part)
		info, err := os.Lstat(next)
		if err != nil {
			break
		}
		if info.Mode()&os.ModeSymlink == 0 {
			dir = next
			continue
		}
		if hops >= 64 {
			break
		}
		hops++
		target, err := os.Readlink(next)
		if err != nil {
			break
		}
		if !filepath.IsAbs(target) {
			target = strings.TrimSuffix(dir, "/") + "/" + target
		}
		if more {
			target += "/" + rest
		}
		if len(target) > 64<<10 {
			break
		}
		out.WriteString(" -> ")
		out.WriteString(target)
		pending, dir = target[1:], "/"
	}
	return out.String()
}

// Pattern searches list the shell's namespaces in order. The command
// table is only for display. It can include directories and non-executable
// files, so never use it to start a program or authorize a PATH hit.
func commandDisplayTable(searchPath string) map[string]string {
	table := make(map[string]string)
	for _, dir := range filepath.SplitList(searchPath) {
		if !filepath.IsAbs(dir) {
			continue
		}
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			name := entry.Name()
			if _, ok := table[name]; ok {
				continue
			}
			table[name] = dir + "/" + name
		}
	}
	return table
}

func (m *machine) whencePatterns(whenceName string, args []string, pathOnly, all bool, emit func(string, resolution)) int {
	commands := commandDisplayTable(m.commandSearchPath())
	h := m.hashes()
	for k := range h.Explicit {
		commands[k] = h.Entries[k]
	}
	var aliases map[string]string
	var functions []string
	if !pathOnly {
		aliases = m.aliasTable(false)
		for k := range m.disabledAliases {
			delete(aliases, k)
		}
		functions = m.functionNames()
	}
	var delayed []zMatcher
	seen, invalid := false, false
	for _, pat := range args {
		matcher, err := m.options().compilePattern(pat)
		if err != nil {
			invalid = true
			m.reportCommandError(whenceName, fmt.Errorf("bad pattern : %s", pat))
			continue
		}
		group := func(kind string, words []string, table map[string]string) {
			found := make(map[string]bool)
			for _, k := range words {
				if matcher.matches(k) {
					found[k] = true
				}
			}
			for k := range table {
				if matcher.matches(k) {
					found[k] = true
				}
			}
			for _, name := range sortedKeys(found) {
				seen = true
				value := name
				if table != nil {
					value = table[name]
				}
				label := kind
				if kind == "command" && h.Explicit[name] {
					label = "hashed"
				}
				emit(name, resolution{label, value})
			}
		}
		if !pathOnly {
			group("alias", nil, aliases)
			group("reserved", m.reservedNames(false), nil)
			group("function", functions, nil)
			group("builtin", m.builtinNames(false), nil)
		}
		if all {
			delayed = append(delayed, matcher)
		} else {
			group("command", nil, commands)
		}
	}
	// With -ma all external names are resolved after the shell namespaces.
	// Keep only compiled patterns, not the cross product of patterns and names.
	for _, matcher := range delayed {
		found := make(map[string]bool)
		for k := range commands {
			if matcher.matches(k) {
				found[k] = true
			}
		}
		for _, name := range sortedKeys(found) {
			seen = true
			for _, r := range m.resolveName(name, true, true, false) {
				emit(name, r)
			}
		}
	}
	if invalid || !seen {
		return 1
	}
	return 0
}

func (m *machine) whence(a []string) int {
	mode := map[string]byte{"type": 'v', "which": 'c', "where": 'c', "command": 'C'}[a[0]]
	pathOnly, all, functions := false, a[0] == "where", false
	args := a[1:]
	system := false
	if a[0] == "command" {
		args, mode, system = commandOptions(args)
	}
	links, chain, match := false, false, false
	width := -1
	fail := func(format string, values ...any) int {
		m.reportCommandError(a[0], fmt.Errorf(format, values...))
		return 1
	}
	flags := map[string]string{"whence": "acfvpwxsSm", "type": "afpwsSm", "which": "apwxsSm", "where": "pwxsSm"}[a[0]]
	for a[0] != "command" && len(args) > 0 && strings.HasPrefix(args[0], "-") {
		flag := args[0]
		args = args[1:]
		if flag == "--" || flag == "-" {
			break
		}
		for i, ch := range flag[1:] {
			if !strings.ContainsRune(flags, ch) {
				return fail("bad option: -%c", ch)
			}
			switch ch {
			case 'p':
				pathOnly = true
			case 'm':
				match = true
			case 's', 'S':
				links = true
				chain = chain || ch == 'S'
			case 'f':
				functions = true
			case 'a':
				all = true
			case 'w':
				mode = 'w'
			case 'c':
				if mode != 'w' {
					mode = 'c'
				}
			case 'v':
				if mode == 0 {
					mode = 'v'
				}
			case 'x':
				var err error
				width, args, err = functionTabWidth(flag[2+i:], args)
				if err != nil {
					return fail("%s", err)
				}
			}
			if ch == 'x' {
				break
			}
		}
	}
	if len(args) == 0 {
		return 1
	}
	emit := func(name string, r resolution) {
		if links && (!match || all) && mode != 'w' && r.kind == "command" {
			r.value = describeLinks(r.value, chain)
		}
		if r.kind == "function" && (mode == 'c' || functions) {
			m.showFunctionWidth(name, width)
			return
		}
		if r.kind == "alias" {
			if _, ok := m.globalAliases[name]; ok {
				r.kind = "global alias"
			}
		} else if r.kind == "suffix alias" {
			name = aliasSuffix(name)
		}
		display := name
		if r.kind == "function" && (mode == 'v' || mode == 'w') {
			display = visibleParameter(name, byteLocale(wordEnv{machine: m, shell: m.vars}))
		}
		switch mode {
		case 'w':
			fmt.Println(display + ": " + r.kind)
		case 'v':
			desc := r.value
			switch r.kind {
			case "hashed":
				desc = "hashed to " + r.value
			case "alias":
				desc = "an alias for " + r.value
			case "global alias", "suffix alias":
				desc = "a " + r.kind + " for " + r.value
			case "function":
				if spec, ok := m.lazy[name]; ok && m.procedures[name] == nil {
					desc = "an autoload shell function"
					if spec.dir != "" {
						desc += " from " + declarationQuote(spec.dir) + "/" + name
					}
				} else {
					origin := m.functionFiles[name]
					source := "zsh"
					if origin.Autoload {
						source = declarationQuote(strings.TrimSuffix(origin.File, "/"+name)) + "/" + name
					} else if origin.File != "" {
						source = declarationQuote(origin.File)
					}
					desc = "a shell function from " + source
				}
			case "builtin":
				desc = "a shell builtin"
			case "reserved":
				desc = "a reserved word"
			}
			fmt.Println(display + " is " + desc)
		case 'c':
			switch r.kind {
			case "alias":
				fmt.Println(name + ": aliased to " + r.value)
			case "global alias":
				fmt.Println(name + ": globally aliased to " + r.value)
			case "suffix alias":
				fmt.Println(name + ": suffix aliased to " + r.value)
			case "builtin":
				fmt.Println(name + ": shell built-in command")
			case "reserved":
				fmt.Println(name + ": shell reserved word")
			default:
				fmt.Println(r.value)
			}
		case 'C':
			if r.kind == "alias" {
				fmt.Println("alias " + name + "=" + zshQuote(r.value))
			} else if r.kind == "global alias" {
				fmt.Println("alias -g " + name + "=" + declarationQuote(r.value))
			} else {
				fmt.Println(r.value)
			}
		default:
			fmt.Println(r.value)
		}
	}
	if match {
		return m.whencePatterns(a[0], args, pathOnly, all, emit)
	}
	seen := false
	rc := 0
	for _, name := range args {
		matches := m.resolveName(name, pathOnly, all, system)
		if len(matches) == 0 {
			// With -a, missing names are only reported until the first match.
			if all && seen {
				continue
			}
			if all && mode == 0 {
				continue
			}
			rc = 1
			if mode == 'w' {
				fmt.Println(name + ": none")
			} else if mode == 'v' || mode == 'c' {
				fmt.Println(name + " not found")
			}
		}
		for _, r := range matches {
			seen = true
			emit(name, r)
		}
	}
	if !seen {
		return 1
	}
	return rc
}

func functionTabWidth(n string, args []string) (int, []string, error) {
	if n == "" {
		if len(args) == 0 {
			return 0, args, fmt.Errorf("argument expected: -x")
		}
		n, args = args[0], args[1:]
	}
	if n == "-" || n == "+" || n == "" {
		n = "0"
	}
	v, err := strconv.Atoi(n)
	if err != nil {
		return 0, args, fmt.Errorf("number expected after -x")
	}
	if v < 0 {
		v = 0
	}
	if v > 4096 {
		return 0, args, fmt.Errorf("tab width too large")
	}
	return v, args, nil
}
