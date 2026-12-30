package main

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Keep Zsh alias source separate from legacy literal argv prefixes.
// Only parse the definition itself. Arguments at the use site stay AST nodes.
func (m *machine) expandAliases(stmts []*syntax.Stmt) error {
	if len(m.aliasText) == 0 || m.extra.noAliases {
		return nil
	}
	budget := 1 << 20
	substitutions := 0
	var failure error
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			if failure != nil {
				return false
			}
			call, ok := n.(*syntax.CallExpr)
			if !ok {
				return true
			}
			seen := map[string]bool{}
			for len(call.Args) > 0 {
				name := call.Args[0].Lit()
				body, found := m.aliasText[name]
				if !found || name == "" || seen[name] {
					break
				}
				substitutions++
				budget -= len(body) + 1
				if substitutions > 512 || budget < 0 || len(seen) >= 64 {
					failure = fmt.Errorf("alias expansion limit reached")
					return false
				}
				seen[name] = true
				if strings.TrimSpace(body) == "" {
					call.Args = call.Args[1:]
					if len(call.Args) == 0 {
						call.Args = []*syntax.Word{{Parts: []syntax.WordPart{&syntax.Lit{Value: ":"}}}}
					}
					continue
				}
				list, _, err := parseCommand(body, func() (string, error) { return "", io.EOF })
				if err != nil || len(list) != 1 || list[0].Negated || list[0].Background || len(list[0].Redirs) != 0 || strings.ContainsAny(body, "\r\n") {
					failure = fmt.Errorf("alias %s: expected one simple command", name)
					return false
				}
				prefix, ok := list[0].Cmd.(*syntax.CallExpr)
				if !ok || len(prefix.Assigns) > 0 || len(prefix.Args) == 0 {
					failure = fmt.Errorf("alias %s: expected command words", name)
					return false
				}
				// A recursive command substitution inside the replacement would
				// otherwise cause unbounded recursion in Walk.
				call.Args = append(prefix.Args, call.Args[1:]...)
			}
			return true
		})
	}
	return failure
}

func (m *machine) aliasValue(name string) (string, bool) {
	if body, ok := m.aliasText[name]; ok {
		return body, true
	}
	args, ok := m.aliases[name]
	return strings.Join(args, " "), ok
}

func (m *machine) aliasCommand(argv []string) error {
	remove := argv[0] == "unalias"
	args := argv[1:]
	list, names := false, false
	for len(args) > 0 {
		switch args[0] {
		case "-a":
			if !remove {
				return fmt.Errorf("alias: invalid flag -a")
			}
			clear(m.aliasText)
			clear(m.aliases)
			return nil
		case "-L":
			list = true
		case "+":
			names = true
		case "--", "-":
			args = args[1:]
			goto ready
		default:
			goto ready
		}
		args = args[1:]
	}
ready:
	if len(args) == 0 {
		if remove {
			return fmt.Errorf("unalias: expected name")
		}
		for k := range m.aliasText {
			args = append(args, k)
		}
		for k := range m.aliases {
			args = append(args, k)
		}
		sort.Strings(args)
	} else if !remove && len(args) >= 2 && !strings.Contains(args[0], "=") && !list && !names && namePattern.MatchString(args[0]) {
		if _, ok := m.aliasValue(args[0]); !ok && args[1] != "" {
			if m.aliases == nil {
				m.aliases = map[string][]string{}
			}
			m.aliases[args[0]] = args[1:]
			return nil
		}
	}
	for _, a := range args {
		if name, value, ok := strings.Cut(a, "="); ok && !remove {
			if name == "" || strings.ContainsAny(name, " \t\r\n") {
				return fmt.Errorf("alias: invalid name")
			}
			if m.aliasText == nil {
				m.aliasText = map[string]string{}
			}
			delete(m.aliases, name)
			m.aliasText[name] = value
			continue
		}
		value, ok := m.aliasValue(a)
		if !ok {
			m.status = 1
			continue
		}
		if remove {
			delete(m.aliases, a)
			delete(m.aliasText, a)
			continue
		}
		if list {
			fmt.Print("alias ")
		}
		if names {
			fmt.Println(a)
		} else {
			fmt.Printf("%s=%s\n", a, zshQuote(value))
		}
	}
	return nil
}

// Child programs have already been parsed. Carry aliases as data only,
// for queries and newly parsed code (source, eval and autoload).
func (m *machine) childAliases() string {
	b, _ := json.Marshal(m.aliasText)
	return string(b)
}
