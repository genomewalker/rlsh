package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Only expose features implemented by the native shell. A module name is
// always a table key. It is never a filename or a request to invoke Zsh.
var moduleFeatures = map[string][]string{
	"zsh/main":          nil,
	"zsh/param/private": {"b:private"},
	"zsh/watch":         {"b:log", "p:WATCH", "p:watch"},
	"zsh/sched":         {"b:sched", "p:zsh_scheduled_events"},
	"zsh/termcap":       {"b:echotc", "p:termcap"},
	"zsh/terminfo":      {"b:echoti", "p:terminfo"},
	"zsh/zle":           {"b:bindkey", "b:vared", "b:zle"},
	"zsh/zleparameter":  {"p:widgets", "p:keymaps"},
	"zsh/compctl":       {"b:compcall", "b:compctl"},
	"zsh/computil":      {"b:comptags", "b:comptry", "b:compfiles", "b:compquote", "b:comparguments", "b:compvalues", "b:compgroups", "b:compdescribe"},
	"zsh/complete":      {"b:compadd", "b:compset"},
	"zsh/rlimits":       {"b:limit", "b:ulimit", "b:unlimit"},
	"zsh/zutil":         {"b:zformat", "b:zparseopts", "b:zregexparse", "b:zstyle"},
	"zsh/parameter":     strings.Fields("p:aliases p:builtins p:commands p:dirstack p:dis_aliases p:dis_builtins p:dis_functions p:dis_functions_source p:dis_galiases p:dis_patchars p:dis_reswords p:dis_saliases p:funcfiletrace p:funcsourcetrace p:funcstack p:functions p:functions_source p:functrace p:galiases p:modules p:nameddirs p:options p:parameters p:patchars p:reswords p:saliases"),
}

var moduleDependency = map[string]string{
	"zsh/zleparameter": "zsh/zle",
	"zsh/compctl":      "zsh/complete",
	"zsh/computil":     "zsh/complete",
	"zsh/zutil":        "zsh/complete",
	"zsh/complete":     "zsh/zle",
}

var builtinModule = func() map[string]string {
	out := map[string]string{}
	for mod, features := range moduleFeatures {
		for _, feature := range features {
			if name, ok := strings.CutPrefix(feature, "b:"); ok {
				out[name] = mod
			}
		}
	}
	return out
}()

// A missing entry is unloaded. An empty set means loaded with no features.
// In particular an empty, non-nil registry survives unloading zsh/main.
type moduleState map[string]map[string]bool

func (m *machine) modules() moduleState {
	if m.loadedModules == nil {
		m.loadedModules = moduleState{"zsh/main": {}}
	}
	return m.loadedModules
}

func (s moduleState) load(mod string) map[string]bool {
	if s[mod] == nil {
		if dep := moduleDependency[mod]; dep != "" {
			s.load(dep)
		}
		s[mod] = map[string]bool{}
	}
	return s[mod]
}

// A never-loaded feature remains eligible for autoload. Explicit removal
// of an active feature suppresses autoload until re-enabled or unloaded.
func (s moduleState) removed(mod, feature string) bool {
	on, known := s[mod][feature]
	return known && !on
}

func (m *machine) removedBuiltin(name string) bool {
	mod := builtinModule[name]
	return mod != "" && m.loadedModules.removed(mod, "b:"+name)
}

func (m *machine) loadParameter(name string) {
	if name == "zsh_scheduled_events" {
		m.modules().load("zsh/sched")["p:"+name] = true
		return
	}
	m.modules().load("zsh/parameter")["p:"+name] = true
}

func (m *machine) moduleTable() map[string]string {
	table := map[string]string{}
	for mod := range moduleFeatures {
		if m.modules()[mod] != nil {
			table[mod] = "loaded"
		} else if mod != "zsh/main" {
			table[mod] = "autoloaded"
		}
	}
	return table
}

func (m *machine) unloadModule(mod string) error {
	s := m.modules()
	for user, dep := range moduleDependency {
		if dep == mod && s[user] != nil {
			return fmt.Errorf("module %s is in use by another module and cannot be unloaded", mod)
		}
	}
	for feature := range s[mod] {
		if name, ok := strings.CutPrefix(feature, "b:"); ok {
			delete(m.disabledBuiltins, name)
		}
	}
	if mod == "zsh/zle" {
		m.keys = nil
		m.widgets = nil
	}
	if mod == "zsh/watch" {
		if s[mod] != nil {
			for _, k := range []string{"WATCH", "watch"} {
				if m.watchParameter(k) {
					if err := m.checkWritable(k); err != nil {
						return err
					}
				}
			}
			for _, k := range []string{"WATCH", "watch"} {
				if m.watchParameter(k) {
					if err := m.unsetVar(k); err != nil {
						return err
					}
					delete(m.lazyParams, k)
				}
			}
		}
		m.watchState = loginWatch{}
	}
	if mod == "zsh/sched" {
		m.scheduled = nil
		delete(m.lazyParams, "zsh_scheduled_events")
	}
	if mod == "zsh/compctl" {
		m.compctls = nil
	}
	if mod == "zsh/zutil" {
		m.styles = nil
	}
	delete(s, mod)
	return nil
}

type moduleOptions struct {
	unload, exists, ignore, silent, list, features, all bool
}

func (m *machine) zmodload(args []string) int {
	var o moduleOptions
	fail := func(format string, a ...any) int {
		m.reportCommandError("zmodload", fmt.Errorf(format, a...))
		return 1
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		arg := args[0]
		args = args[1:]
		if arg == "--" || arg == "-" {
			break
		}
		for _, opt := range arg[1:] {
			switch opt {
			case 'u':
				o.unload = true
			case 'e':
				o.exists = true
			case 'i':
				o.ignore = true
			case 's':
				o.silent = true
			case 'L':
				o.list = true
			case 'F':
				o.features = true
			case 'l':
				o.all = true
			default:
				return fail("bad option: -%c", opt)
			}
		}
	}
	if o.features {
		if o.unload {
			return fail("-b, -c, -f, -p and -u cannot be combined with -F")
		}
		if len(args) == 0 {
			return fail("-F requires a module name")
		}
		return m.moduleFeatureCommand(o, args[0], args[1:])
	}
	if o.all {
		return fail("-l is only allowed with -F")
	}
	if o.exists && (o.list || o.unload || o.ignore) {
		return fail("-e cannot be combined with other options")
	}
	s := m.modules()
	if len(args) == 0 {
		if o.unload {
			return fail("what do you want to unload?")
		}
		for _, name := range slices.Sorted(maps.Keys(s)) {
			if o.list {
				fmt.Print("zmodload ")
			}
			fmt.Println(name)
		}
		return 0
	}
	status := 0
	for _, mod := range args {
		features, known := moduleFeatures[mod]
		switch {
		case o.exists:
			if s[mod] == nil {
				return 1
			}
		case o.unload:
			if !known {
				if !o.ignore {
					status = fail("no such module %s", mod)
				}
			} else if err := m.unloadModule(mod); err != nil {
				status = fail("%s", err)
			}
		case !known:
			status = 1
			if !o.silent {
				fail("unsupported native module: %s", mod)
			}
		default:
			if mod == "zsh/watch" {
				for _, k := range []string{"WATCH", "watch"} {
					if m.lazyParams[k] == paramRemoved && !m.varState(k).set && m.arrays[k] == nil && m.assoc[k] == nil {
						delete(m.lazyParams, k)
					}
				}
				m.activateWatch()
			}
			active := s.load(mod)
			for _, feature := range features {
				active[feature] = true
				if feature == "p:zsh_scheduled_events" {
					m.markLazyParameter("zsh_scheduled_events", paramLoaded)
				}
			}
		}
	}
	return status
}

// -Fe with an unprefixed feature tests availability. Only the signed
// variants require a particular enabled state. Queries never load a module.
func (m *machine) moduleFeatureCommand(o moduleOptions, mod string, args []string) int {
	fail := func(format string, a ...any) int {
		if !o.exists && !o.silent {
			m.reportCommandError("zmodload", fmt.Errorf(format, a...))
		}
		return 1
	}
	features := moduleFeatures[mod]
	active := m.modules()[mod]
	if (o.exists || o.list || o.all) && active == nil {
		return fail("module `%s' is not yet loaded", mod)
	}
	if features == nil {
		if !o.exists && !o.silent {
			cmd := ""
			if o.list || o.all {
				cmd = "zmodload"
			}
			m.reportCommandError(cmd, fmt.Errorf("module `%s' does not support features", mod))
		}
		return 1
	}
	selected := map[string]bool{}
	for _, arg := range args {
		name := arg
		if len(name) > 0 && (name[0] == '+' || name[0] == '-') {
			name = name[1:]
		}
		if !slices.Contains(features, name) {
			return fail("module %s has no such feature: %s", mod, arg)
		}
		on := !strings.HasPrefix(arg, "-")
		if o.exists && arg != name && active[name] != on {
			return 1
		}
		if o.list || o.all {
			selected[arg] = true
		} else {
			selected[name] = on
		}
	}
	if o.exists {
		return 0
	}
	if !o.list && !o.all {
		active = m.modules().load(mod)
		for feature, on := range selected {
			if on || active[feature] {
				active[feature] = on
				if on && feature == "p:zsh_scheduled_events" {
					m.markLazyParameter("zsh_scheduled_events", paramLoaded)
				}
				if !on && strings.HasPrefix(feature, "b:") {
					delete(m.disabledBuiltins, feature[2:])
				}
			}
		}
		return 0
	}
	if o.list {
		fmt.Print("zmodload -F ", mod)
	}
	// Zsh writes a separator after each printed feature, even the
	// last one if a trailing feature was skipped. The reference
	// zsh/parameter table ends with p:usergroups, not yet native.
	newline := false
	for i, name := range features {
		if _, ok := selected[name]; len(selected) > 0 && !ok {
			continue
		}
		label := name
		if o.all {
			if active[name] {
				label = "+" + name
			} else {
				label = "-" + name
			}
		} else if !active[name] {
			continue
		}
		if o.list {
			fmt.Print(" ", label)
			newline = i == len(features)-1 && mod != "zsh/parameter"
		} else {
			fmt.Println(label)
		}
	}
	if o.list {
		if newline {
			fmt.Println()
		} else {
			fmt.Print(" ")
		}
	}
	return 0
}
