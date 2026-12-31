package main

import (
	"fmt"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

func (m *machine) hashBuiltin(cmd string, args []string) error {
	remove := cmd == "unhash"
	reset := cmd == "rehash"
	var dirs, list, verbose, pattern, fill, aliases, funcs, suffix bool
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		word := args[0]
		args = args[1:]
		if word == "--" || word == "-" {
			break
		}
		for _, opt := range word[1:] {
			if cmd == "rehash" && opt != 'd' || remove && opt != 'm' && opt != 'd' && opt != 'a' && opt != 'f' && opt != 's' {
				return fmt.Errorf("bad option: -%c", opt)
			}
			switch opt {
			case 'a':
				if !remove {
					return fmt.Errorf("bad option: -%c", opt)
				}
				aliases = true
			case 'd':
				dirs = true
			case 's':
				if !remove {
					return fmt.Errorf("bad option: -s")
				}
				suffix = true
			case 'f':
				if remove {
					funcs = true
				} else {
					fill = true
				}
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
	if (reset || fill) && len(args) > 0 {
		return fmt.Errorf("too many arguments")
	}
	// Use the ordinary association storage so shell child snapshots and
	// writes to nameddirs[key] see the very same entries as tilde expansion.
	var table map[string]string
	var h *commandHashes
	if funcs {
		table = map[string]string{}
		for _, name := range m.functionNames() {
			table[name] = ""
		}
	} else if aliases || suffix {
		table = m.aliasTable(suffix)
	} else if dirs {
		table = m.namedDirectories()
		if table == nil {
			table = map[string]string{}
			m.detachedDirs = table
		}
	} else {
		h = m.hashes()
		table = h.Entries
	}
	if reset {
		clear(table)
		if h != nil {
			clear(h.Explicit)
			h.Filled = false
			h.derived = nil
			h.Removed = nil
		}
	}
	if fill && h != nil {
		h.fill()
	}
	if reset || fill {
		return nil
	}
	drop := func(key string) {
		if funcs {
			m.removeFunction(key)
			delete(table, key)
		} else if suffix {
			m.forgetSuffix(key)
		} else if aliases {
			m.forgetAlias(key)
			delete(table, key)
		} else if dirs {
			delete(table, key)
		} else {
			h.forget(key)
		}
	}
	show := func(key string) {
		if list && (pattern || len(args) == 0) {
			fmt.Print("hash ")
			if dirs {
				fmt.Print("-d ")
			}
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
				if remove {
					m.reportCommandError(cmd, fmt.Errorf("bad pattern : %s", arg))
					m.status = 1
					continue
				}
				return err
			}
			for _, k := range keys {
				if !match.matches(k) {
					continue
				}
				matched = true
				if remove {
					drop(k)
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
			drop(arg)
			continue
		}
		key, value, assign := strings.Cut(arg, "=")
		if assign {
			table[key] = value
			if h != nil {
				h.Explicit[key] = true
			}
		} else if h != nil {
			if _, ok := table[key]; !ok && key != "" && !strings.Contains(key, "/") {
				if path, err := commandPath(command{argv: []string{key}}); err == nil {
					table[key] = path
				}
			}
		}
		if _, ok := table[key]; ok {
			if verbose {
				show(key)
			}
		} else if !dirs {
			m.reportCommandError(cmd, fmt.Errorf("no such command: %s", key))
			m.status = 1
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

// (D) abbreviates only complete path components. Prefer the directory
// that saves the most bytes, retaining HOME on a tie. Quote the suffix
// separately so the generated tilde still denotes a directory.
func (m *machine) directoryParameter(s string, byteMode bool) string {
	home, _ := m.lookupVar("HOME")
	best, name, saved := 0, "", 0
	if strings.HasPrefix(s, "/") {
		match := func(dir, key string) {
			score := len(dir) - len(key)
			if len(dir) < 2 || score < saved || score == saved && key >= name || !strings.HasPrefix(s, dir) || len(s) > len(dir) && s[len(dir)] != '/' {
				return
			}
			best, name, saved = len(dir), key, score
		}
		match(home, "")
		for key, dir := range m.namedDirectories() {
			if key != "" && strings.Trim(key, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-.") == "" {
				match(dir, key)
			}
		}
	}
	if best > 0 {
		return "~" + name + quoteParameterLocale(s[best:], 0, byteMode)
	}
	return quoteParameterLocale(s, 0, byteMode)
}
