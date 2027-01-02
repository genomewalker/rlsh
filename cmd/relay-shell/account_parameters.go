package main

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
)

func readonlyModuleTable(k string) bool {
	return k == "usergroups" || k == "userdirs" || jobParameterName(k)
}

func (m *machine) readonlyModuleParameter(k string) bool {
	if !readonlyModuleTable(k) || m.localParameter(k) {
		return false
	}
	return m.parameterEnabled(k)
}

func (m *machine) parameterEnabled(k string) bool {
	if active, known := m.loadedModules["zsh/parameter"]["p:"+k]; known {
		return active
	}
	return m.lazyParams[k] != paramRemoved
}

func (m *machine) readonlyTable(k string) bool {
	return m.functionSourceParameter(k) || m.readonlyModuleParameter(k)
}

func (m *machine) tablePlaceholder(k string) bool {
	return m.readonlyTable(k) && m.lazyParams[k] == paramUnloaded &&
		(!readonlyModuleTable(k) || !m.loadedModules["zsh/parameter"]["p:"+k])
}

// Read process membership, independent of login name and shell variables.
// Zsh enumerates the primary group first, then supplementary groups in
// getgroups order. Don't run id or parse locale-dependent command output.
func membership() (map[string]string, []string) {
	groups, _ := os.Getgroups()
	table := make(map[string]string)
	var keys []string
	for _, gid := range append([]int{os.Getgid()}, groups...) {
		id := strconv.Itoa(gid)
		group, err := user.LookupGroupId(id)
		if err != nil {
			continue
		}
		if _, ok := table[group.Name]; !ok {
			keys = append(keys, group.Name)
			table[group.Name] = id
		}
	}
	return table, keys
}

func (m *machine) declareReadonlyModuleTable(variant, k string, opts declOptions, it declItem) error {
	placeholder := m.tablePlaceholder(k)
	changeType := opts.integer || opts.floatMode != 0 || it.indexed
	if it.naked && placeholder && (changeType || it.assoc != nil) {
		return declarationError{variant, k + ": can't change type of autoloaded parameter"}
	}
	if !placeholder && (changeType || opts.readonly < 0) {
		return declarationError{variant, k + ": can't change type of a special parameter"}
	}
	if !it.naked {
		return readonlyError(k)
	}
	if opts.clearExport {
		return os.Unsetenv(k)
	}
	if opts.export || variant == "export" {
		env := wordEnv{machine: m}
		table, _ := env.specialMap(k)
		return os.Setenv(k, strings.Join(paramFlags{}.entries(env, k, table), " "))
	}
	if opts == (declOptions{}) {
		if placeholder {
			fmt.Println(k)
		} else {
			table, _ := (wordEnv{machine: m}).specialMap(k)
			_, value := m.declarationParts(k, varState{assoc: table})
			fmt.Println(k + "=" + value)
		}
	}
	return nil
}
