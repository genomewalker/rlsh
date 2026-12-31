package main

import (
	"fmt"
	"strings"
)

func (m *machine) hasBuiltin(name string) bool {
	return !m.disabledBuiltins[name] && listed(nativeBuiltins, name)
}

func (m *machine) builtinNames(disabled bool) []string {
	names := map[string]bool{}
	for _, name := range strings.Fields(nativeBuiltins) {
		if m.disabledBuiltins[name] == disabled {
			names[name] = true
		}
	}
	return sortedKeys(names)
}

func (m *machine) changeBuiltins(a []string) int {
	disable := a[0] == "disable"
	args := a[1:]
	patterns := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		arg := args[0]
		args = args[1:]
		if arg == "--" || arg == "-" {
			break
		}
		for _, opt := range arg[1:] {
			if opt != 'm' {
				m.reportCommandError(a[0], fmt.Errorf("bad option: -%c", opt))
				return 1
			}
			patterns = true
		}
	}
	if len(args) == 0 {
		for _, name := range m.builtinNames(disable) {
			fmt.Println(name)
		}
		return 0
	}
	if m.disabledBuiltins == nil {
		m.disabledBuiltins = map[string]bool{}
	}
	matched, failed := false, false
	change := func(name string) {
		matched = true
		if disable {
			m.disabledBuiltins[name] = true
		} else {
			delete(m.disabledBuiltins, name)
		}
	}
	for _, arg := range args {
		if patterns {
			matcher, err := compileZPattern(arg, m.options().extendedGlob)
			if err != nil {
				m.reportCommandError(a[0], fmt.Errorf("bad pattern : %s", arg))
				failed = true
				continue
			}
			for _, name := range strings.Fields(nativeBuiltins) {
				if matcher.matches(name) {
					change(name)
				}
			}
		} else if listed(nativeBuiltins, arg) {
			change(arg)
		} else {
			m.reportCommandError(a[0], fmt.Errorf("no such hash table element: %s", arg))
			failed = true
		}
	}
	if failed || !matched {
		return 1
	}
	return 0
}
