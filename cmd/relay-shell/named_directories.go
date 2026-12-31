package main

import (
	"fmt"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Directory hashes and command hashes are separate namespaces. Leave
// non-directory invocations on the existing command lookup path.
func directoryHashArgs(args []string) bool {
	for _, arg := range args {
		if len(arg) < 2 || arg[0] != '-' || arg == "--" {
			break
		}
		if strings.ContainsRune(arg, 'd') {
			return true
		}
	}
	return false
}

func (m *machine) directoryHash(cmd string, args []string) error {
	remove := cmd == "unhash"
	var list, verbose, pattern, reset bool
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		word := args[0]
		args = args[1:]
		if word == "--" || word == "-" {
			break
		}
		for _, opt := range word[1:] {
			if remove && opt != 'm' && opt != 'd' {
				return fmt.Errorf("bad option: -%c", opt)
			}
			switch opt {
			case 'd':
			case 'm':
				pattern = true
			case 'r':
				reset = true
			case 'v':
				verbose = true
			case 'L':
				list = true
			default:
				return fmt.Errorf("bad option: -%c", opt)
			}
		}
	}
	if remove && len(args) == 0 {
		return fmt.Errorf("not enough arguments")
	}
	if reset && len(args) > 0 {
		return fmt.Errorf("too many arguments")
	}
	// Use the ordinary association storage so shell child snapshots and
	// writes to nameddirs[key] see the very same entries as tilde expansion.
	table := m.namedDirectories()
	if table == nil {
		table = map[string]string{}
		m.detachedDirs = table
	}
	if reset {
		clear(table)
		return nil
	}
	show := func(key string) {
		if list {
			fmt.Print("hash -d ")
		}
		fmt.Printf("%s=%s\n", declarationQuote(key), declarationQuote(table[key]))
	}
	if len(args) == 0 || pattern {
		keys := make([]string, 0, len(table))
		for k := range table {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(args) == 0 {
			for _, k := range keys {
				show(k)
			}
			return nil
		}
		matched := false
		for _, arg := range args {
			match, err := compileZPattern(arg, m.options().extendedGlob)
			if err != nil {
				return err
			}
			for _, k := range keys {
				if !match.matches(k) {
					continue
				}
				matched = true
				if remove {
					delete(table, k)
				} else {
					show(k)
				}
			}
		}
		if remove && !matched {
			m.status = 1
		}
		return nil
	}
	for _, arg := range args {
		if remove {
			if _, ok := table[arg]; !ok {
				m.reportCommandError(cmd, fmt.Errorf("no such hash table element: %s", arg))
				m.status = 1
			}
			delete(table, arg)
			continue
		}
		key, value, assign := strings.Cut(arg, "=")
		if assign {
			table[key] = value
		}
		if _, ok := table[key]; ok {
			if verbose {
				show(key)
			}
		} else if _, found, err := (wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc, zero: m.zero}).lookupNamedDirectory(key); err != nil || !found || key == "" {
			m.reportCommandError(cmd, fmt.Errorf("no such directory name: %s", key))
			m.status = 1
		}
	}
	return nil
}

func (m *machine) namedDirectories() map[string]string {
	if dirs := m.assoc["nameddirs"]; dirs != nil {
		return dirs
	}
	return m.detachedDirs
}

// Hash arguments have assignment expansion after a literal equals sign.
// Split the original word, never an expanded value, and expand each part once.
func hashFields(cfg *expand.Config, args []*syntax.Word) ([]string, error) {
	var out []string
	for _, w := range args {
		if len(w.Parts) > 0 {
			if first, ok := w.Parts[0].(*syntax.Lit); ok {
				key, rhs, assign := strings.Cut(first.Value, "=")
				if assign && key != "" && !strings.Contains(key, "\\") && (strings.Contains(rhs, "~") || strings.HasPrefix(rhs, "=") || strings.Contains(rhs, ":=")) {
					value := &syntax.Word{Parts: append([]syntax.WordPart{&syntax.Lit{Value: rhs}}, w.Parts[1:]...)}
					v, err := assignmentLiteral(cfg, value)
					if err != nil {
						return nil, err
					}
					out = append(out, key+"="+v)
					continue
				}
			}
		}
		fields, err := arrayFields(cfg, w)
		if err != nil {
			return nil, err
		}
		out = append(out, fields...)
	}
	return out, nil
}
