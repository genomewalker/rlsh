package main

import (
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"regexp"
	"sort"
	"strings"
)

// The parser reads $+name, $=name, $~name and $^name as a standalone dollar followed by a literal
// or arithmetic operator. Only reinterpret dollar tokens the lexer saw,
// never dollar signs inside escapes, comments or single quotes. Restrict
// subscripts to names and simple variable references.
var shortArraySuffix = regexp.MustCompile(`^(\[([@*]|-?[0-9]+,-?[0-9]+)\])?(:[htreulaAqQ])*`)

var shortParameter = regexp.MustCompile(`^\$(\+|=|~|\^+)[a-zA-Z_][a-zA-Z_0-9]*(\[(` +
	simpleIndexPattern + `|\$[a-zA-Z_][a-zA-Z_0-9]*\[-?[0-9]+\]|[a-zA-Z_0-9./-]+)\])?`)

func braceShortParameters(src string, list []*syntax.Stmt) string {
	if !strings.Contains(src, "$+") && !strings.Contains(src, "$^") && !strings.Contains(src, "$=") && !strings.Contains(src, "$~") {
		return src
	}
	var offsets []int
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if redir, ok := n.(*syntax.Redirect); ok && redir.Hdoc != nil {
				return false
			}
			lit, ok := n.(*syntax.Lit)
			if ok && lit.Value == "$" {
				at := int(lit.Pos().Offset())
				if at < len(src) && shortParameter.MatchString(src[at:]) {
					offsets = append(offsets, at)
				}
			}
			return true
		})
	}
	if len(offsets) == 0 {
		return src
	}
	sort.Ints(offsets)
	var out strings.Builder
	pos := 0
	for _, at := range offsets {
		if at < pos {
			continue
		}
		match := shortParameter.FindString(src[at:])
		out.WriteString(src[pos:at])
		out.WriteString("${")
		// The arithmetic grammar would interpret an absolute path as division.
		// Only literal keys in the restricted alphabet can enter this branch.
		if prefix, key, ok := strings.Cut(match[1:], "["); ok && strings.Contains(key, "/") {
			out.WriteString(prefix + "['" + key[:len(key)-1] + "']")
		} else {
			out.WriteString(match[1:])
		}
		if match[1] != '+' {
			// Keep path modifiers inside the added braces. Short forms
			// leave any digits after :h and :t in the literal suffix.
			suffix := shortArraySuffix.FindString(src[at+len(match):])
			out.WriteString(suffix)
			pos = at + len(match) + len(suffix)
		} else {
			pos = at + len(match)
		}
		out.WriteByte('}')
	}
	out.WriteString(src[pos:])
	return out.String()
}

func (m *machine) functionSourceParameter(k string) bool {
	return (k == "functions_source" || k == "dis_functions_source") && !m.localParameter(k) && m.lazyParams[k] != paramRemoved
}

// An explicit module load restores an autoload placeholder removed by unset.
func (m *machine) widgetParameter(name string) bool {
	if name != "widgets" || m.localParameter(name) {
		return false
	}
	const mod = "zsh/zleparameter"
	if m.loadedModules[mod] != nil {
		return !m.loadedModules.removed(mod, "p:widgets")
	}
	return m.lazyParams[name] != paramRemoved
}

func (e wordEnv) specialMap(name string) (map[string]string, bool) {
	m := e.machine
	if m == nil {
		return nil, false
	}
	switch name {
	case "widgets":
		const mod = "zsh/zleparameter"
		if !m.widgetParameter(name) {
			return nil, false
		}
		m.modules().load(mod)["p:widgets"] = true
		return m.widgets.parameters(), true
	case "userdirs", "usergroups", "jobdirs", "jobstates", "jobtexts":
		if !m.readonlyModuleParameter(name) {
			return nil, false
		}
		m.loadParameter(name)
		if jobParameterName(name) {
			if e.isolateJobs {
				return map[string]string{}, true
			}
			return m.jobValues(name, "", false), true
		}
		if name == "userdirs" {
			// The system Zsh on macOS leaves this table empty, including after
			// tilde expansion. Explicit hash -d entries belong to nameddirs.
			return map[string]string{}, true
		}
		table, keys := membership()
		m.groupOrder = keys
		return table, true
	case "history":
		if m.localParameter(name) {
			return nil, false
		}
		return m.historyMap(), true
	case "termcap", "terminfo":
		mod := "zsh/" + name
		if m.localParameter(name) || m.loadedModules.removed(mod, "p:"+name) {
			return nil, false
		}
		m.modules().load(mod)["p:"+name] = true
		t := m.terminalCapabilities()
		if name == "termcap" {
			return t.legacy, true
		}
		return t.info, true
	case "galiases", "saliases", "aliases", "dis_aliases", "dis_galiases", "dis_saliases", "builtins", "dis_builtins", "commands", "functions", "dis_functions", "functions_source", "dis_functions_source", "parameters", "modules":
	default:
		return nil, false
	}
	m.loadParameter(name)
	table := map[string]string{}
	switch name {
	case "modules":
		if m.localParameter(name) {
			return nil, false
		}
		return m.moduleTable(), true
	case "galiases", "saliases", "aliases", "dis_aliases", "dis_galiases", "dis_saliases":
		if !m.aliasParameter(name) || m.lazyParams[name] == paramDetached {
			return nil, false
		}
		m.markLazyParameter(name, paramLoaded)
		return m.aliasEntries(name), true
	case "builtins", "dis_builtins":
		for _, k := range m.builtinNames(name == "dis_builtins") {
			table[k] = "defined"
			if mod := builtinModule[k]; mod != "" && !m.loadedModules[mod]["b:"+k] {
				table[k] = "undefined"
			}
		}
	case "functions_source", "dis_functions_source":
		if !m.functionSourceParameter(name) {
			return nil, false
		}
		m.markLazyParameter(name, paramLoaded)
		for _, k := range m.visibleFunctions(name == "dis_functions" || name == "dis_functions_source") {
			if spec, lazy := m.lazy[k]; lazy && m.procedures[k] == nil {
				// An unresolved autoload is listed with an empty source.
				table[k] = ""
				if spec.dir != "" {
					table[k] = spec.dir + "/" + k
				}
			} else if file := m.functionFiles[k].File; file != "" {
				table[k] = file
			} else {
				table[k] = "zsh"
			}
		}
	case "functions", "dis_functions":
		if m.lazyParams[name] == paramRemoved || m.localParameter(name) {
			return nil, false
		}
		for _, k := range m.visibleFunctions(name == "dis_functions" || name == "dis_functions_source") {
			table[k], _ = m.functionBody(k)
		}
	case "parameters":
		if m.localParameter(name) {
			return nil, false
		}
		// Like commands, materialize only the requested keys below.
	case "commands":
		// Indexed writes use this map as their base, without enumerating PATH.
		for k := range m.hashes().Explicit {
			table[k] = m.cmdHash.Entries[k]
		}
	default:
		return nil, false
	}
	return table, true
}

// Use the same absolute PATH policy as dispatch. Treat keys as data.
func (e wordEnv) externalCommands(key string, single bool) map[string]string {
	h := e.machine.hashes()
	if _, ok := h.Entries[key]; !single || !ok {
		h.fill()
	}
	if !single {
		return h.Entries
	}
	out := map[string]string{}
	if path, ok := h.Entries[key]; ok {
		out[key] = path
	}
	return out
}

func (e wordEnv) lookupTable(name, idx string, single bool) (map[string]string, bool) {
	if _, overridden := e.assoc[name]; overridden || e.machine == nil || e.machine.loadedModules.removed("zsh/parameter", "p:"+name) {
		return nil, false
	}
	if jobParameterName(name) {
		if !e.machine.readonlyModuleParameter(name) {
			return nil, false
		}
		if e.isolateJobs {
			return map[string]string{}, true
		}
		return e.machine.jobValues(name, idx, single), true
	}
	e.machine.loadParameter(name)
	if name == "parameters" {
		return e.parameterTable(idx, single), true
	}
	return e.externalCommands(idx, single), true
}

func presenceNumber(cfg *expand.Config, p *syntax.ParamExp) (int, error) {
	values, _, _, err := arrayParam(cfg, p, nil, false, false, nil)
	if err != nil {
		return 0, err
	}
	if len(values) == 1 && values[0] == "1" {
		return 1, nil
	}
	return 0, nil
}
