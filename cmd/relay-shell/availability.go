package main

import (
	"fmt"
	"maps"
	"slices"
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

func (m *machine) changeAvailability(a []string) int {
	disable := a[0] == "disable"
	args := a[1:]
	var patterns, aliases, suffix, functions bool
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		arg := args[0]
		args = args[1:]
		if arg == "--" || arg == "-" {
			break
		}
		for _, opt := range arg[1:] {
			switch opt {
			case 'm':
				patterns = true
			case 'f':
				functions = true
			case 'a':
				aliases = true
			case 's':
				suffix = true
			default:
				m.reportCommandError(a[0], fmt.Errorf("bad option: -%c", opt))
				return 1
			}
		}
	}
	disabled := &m.disabledBuiltins
	names := strings.Fields(nativeBuiltins)
	var table map[string]string
	if functions {
		disabled = &m.disabledFunctions
		names = m.allFunctionNames()
	} else if aliases || suffix {
		disabled = m.aliasMask(suffix)
		table = m.aliasTable(suffix)
		names = slices.Sorted(maps.Keys(table))
	}
	if len(args) == 0 {
		if functions {
			for _, name := range names {
				if (*disabled)[name] == disable {
					m.showFunction(name)
				}
			}
		} else if !aliases && !suffix {
			for _, name := range m.builtinNames(disable) {
				fmt.Println(name)
			}
		} else {
			for _, name := range names {
				if (*disabled)[name] == disable {
					fmt.Printf("%s=%s\n", declarationQuote(name), declarationQuote(table[name]))
				}
			}
		}
		return 0
	}
	matched, failed := false, false
	change := func(name string) {
		matched = true
		setDisabled(disabled, name, disable)
	}
	for _, arg := range args {
		if patterns {
			matcher, err := compileZPattern(arg, m.options().extendedGlob)
			if err != nil {
				m.reportCommandError(a[0], fmt.Errorf("bad pattern : %s", arg))
				failed = true
				continue
			}
			for _, name := range names {
				if matcher.matches(name) {
					change(name)
				}
			}
		} else if slices.Contains(names, arg) {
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

func setDisabled(mask *map[string]bool, name string, disabled bool) {
	if !disabled {
		delete(*mask, name)
		return
	}
	if *mask == nil {
		*mask = map[string]bool{}
	}
	(*mask)[name] = true
}
