package main

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// Unlike built-in PATH and path, either name of a user-defined tie may
// be hidden independently by a local. Keep each binding with its name.
type parameterTie struct {
	Scalar, Array, Sep string
}

func (m *machine) bindTie(name string, tie parameterTie) {
	if tie.Scalar == "" {
		delete(m.ties, name)
		return
	}
	if m.ties == nil {
		m.ties = make(map[string]parameterTie)
	}
	m.ties[name] = tie
}

func (m *machine) tiedPeer(name string) string {
	if t, ok := m.ties[name]; ok {
		if t.Scalar == name {
			return t.Array
		}
		return t.Scalar
	}
	return pathPeer(name)
}

func (m *machine) tiedScalar(name string) string {
	if t, ok := m.ties[name]; ok && t.Array == name {
		return t.Scalar
	}
	return pathScalar(name)
}

// A name can be hidden by several nested locals. Only the frame
// holding the other half of this tie should see a write or an unset.
func (m *machine) hiddenTie(t parameterTie, name string) *callFrame {
	for f := m.frame; f != nil; f = f.parent {
		if old, ok := f.locals[name]; ok && old.tie == t {
			return f
		}
	}
	return nil
}

func (m *machine) unsetHiddenPeer(k string) error {
	t, ok := m.ties[k]
	if !ok || m.visiblePeer(k) != "" {
		return nil
	}
	peer := m.tiedPeer(k)
	if f := m.hiddenTie(t, peer); f != nil {
		if f.locals[peer].readonly {
			return readonlyError(peer)
		}
		f.locals[peer] = savedLocal{}
	}
	return nil
}

func (m *machine) storeTied(t parameterTie, from string, list []string) error {
	if m.unique[from] {
		list = uniqueValues(list)
	}
	value := strings.Join(list, t.Sep)
	if m.ties[t.Scalar] == t {
		if err := m.storeScalar(t.Scalar, value); err != nil {
			return err
		}
	} else if f := m.hiddenTie(t, t.Scalar); f != nil {
		old := f.locals[t.Scalar]
		old.state.value = value
		old.state.environment = value
		f.locals[t.Scalar] = old
	}
	if m.ties[t.Array] == t {
		if m.arrays == nil {
			m.arrays = make(map[string][]string)
		}
		m.arrays[t.Array] = list
	} else if f := m.hiddenTie(t, t.Array); f != nil {
		old := f.locals[t.Array]
		old.state.array = list
		f.locals[t.Array] = old
	}
	return nil
}

func tieName(k string) bool {
	if !namePattern.MatchString(k) || specialString(k) || pathPeer(k) != "" {
		return false
	}
	switch k {
	case shellVarsKey, subshellLevel, "ARGC", "PPID", "TTYIDLE", "UID", "GID", "EUID", "EGID", "HOME", "TERM", "IFS", "SHLVL", "SECONDS", "FUNCNEST", "RANDOM", "COLUMNS", "LINES", "OPTIND", "OPTARG", "PWD", "OLDPWD", "LINENO", "status", "argv", "pipestatus", "PIPESTATUS", "keymaps", "zsh_scheduled_events", "patchars", "dis_patchars", "reswords", "dis_reswords", "historywords", "funcstack", "funcfiletrace", "funcsourcetrace", "functrace", "dirstack", "nameddirs", "options", "commands", "galiases", "saliases", "aliases", "dis_aliases", "dis_galiases", "dis_saliases", "functions", "dis_functions", "functions_source", "dis_functions_source", "builtins", "dis_builtins", "history", "HISTSIZE", "SAVEHIST", "HISTCMD", "widgets", "termcap", "terminfo", "modules", "parameters":
		return false
	}
	return true
}

func (m *machine) declareTie(variant string, opts declOptions, items []declItem, scoped bool) error {
	problem := func(s string) error { return declarationOptionError{variant, s} }
	if len(items) < 2 {
		return problem("-T requires names of scalar and array")
	}
	if len(items) > 3 {
		return problem("too many arguments for -T")
	}
	s, a := items[0], items[1]
	if s.indexed {
		return problem("first argument of tie must be scalar: " + s.name)
	}
	if !a.naked && !a.indexed {
		return problem("second argument of tie must be array: " + a.name)
	}
	if !s.naked && !a.naked {
		return problem("only one tied parameter can have value: " + s.name)
	}
	if s.name == a.name {
		return problem("can't tie a variable to itself: " + s.name)
	}
	t := parameterTie{s.name, a.name, ":"}
	if len(items) == 3 {
		if !items[2].naked {
			return problem("third argument of tie must be join character")
		}
		ch, n := utf8.DecodeRuneInString(items[2].name)
		if n == 0 {
			ch = 0
		}
		t.Sep = string(ch)
	}
	fresh := func(k string) bool { _, local := m.frameLocal(k); return scoped && !local }
	builtin := tiedScalars[s.name] == a.name && t.Sep == ":"
	if builtin && s.name == contextScalar {
		if !s.naked {
			return m.contextAssignmentError(s.name, scoped)
		}
		if !a.naked {
			return m.contextAssignmentError(a.name, scoped)
		}
		if scoped {
			m.localContext(s.name, opts.export)
			m.localContext(a.name, false)
		}
		return nil
	}
	var replaced string
	for _, k := range []string{s.name, a.name} {
		if !builtin && !tieName(k) {
			return declarationError{variant, k + ": can't change type of a special parameter"}
		}
		if fresh(k) {
			continue
		}
		if err := m.checkWritable(k); err != nil {
			return err
		}
		if old, ok := m.ties[k]; ok && (old.Scalar != s.name || old.Array != a.name) {
			if k == s.name {
				return problem("can't tie already tied scalar: " + k)
			}
			if old.Array != k || m.visiblePeer(k) == "" || m.readonly[old.Scalar] {
				return problem("can't tie already tied array: " + k)
			}
			replaced = old.Scalar
		}
	}
	if replaced != "" {
		if err := m.unsetVar(replaced); err != nil {
			return err
		}
		delete(m.ties, replaced)
		delete(m.hideValue, replaced)
		delete(m.unique, replaced)
		delete(m.justifications, replaced)
		delete(m.caseFlags, replaced)
		delete(m.types, replaced)
	}
	var list []string
	from := a.name
	switch {
	case !a.naked:
		list = a.list
	case !s.naked:
		// A scalar initializer writes through the existing separator.
		if old, ok := m.ties[s.name]; ok && !fresh(s.name) && !fresh(a.name) {
			t.Sep = old.Sep
		}
		from = s.name
		list = strings.Split(s.value, t.Sep)
	case !fresh(s.name):
		if _, ok := m.ties[s.name]; ok && !fresh(a.name) {
			list = m.arrays[a.name]
		} else if v, ok := m.lookupVar(s.name); ok {
			from = s.name
			list = strings.Split(v, t.Sep)
		}
	}
	for _, k := range []string{s.name, a.name} {
		if fresh(k) {
			m.saveLocal(k)
			if err := m.unsetVar(k); err != nil {
				return err
			}
		}
		delete(m.types, k)
		if opts.hideValue != 0 {
			m.markHideValue(k, opts.hideValue > 0)
		}
		if opts.unique || opts.clearUnique {
			m.markUnique(k, opts.unique)
		}
		if !builtin {
			m.bindTie(k, t)
		}
	}
	if err := m.unsetVar(a.name); err != nil {
		return err
	}
	if builtin {
		if err := m.setArray(a.name, list); err != nil {
			return err
		}
	} else if err := m.storeTied(t, from, list); err != nil {
		return err
	}
	if opts.export || variant == "export" {
		if err := m.exportVar(s.name); err != nil {
			return err
		}
	}
	if opts.readonly > 0 {
		m.markReadonly(s.name, true)
		m.markReadonly(a.name, true)
		if !a.naked {
			// System Zsh aborts after assigning a read-only array initializer,
			// leaving the prior command status unchanged.
			m.reportCommandError("", readonlyError(a.name))
			m.interrupted = true
		}
	}
	return nil
}

// Native children receive both values. Validate the relationship without
// letting metadata assign to a different variable or alter the environment.
func (m *machine) loadTies(ties []parameterTie) {
	for _, t := range ties {
		if !tieName(t.Scalar) || !tieName(t.Array) || t.Scalar == t.Array || utf8.RuneCountInString(t.Sep) != 1 || m.tiedPeer(t.Scalar) != "" || m.tiedPeer(t.Array) != "" {
			continue
		}
		list, indexed := m.arrays[t.Array]
		st := m.varState(t.Scalar)
		_, scalarArray := m.lookupVar(t.Array)
		if !indexed || !st.set || scalarArray || m.types[t.Scalar] != "" || m.types[t.Array] != "" || st.value != strings.Join(list, t.Sep) {
			continue
		}
		m.bindTie(t.Scalar, t)
		m.bindTie(t.Array, t)
	}
}

func (m *machine) listTies(namesOnly bool) {
	names := m.declarationNames()
	sort.Strings(names)
	for _, k := range names {
		if m.tiedPeer(k) != "" {
			if namesOnly {
				fmt.Println(k)
				continue
			}
			fmt.Println(m.declarationValue(k, m.declarationState(k)))
		}
	}
}

func (m *machine) visiblePeer(k string) string {
	peer := m.tiedPeer(k)
	if t, ok := m.ties[k]; ok && m.ties[peer] != t {
		return ""
	}
	return peer
}
