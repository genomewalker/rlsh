package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const nativeBuiltins = ": . alias unalias autoload functions unfunction emulate source eval exec trap return break continue shift getopts zparseopts zstyle setopt unsetopt set cd chdir dirs pushd popd exit unset fg bg jobs wait disown echo print printf read test true false pwd export readonly local typeset declare integer let command builtin whence type which"
const reservedWords = "local typeset export declare readonly float repeat select coproc nocorrect foreach end integer if then elif else fi for in while until case esac do done function time { } [[ ]] !"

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
		if listed(nativeBuiltins, name) {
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
		if v, ok := m.aliasValue(name); ok {
			add("alias", v)
		}
		if listed(reservedWords, name) {
			add("reserved", name)
		}
		_, lazy := m.lazy[name]
		_, native := m.functions[name]
		if lazy || native || m.procedures[name] != nil {
			add("function", name)
		}
		if listed(nativeBuiltins, name) {
			add("builtin", name)
		}
		if len(found) > 0 && !all {
			return found[:1]
		}
	}
	if all && !filepath.IsAbs(name) {
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if !filepath.IsAbs(dir) {
				continue
			}
			if path, err := exec.LookPath(dir + "/" + name); err == nil {
				add("command", path)
			}
		}
	} else if path, err := commandPath(command{argv: []string{name}}); err == nil {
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

func (m *machine) whence(a []string) int {
	mode := map[string]byte{"type": 'v', "which": 'c', "command": 'C'}[a[0]]
	pathOnly, all, functions := false, false, false
	args := a[1:]
	system := false
	if a[0] == "command" {
		args, mode, system = commandOptions(args)
	}
	width := -1
	fail := func(format string, values ...any) int {
		m.reportCommandError(a[0], fmt.Errorf(format, values...))
		return 1
	}
	flags := map[string]string{"whence": "acfvpwx", "type": "afpw", "which": "apwx"}[a[0]]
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
				n := flag[2+i:]
				if n == "" {
					if len(args) == 0 {
						return fail("argument expected: -x")
					}
					n, args = args[0], args[1:]
				}
				if n == "-" || n == "+" || n == "" {
					n = "0"
				}
				v, err := strconv.Atoi(n)
				if err != nil {
					return fail("number expected after -x")
				}
				if v < 0 {
					v = 0
				}
				if v > 4096 {
					return fail("tab width too large")
				}
				width = v
			}
			if ch == 'x' {
				break
			}
		}
	}
	if len(args) == 0 {
		return 1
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
			if r.kind == "function" && (mode == 'c' || functions) {
				m.showFunctionWidth(name, width)
				continue
			}
			switch mode {
			case 'w':
				fmt.Println(name + ": " + r.kind)
			case 'v':
				desc := r.value
				switch r.kind {
				case "alias":
					desc = "an alias for " + r.value
				case "function":
					source := m.zero
					if m.sourceName == "" {
						source = "zsh"
					}
					desc = "a shell function from " + source
					if _, ok := m.lazy[name]; ok && m.procedures[name] == nil {
						desc = "an autoload shell function"
					}
				case "builtin":
					desc = "a shell builtin"
				case "reserved":
					desc = "a reserved word"
				}
				fmt.Println(name + " is " + desc)
			case 'c':
				switch r.kind {
				case "alias":
					fmt.Println(name + ": aliased to " + r.value)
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
				} else {
					fmt.Println(r.value)
				}
			default:
				fmt.Println(r.value)
			}
		}
	}
	if !seen {
		return 1
	}
	return rc
}
