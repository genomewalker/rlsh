package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

// Scalars live in one of two places. Exported scalars stay in the process
// environment, which every child receives. Shell-only scalars stay in
// m.vars and reach only native child shells, ( ... ) and $( ... ), through
// shellVarsKey. A name is never in both places. m.pending records names
// marked by export without a value; their first assignment is exported.
const shellVarsKey = "RLSH_SHELL_VARS"

type varState struct {
	assoc                  map[string]string
	array                  []string
	indexed                bool
	value                  string
	set, exported, pending bool
}

func (m *machine) lookupVar(k string) (string, bool) {
	if v, ok := m.vars[k]; ok {
		return v, true
	}
	return os.LookupEnv(k)
}

func (m *machine) varState(k string) varState {
	if a := m.assoc[k]; a != nil {
		return varState{assoc: a}
	}
	if list, ok := m.arrays[k]; ok {
		return varState{indexed: true, array: list}
	}
	if v, ok := m.vars[k]; ok {
		return varState{value: v, set: true, pending: m.pending[k]}
	}
	if v, ok := os.LookupEnv(k); ok {
		return varState{value: v, set: true, exported: true}
	}
	return varState{pending: m.pending[k]}
}

func (m *machine) restoreVar(k string, st varState) {
	m.unsetVar(k)
	if st.assoc != nil {
		m.assoc[k] = st.assoc
		return
	}
	if st.indexed {
		m.arrays[k] = st.array
		return
	}
	if st.pending {
		m.markPending(k)
	}
	if !st.set {
		return
	}
	if st.exported {
		_ = os.Setenv(k, st.value)
		return
	}
	m.setShell(k, st.value)
}

func (m *machine) setShell(k, v string) {
	if m.vars == nil {
		m.vars = map[string]string{}
	}
	m.vars[k] = v
}

func (m *machine) markPending(k string) {
	if m.pending == nil {
		m.pending = map[string]bool{}
	}
	m.pending[k] = true
}

// Assign keeps the existing export state of a name.
func (m *machine) setVar(k, v string) error {
	if k == "FPATH" {
		delete(m.arrays, "fpath")
	}
	delete(m.arrays, k)
	delete(m.assoc, k)
	if _, ok := os.LookupEnv(k); ok || m.pending[k] {
		delete(m.vars, k)
		delete(m.pending, k)
		return os.Setenv(k, v)
	}
	m.setShell(k, v)
	return nil
}

func (m *machine) exportVar(k string) error {
	if _, ok := m.arrays[k]; ok || m.assoc[k] != nil {
		return errors.New("cannot export array " + k)
	}
	if v, ok := m.vars[k]; ok {
		delete(m.vars, k)
		delete(m.pending, k)
		return os.Setenv(k, v)
	}
	if _, ok := os.LookupEnv(k); !ok {
		// zsh: an exported name without a value is set but empty and
		// stays out of the environment until it is assigned.
		m.setShell(k, "")
		m.markPending(k)
	}
	return nil
}

func (m *machine) unsetVar(k string) error {
	delete(m.arrays, k)
	delete(m.assoc, k)
	delete(m.vars, k)
	delete(m.pending, k)
	return os.Unsetenv(k)
}

type declItem struct {
	assoc       map[string]string
	indexed     bool
	list        []string
	name, value string
	naked       bool
}

// declare runs export, local, typeset and declare. In a function, local,
// typeset and declare create a dynamic local that hides any outer value,
// including an exported one, until the function returns.
func (m *machine) declare(variant string, export bool, items []declItem) error {
	// zsh GLOBAL_EXPORT: typeset -x in a function affects the global
	// unless the name is already local there; local -x stays local.
	scoped := m.frame != nil && (variant == "local" || (variant != "export" && !export))
	for _, it := range items {
		k := it.name
		if variant == "export" {
			if !it.naked {
				if err := m.assign(k, it.value, m.types[k]); err != nil {
					return err
				}
			}
			if err := m.exportVar(k); err != nil {
				return err
			}
			continue
		}
		_, isLocal := m.frameLocal(k)
		if it.assoc != nil {
			if scoped && !isLocal {
				m.saveLocal(k)
			} else if m.assoc[k] != nil && it.naked {
				continue
			}
			if err := m.setAssoc(k, it.assoc); err != nil {
				return err
			}
			continue
		}
		if it.indexed {
			if scoped && !isLocal {
				m.saveLocal(k)
			} else if _, exists := m.arrays[k]; exists && it.naked {
				continue
			}
			if err := m.setArray(k, it.list); err != nil {
				return err
			}
			continue
		}
		if v, set := m.lookupVar(k); it.naked && !export && set && (isLocal || !scoped) {
			// zsh lists a name already declared in this scope.
			fmt.Println(k + "=" + zshQuote(v))
			continue
		}
		if scoped && !isLocal {
			m.saveLocal(k)
			// The local hides the outer value and its export.
			if err := m.unsetVar(k); err != nil {
				return err
			}
			m.setShell(k, "")
		} else if it.naked {
			if _, set := m.lookupVar(k); !set {
				m.setShell(k, "")
			}
		}
		if !it.naked {
			if err := m.assign(k, it.value, m.types[k]); err != nil {
				return err
			}
		}
		if export {
			if err := m.exportVar(k); err != nil {
				return err
			}
		}
	}
	return nil
}

// declFlags accepts the scalar options supported natively.
func declFlags(variant string, flags []string) (bool, error) {
	export := false
	for _, f := range flags {
		if variant == "export" || len(f) < 2 || f[0] != '-' || strings.Trim(f[1:], "x") != "" {
			return false, errors.New("use " + variant + " [-x] NAME[=value]")
		}
		export = true
	}
	return export, nil
}

// Pass shell-only scalars to a native child shell.
func (m *machine) shellVarsEnv() []string {
	if len(m.assoc) == 0 && len(m.arrays) == 0 && len(m.vars) == 0 && len(m.pending) == 0 {
		return nil
	}
	b, err := json.Marshal(struct {
		Assoc   map[string]map[string]string `json:"assoc,omitempty"`
		Arrays  map[string][]string          `json:"arrays,omitempty"`
		Vars    map[string]string            `json:"vars,omitempty"`
		Pending []string                     `json:"pending,omitempty"`
	}{m.assoc, m.arrays, m.vars, sortedKeys(m.pending)})
	if err != nil {
		return nil
	}
	return []string{shellVarsKey + "=" + string(b)}
}

func (m *machine) loadShellVars() {
	raw, ok := os.LookupEnv(shellVarsKey)
	if !ok {
		return
	}
	_ = os.Unsetenv(shellVarsKey)
	var in struct {
		Assoc   map[string]map[string]string `json:"assoc,omitempty"`
		Arrays  map[string][]string          `json:"arrays,omitempty"`
		Vars    map[string]string            `json:"vars"`
		Pending []string                     `json:"pending"`
	}
	if json.Unmarshal([]byte(raw), &in) != nil {
		return
	}
	for k, a := range in.Assoc {
		if _, exported := os.LookupEnv(k); !exported && namePattern.MatchString(k) && a != nil && len(a) <= maxArraySize {
			_ = m.setAssoc(k, a)
		}
	}
	for k, list := range in.Arrays {
		if namePattern.MatchString(k) && len(list) <= maxArraySize {
			if _, exported := os.LookupEnv(k); !exported {
				_ = m.setArray(k, list)
			}
		}
	}
	for k, v := range in.Vars {
		if namePattern.MatchString(k) {
			if _, exported := os.LookupEnv(k); !exported {
				m.setShell(k, v)
			}
		}
	}
	for _, k := range in.Pending {
		if namePattern.MatchString(k) {
			m.markPending(k)
		}
	}
}

func sortedKeys(set map[string]bool) []string {
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (m *machine) frameLocal(k string) (savedLocal, bool) {
	if m.frame == nil {
		return savedLocal{}, false
	}
	v, ok := m.frame.locals[k]
	return v, ok
}

// zshQuote matches the quoting typeset uses when it lists a scalar.
func zshQuote(v string) string {
	if v != "" && strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_./:,+-@%=") == "" {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}
