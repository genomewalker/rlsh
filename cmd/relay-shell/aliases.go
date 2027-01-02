package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// An alias replacement is a sequence of parsed words. Never interpolate
// caller arguments into the definition or evaluate expanded argument text.
func (m *machine) expandAliases(stmts []*syntax.Stmt) error {
	if m.extra.noAliases || len(m.aliasText)+len(m.globalAliases)+len(m.suffixAliases) == 0 {
		return nil
	}
	budget, substitutions := 1<<20, 0
	var failure error
	type key struct {
		name   string
		suffix bool
	}
	active := map[key]bool{}
	for _, st := range stmts {
		syntax.Walk(st, func(n syntax.Node) bool {
			if failure != nil {
				return false
			}
			call, ok := n.(*syntax.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			var out []*syntax.Word
			next := false
			var expand func(*syntax.Word)
			expand = func(word *syntax.Word) {
				if failure != nil {
					return
				}
				command := len(out) == 0
				name := word.Lit()
				k := key{name: name}
				body, found := m.globalAliases[name]
				if !found && (command || next) {
					body, found = m.aliasText[name]
				}
				found = found && !m.disabledAliases[name]
				next = false
				if !found && command {
					if ext := aliasSuffix(name); ext != "" {
						body, found = m.activeSuffix(ext)
						k = key{ext, true}
					}
				}
				if !found || name == "" || active[k] {
					out = append(out, word)
					return
				}
				substitutions++
				budget -= len(body) + 1
				if substitutions > 512 || budget < 0 || len(active) >= 64 {
					failure = fmt.Errorf("alias expansion limit reached")
					return
				}
				if strings.TrimSpace(body) != "" {
					list, _, err := parseCommand(body, func() (string, error) { return "", io.EOF })
					if err != nil || len(list) != 1 || list[0].Negated || list[0].Background || len(list[0].Redirs) != 0 || strings.ContainsAny(body, "\r\n") {
						failure = fmt.Errorf("alias %s: expected one simple command", name)
						return
					}
					prefix, ok := list[0].Cmd.(*syntax.CallExpr)
					if !ok || len(prefix.Assigns) > 0 || len(prefix.Args) == 0 {
						failure = fmt.Errorf("alias %s: expected command words", name)
						return
					}
					active[k] = true
					for _, w := range prefix.Args {
						expand(w)
					}
					delete(active, k)
				}
				// A suffix alias prefixes its operand, including the extension.
				if k.suffix {
					out = append(out, word)
					next = false
				} else if strings.HasSuffix(body, " ") || strings.HasSuffix(body, "\t") {
					next = true
				}
			}
			for _, w := range call.Args {
				expand(w)
			}
			if len(out) == 0 {
				out = []*syntax.Word{{Parts: []syntax.WordPart{&syntax.Lit{Value: ":"}}}}
			}
			call.Args = out
			return failure == nil
		})
	}
	return failure
}

func aliasSuffix(name string) string {
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		return name[i+1:]
	}
	return ""
}

func (m *machine) aliasMask(suffix bool) *map[string]bool {
	if suffix {
		return &m.disabledSuffixes
	}
	return &m.disabledAliases
}

func (m *machine) activeSuffix(name string) (string, bool) {
	v, ok := m.suffixAliases[name]
	return v, ok && !m.disabledSuffixes[name]
}

func (m *machine) aliasValue(name string) (string, bool) {
	if v, ok := m.globalAliases[name]; ok {
		return v, true
	}
	if v, ok := m.aliasText[name]; ok {
		return v, true
	}
	args, ok := m.aliases[name]
	return strings.Join(args, " "), ok
}

// Regular and global aliases share one hash. The suffix hash grows
// independently. Deletion never shrinks either table.
const (
	aliasBuckets  = 23
	suffixBuckets = 11
)

func (m *machine) forgetSuffix(name string) {
	delete(m.disabledSuffixes, name)
	m.suffixOrder.removeKey(name)
	delete(m.suffixAliases, name)
}

func (m *machine) forgetAlias(name string) {
	m.aliasOrder.removeKey(name)
	m.clearAliasValue(name)
}

func (m *machine) clearAliasValue(name string) {
	delete(m.disabledAliases, name)
	delete(m.aliasText, name)
	delete(m.globalAliases, name)
	delete(m.aliases, name)
}

func (m *machine) aliasTable(suffix bool) map[string]string {
	if suffix {
		return m.suffixAliases
	}
	table := m.regularAliases()
	maps.Copy(table, m.globalAliases)
	return table
}

func (m *machine) aliasCommand(argv []string) error {
	cmd, args := argv[0], argv[1:]
	remove := cmd == "unalias"
	var list, names, pattern, all, regular, global, suffix bool
	flags := false
	for len(args) > 0 && (strings.HasPrefix(args[0], "-") || !remove && strings.HasPrefix(args[0], "+")) {
		word := args[0]
		args = args[1:]
		flags = true
		if word == "--" || word == "-" {
			break
		}
		if word[0] == '+' {
			names = true
		}
		if word == "+" {
			break
		}
		for _, opt := range word[1:] {
			switch {
			case opt == 'm':
				pattern = true
			case opt == 's':
				suffix = true
			case remove && opt == 'a':
				all = true
			case !remove && opt == 'r':
				regular = true
			case !remove && opt == 'g':
				global = true
			case !remove && opt == 'L':
				list = true
			default:
				return fmt.Errorf("bad option: %c%c", word[0], opt)
			}
		}
	}
	if regular && global || suffix && (regular || global) {
		return fmt.Errorf("illegal combination of options")
	}
	if all {
		if len(args) != 0 {
			return fmt.Errorf("-a: too many arguments")
		}
		if suffix {
			m.suffixOrder.Keys = nil
			clear(m.disabledSuffixes)
			clear(m.suffixAliases)
		} else {
			m.aliasOrder.Keys = nil
			clear(m.aliasText)
			clear(m.disabledAliases)
			clear(m.globalAliases)
			clear(m.aliases)
		}
		return nil
	}
	if remove && len(args) == 0 {
		return fmt.Errorf("not enough arguments")
	}
	// Legacy rlsh profiles use "alias name command [args...]". Keep
	// those literal argv prefixes separate from Zsh replacement words.
	if !remove && !flags && len(args) >= 2 && namePattern.MatchString(args[0]) && args[1] != "" {
		_, exists := m.aliasValue(args[0])
		_, second := m.aliasValue(args[1])
		if !exists && !second && !strings.Contains(args[1], "=") && (m.tty || !m.commandText || args[1] == "micromamba") {
			if m.aliases == nil {
				m.aliases = map[string][]string{}
			}
			m.aliasOrder.addKey(args[0], aliasBuckets)
			m.aliases[args[0]] = args[1:]
			return nil
		}
	}
	visit := func(name string) {
		value, ok := m.aliasValue(name)
		_, isGlobal := m.globalAliases[name]
		if suffix {
			value, ok = m.suffixAliases[name]
		}
		if !ok || (!remove && (*m.aliasMask(suffix))[name]) {
			if !pattern && len(args) > 0 {
				if remove {
					m.reportCommandError(cmd, fmt.Errorf("no such hash table element: %s", name))
				}
				m.status = 1
			}
			return
		}
		if remove {
			if suffix {
				m.forgetSuffix(name)
			} else {
				m.forgetAlias(name)
			}
			return
		}
		if regular && isGlobal || global && !isGlobal {
			return
		}
		if list {
			fmt.Print("alias ")
			if suffix {
				fmt.Print("-s ")
			} else if isGlobal {
				fmt.Print("-g ")
			}
			if strings.HasPrefix(name, "-") || strings.HasPrefix(name, "+") {
				fmt.Print("-- ")
			}
		} else if names {
			fmt.Println(name)
			return
		}
		fmt.Printf("%s=%s\n", declarationQuote(name), declarationQuote(value))
	}
	if len(args) == 0 || pattern {
		keys := slices.Sorted(maps.Keys(m.aliasTable(suffix)))
		if len(args) == 0 {
			for _, k := range keys {
				visit(k)
			}
			return nil
		}
		matched := false
		for _, pat := range args {
			match, err := m.options().compilePattern(pat)
			if err != nil {
				m.reportCommandError(cmd, fmt.Errorf("bad pattern : %s", pat))
				m.status = 1
				continue
			}
			for _, k := range keys {
				if match.matches(k) {
					matched = true
					visit(k)
				}
			}
		}
		if remove && !matched {
			m.status = 1
		}
		return nil
	}
	for _, arg := range args {
		name, value, assign := strings.Cut(arg, "=")
		if remove {
			visit(arg)
			continue
		}
		if name == "" && assign {
			// Like Zsh, abort this input while retaining the accumulated lookup status.
			m.reportCommandError("", fmt.Errorf("bad assignment"))
			m.interrupted = true
			return nil
		}
		if !assign || list {
			visit(name)
			continue
		}
		m.defineAlias(name, value, global, suffix)
	}
	return nil
}

func (m *machine) defineAlias(name, value string, global, suffix bool) {
	dst := &m.aliasText
	if suffix {
		delete(m.disabledSuffixes, name)
		dst = &m.suffixAliases
		if _, ok := m.suffixAliases[name]; !ok {
			m.suffixOrder.addKey(name, suffixBuckets)
		}
	} else {
		if _, ok := m.aliasValue(name); !ok {
			m.aliasOrder.addKey(name, aliasBuckets)
		}
		m.clearAliasValue(name)
		if global {
			dst = &m.globalAliases
		}
	}
	if *dst == nil {
		*dst = map[string]string{}
	}
	(*dst)[name] = value
}

func (m *machine) regularAliases() map[string]string {
	t := make(map[string]string, len(m.aliasText)+len(m.aliases))
	for k, args := range m.aliases {
		t[k] = strings.Join(args, " ")
	}
	maps.Copy(t, m.aliasText)
	return t
}

// Zsh autoloads each special parameter independently. An unset before
// the first lookup addresses the placeholder, not the underlying hash.
type lazyParamState uint8

const (
	paramUnloaded lazyParamState = iota
	paramLoaded
	paramDetached
	paramRemoved
)

func (m *machine) aliasParameter(k string) bool {
	base := strings.TrimPrefix(k, "dis_")
	return (base == "aliases" || base == "galiases" || base == "saliases") && !m.localParameter(k) && m.lazyParams[k] != paramRemoved
}

func (m *machine) markLazyParameter(k string, state lazyParamState) {
	if m.lazyParams == nil {
		m.lazyParams = map[string]lazyParamState{}
	}
	m.lazyParams[k] = state
}

func (m *machine) unsetAliasEntry(k, sub string) error {
	switch m.lazyParams[k] {
	case paramUnloaded:
		return invalidScalarIndex(k)
	case paramDetached:
		return nil
	}
	base, disabled := strings.CutPrefix(k, "dis_")
	if (*m.aliasMask(base == "saliases"))[sub] != disabled {
		return nil
	}
	if base == "saliases" {
		m.forgetSuffix(sub)
	} else if _, global := m.globalAliases[sub]; global == (base == "galiases") {
		m.forgetAlias(sub)
	}
	return nil
}

func (m *machine) writeAliasParameter(k string, pairs map[string]string, order assocOrder, indexed, appendAll bool) {
	m.markLazyParameter(k, paramLoaded)
	base, disabled := strings.CutPrefix(k, "dis_")
	suffix := base == "saliases"
	if !indexed {
		// For these special hashes Zsh ignores an empty replacement and
		// clears just the selected table on a whole-association append.
		if !appendAll && len(pairs) == 0 {
			return
		}
		table := m.aliasEntries(k)
		for name := range table {
			if suffix {
				m.forgetSuffix(name)
			} else {
				m.forgetAlias(name)
			}
		}
		if appendAll {
			return
		}
	}
	// A replacement is copied from a temporary associative parameter
	// in its traversal order, not the original word order.
	keys := slices.Collect(maps.Keys(pairs))
	if len(keys) > 1 {
		order.sortKeys(keys, 17)
	}
	for _, name := range keys {
		m.defineAlias(name, pairs[name], base == "galiases", suffix)
		setDisabled(m.aliasMask(suffix), name, disabled)
	}
}

// All alias parameters are filtered views of the same two ordered hashes.
// Keep disabled entries in place so enabling preserves traversal order.
func (m *machine) aliasEntries(k string) map[string]string {
	base, disabled := strings.CutPrefix(k, "dis_")
	var table map[string]string
	switch base {
	case "aliases":
		table = m.regularAliases()
	case "galiases":
		table = maps.Clone(m.globalAliases)
	case "saliases":
		table = maps.Clone(m.suffixAliases)
	}
	mask := *m.aliasMask(base == "saliases")
	maps.DeleteFunc(table, func(name, _ string) bool { return mask[name] != disabled })
	return table
}

type aliasSnapshot struct {
	Controls                 *compctlTable
	Widgets                  widgetChanges
	Keys                     *keyMaps
	Scheduled                []scheduledEvent
	LoadedModules            moduleState
	Disabled, DisabledSuffix map[string]bool
	Regular, Global, Suffix  map[string]string
	Params                   map[string]lazyParamState
	Order, SuffixOrder       assocOrder
}

func (m *machine) snapshotAliases() aliasSnapshot {
	regular := maps.Clone(m.aliasText)
	for k := range m.disabledAliases {
		delete(regular, k)
	}
	return aliasSnapshot{Regular: regular, Global: m.aliasEntries("galiases"), Suffix: m.aliasEntries("saliases")}
}

// Internal children inherit definitions as data for future reads and eval.
func (m *machine) childAliases() string {
	b, _ := json.Marshal(aliasSnapshot{Regular: m.aliasText, Global: m.globalAliases, Suffix: m.suffixAliases, Disabled: m.disabledAliases, DisabledSuffix: m.disabledSuffixes, Params: m.lazyParams, LoadedModules: m.loadedModules, Scheduled: m.scheduled, Keys: m.keys, Widgets: m.widgets, Controls: m.compctls, Order: m.aliasOrder, SuffixOrder: m.suffixOrder})
	return string(b)
}

func (m *machine) loadAliases(raw string) error {
	var aliases aliasSnapshot
	if err := json.Unmarshal([]byte(raw), &aliases); err != nil {
		return err
	}
	m.disabledAliases, m.disabledSuffixes = aliases.Disabled, aliases.DisabledSuffix
	m.lazyParams = aliases.Params
	m.loadedModules = aliases.LoadedModules
	m.scheduled = aliases.Scheduled
	m.keys = aliases.Keys
	m.widgets = aliases.Widgets
	m.compctls = aliases.Controls
	m.aliasText, m.globalAliases, m.suffixAliases = aliases.Regular, aliases.Global, aliases.Suffix
	// Profile argv aliases are deliberately not inherited as shell text.
	for _, t := range []struct {
		dst     *assocOrder
		order   assocOrder
		table   map[string]string
		initial uint32
	}{
		{&m.aliasOrder, aliases.Order, m.aliasTable(false), aliasBuckets},
		{&m.suffixOrder, aliases.SuffixOrder, aliases.Suffix, suffixBuckets},
	} {
		if t.order.validFor(t.table, t.initial) {
			*t.dst = t.order
		} else {
			*t.dst = assocOrder{}
			for _, k := range slices.Sorted(maps.Keys(t.table)) {
				t.dst.addKey(k, t.initial)
			}
		}
	}
	return nil
}
