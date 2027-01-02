package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/expand"
)

func (m *machine) unsetCommand(cfg *expand.Config, args []string) int {
	fail := func(format string, a ...any) int { m.reportCommandError("unset", fmt.Errorf(format, a...)); return 1 }
	functions, pattern := false, false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		arg := args[0]
		args = args[1:]
		if arg == "-" || arg == "--" {
			break
		}
		for _, opt := range arg[1:] {
			switch opt {
			case 'm':
				pattern = true
			case 'f':
				functions = true
			case 'v':
			default:
				return fail("bad option: -%c", opt)
			}
		}
	}
	if len(args) == 0 {
		return fail("not enough arguments")
	}
	rc := 0
	if pattern {
		var all []string
		if functions {
			all = m.allFunctionNames()
		} else {
			all = append(m.declarationNames(), "functions")
		}
		var names []string
		seen := map[string]bool{}
		for _, pat := range args {
			matcher, err := m.options().compilePattern(pat)
			if err != nil {
				rc = fail("bad pattern : %s", pat)
				continue
			}
			for _, name := range all {
				if !seen[name] && matcher.matches(name) {
					names = append(names, name)
					seen[name] = true
				}
			}
		}
		if len(names) == 0 {
			return 1
		}
		args = names
	}
	for _, arg := range args {
		if functions {
			_, lazy := m.lazy[arg]
			_, native := m.functions[arg]
			if !lazy && !native && m.procedures[arg] == nil {
				rc = fail("no such hash table element: %s", arg)
				continue
			}
			m.removeFunction(arg)
			continue
		}
		name, sub, indexed := strings.Cut(arg, "[")
		if !namePattern.MatchString(name) || indexed && !strings.HasSuffix(sub, "]") {
			if arg != "" && strings.Trim(arg, "0123456789") == "" {
				continue
			}
			m.interrupted = true
			return fail("%s: invalid parameter name", arg)
		}
		// Zsh allows removing individual association keys even when
		// replacing or unsetting the entire association is forbidden.
		lazyArray := m.dynamicArrayParameter(name) && (name != "historywords" || !m.loadedModules["zsh/parameter"]["p:"+name])
		lazyWidget := m.widgetParameter(name) && m.loadedModules["zsh/zleparameter"] == nil
		if m.tablePlaceholder(name) || (lazyArray || lazyWidget) && m.lazyParams[name] == paramUnloaded {
			if indexed {
				m.reportCommandError("", invalidScalarIndex(name))
				rc = 1
			} else {
				m.markLazyParameter(name, paramRemoved)
			}
			continue
		}
		if processInteger(name) || (name == "modules" || name == "parameters" || name == "history" || name == "HISTCMD" || m.widgetParameter(name) || name == "termcap" || name == "terminfo") && !m.localParameter(name) || m.readonlyTable(name) || m.dynamicArrayParameter(name) {
			if indexed {
				m.reportCommandError("", readonlyError(strings.TrimSuffix(sub, "]")))
				m.interrupted = true
				return rc
			}
			m.reportCommandError("", readonlyError(name))
			m.interrupted = true
			return 1
		}
		if !indexed && m.privateWithoutOuter(name) {
			continue
		}
		err := m.checkWritable(name)
		if err == nil && !indexed {
			err = m.checkWritable(m.visiblePeer(name))
			if err == nil {
				err = m.unsetHiddenPeer(name)
			}
		}
		if err != nil && !(indexed && m.assoc[name] != nil) {
			m.reportCommandError("", err)
			if !indexed {
				m.interrupted = true
				if pattern || !m.readonly[name] {
					return rc
				}
			}
			return 1
		}
		if indexed {
			if err := m.unsetElement(cfg, name, sub[:len(sub)-1]); err != nil {
				m.reportCommandError("", err)
				rc = 1
			}
			continue
		}
		if m.watchParameter(name) {
			if err := m.unsetWatch(name); err != nil {
				rc = fail("%v", err)
				continue
			}
		}
		if name == "argv" {
			m.args = nil
			continue
		}
		if m.aliasParameter(name) {
			if m.lazyParams[name] == paramUnloaded {
				m.markLazyParameter(name, paramRemoved)
			} else {
				m.markLazyParameter(name, paramDetached)
			}
			continue
		}
		// Removing the parameter does not remove the directory hash.
		if name == "nameddirs" && m.assoc[name] != nil {
			m.detachedDirs = m.assoc[name]
		}
		// Removing the parameter leaves the underlying functions intact.
		if (name == "functions" || name == "dis_functions") && m.lazyParams[name] != paramRemoved && !m.localParameter(name) {
			m.markLazyParameter(name, paramRemoved)
			continue
		}
		for _, k := range []string{name, m.visiblePeer(name)} {
			if k == "" {
				continue
			}
			delete(m.ties, k)
			// Unset special parameters retain their type and export
			// attributes. getopts also keeps its private cursor.
			keepExport := false
			if dimension(k) && !m.attributes[k].Plain {
				if raw, ok := m.lookupVar(k); ok {
					attr := m.attributes[k]
					attr.LastDimension, _ = integerNumber(raw)
					m.setAttributes(k, attr)
				}
			} else if m.attributes[k].Plain {
				// An unset local still shadows its outer special parameter.
				m.setAttributes(k, parameterAttributes{Plain: true})
			} else if !specialInteger(k) && !localeParameter(k) {
				delete(m.attributes, k)
			}
			if k == "FUNCNEST" {
				if raw, ok := m.lookupVar(k); ok {
					m.hiddenFuncNest, _ = integerNumber(raw)
				}
			}
			if k == "OPTIND" {
				if raw, ok := m.lookupVar(k); ok {
					m.optPosition, m.optOffset = m.optionCursor(raw)
				}
			}
			if (specialString(k) || tiedScalars[k] != "") && !m.attributes[k].Plain || k == "SECONDS" || k == "HOME" || k == "SHLVL" || k == "OPTIND" || specialInteger(k) || k == "OPTARG" {
				state := m.varState(k)
				keepExport = state.exported || state.pending
			} else {
				delete(m.types, k)
			}
			delete(m.hideValue, k)
			delete(m.unique, k)
			delete(m.justifications, k)
			delete(m.caseFlags, k)
			reset := ""
			if k == "HISTCHARS" || k == "histchars" {
				reset = defaultHistChars
			}
			if err := m.shareScalar(k, reset); err != nil {
				rc = fail("%v", err)
			}
			_ = m.replacePrivateOuter(k, true)
			if err := m.unsetVar(k); err != nil {
				rc = fail("%v", err)
			} else if keepExport {
				m.markPending(k)
			}
		}
	}
	return rc
}

// Unsetting a slice assigns a single empty value. For a scalar this
// deletes characters. For an indexed array it leaves one empty slot.
func (m *machine) unsetElement(cfg *expand.Config, name, sub string) error {
	if table := m.assoc[name]; table != nil {
		delete(table, sub)
		if o, ok := m.assocOrders[name]; ok {
			if i := slices.Index(o.Keys, sub); i >= 0 {
				o.Keys = slices.Delete(o.Keys, i, i+1)
				m.assocOrders[name] = o
			}
		}
		return nil
	}
	if m.optionParameter(name) {
		if m.loadedModules["zsh/parameter"] == nil {
			return invalidScalarIndex(name)
		}
		if _, ok := (wordEnv{machine: m, opts: m.options()}).optionSubscript(sub); !ok {
			return nil
		}
		return m.writeOption(sub, "off")
	}
	if m.aliasParameter(name) {
		return m.unsetAliasEntry(name, sub)
	}
	if name == "commands" {
		m.hashes().forget(sub)
		return nil
	}
	list, indexed := m.arrays[name]
	if name == "argv" {
		list, indexed = m.args, true
	}
	if scalar := pathScalar(name); scalar != "" && !indexed {
		if s, ok := m.lookupVar(scalar); ok {
			list = strings.Split(s, ":")
			indexed = true
		}
	}
	var chars []rune
	size := len(list)
	if !indexed {
		s, ok := m.lookupVar(name)
		if name == "functions" || name == "dis_functions" {
			return fmt.Errorf("%s: assignment to invalid subscript range", name)
		}
		if !ok {
			return nil
		}
		chars = []rune(s)
		size = len(chars)
	}
	lo, hi := 0, size
	if sub != "@" && sub != "*" {
		if sub == "" {
			return fmt.Errorf("invalid subscript")
		}
		idx, err := shortIndexText(cfg, sub)
		if err != nil {
			return err
		}
		first, last, pair := strings.Cut(idx, ",")
		if !pair {
			last = first
		}
		a, e1 := strconv.Atoi(first)
		b, e2 := strconv.Atoi(last)
		if e1 != nil || e2 != nil || a == 0 && b == 0 {
			return fmt.Errorf("%s: assignment to invalid subscript range", name)
		}
		if a < 0 {
			lo = size + a
		} else if a > 0 {
			lo = a - 1
		}
		hi = b
		if hi < 0 {
			hi += size + 1
		}
		// Zsh checks the original array start before resolving a
		// negative offset. Only -1 reaches the array setter.
		if indexed && a < -1 {
			return nil
		}
		if indexed && a == -1 && size == 0 {
			return m.setArray(name, []string{""})
		}
		if lo < 0 || lo >= size {
			return nil
		}
		hi = min(size, max(0, hi))
	} else if size == 0 {
		return nil
	}
	if !indexed {
		return m.setVar(name, string(chars[:lo])+string(chars[hi:]))
	}
	hi = max(lo, hi)
	if size-(hi-lo) >= maxArraySize {
		return fmt.Errorf("invalid or oversized array index")
	}
	out := make([]string, 0, size-(hi-lo)+1)
	out = append(out, list[:lo]...)
	out = append(out, "")
	out = append(out, list[hi:]...)
	return m.setArray(name, out)
}
