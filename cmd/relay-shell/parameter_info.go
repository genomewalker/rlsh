package main

import (
	"errors"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Resolve only a parameter name. In particular, never parse a value as
// shell source, a subscript expression or a second set of expansion flags.
func indirectName(cfg *expand.Config, p *syntax.ParamExp, name string, v expand.Variable, inner bool) (string, *syntax.ParamExp, error) {
	if p.Index != nil && !inner {
		// For ${(P)names[2]}, select the reference first. A subscript
		// outside a nested reference instead belongs to its target.
		source := &syntax.ParamExp{Param: &syntax.Lit{Value: name}, Index: p.Index}
		var result nestedResult
		values, _, ok, err := arrayParam(cfg, source, nil, false, false, &result)
		if err != nil {
			return "", nil, err
		}
		if !ok || len(values) > 1 {
			return "", nil, errors.New("expected a single indirect name")
		}
		v = expand.Variable{}
		if len(values) == 1 {
			v = shellString(values[0])
		}
		copy := *p
		copy.Index = nil
		p = &copy
	}
	target := v.Str
	switch v.Kind {
	case expand.Indexed:
		target = ""
		if len(v.List) > 0 {
			target = v.List[0]
		}
	case expand.Associative:
		return "", nil, errors.New("select an entry for indirect lookup")
	}
	if target != "" && !namePattern.MatchString(target) && !positionalName(target) {
		return "", nil, errors.New("expected a simple indirect parameter name")
	}
	return target, p, nil
}

func (e wordEnv) parameterType(name string, v expand.Variable) string {
	m := e.machine
	kind := "scalar"
	special, readonly, hidden := false, false, false
	switch v.Kind {
	case expand.Indexed:
		kind = "array"
	case expand.Associative:
		kind = "association"
	}
	switch name {
	case "galiases", "saliases", "aliases", "dis_aliases", "dis_galiases", "dis_saliases", "commands", "functions", "dis_functions", "functions_source", "dis_functions_source", "options", "builtins", "dis_builtins", "history", "widgets", "termcap", "terminfo", "modules", "parameters":
		if v.Kind == expand.Associative && e.assoc[name] == nil {
			special, hidden, readonly = true, true, name == "builtins" || name == "dis_builtins" || name == "history" || name == "widgets" || name == "termcap" || name == "terminfo" || name == "modules" || name == "parameters" || name == "functions_source" || name == "dis_functions_source"
		}
	case "dirstack", "nameddirs":
		special, hidden = true, true
	case "reswords", "dis_reswords", "funcstack", "funcfiletrace", "funcsourcetrace", "functrace":
		if e.machine != nil && e.machine.dynamicArrayParameter(name) {
			special, hidden, readonly = true, true, true
		}
	case "-":
		special, readonly = true, true
	case "HOME", "TERM", "IFS", "0", "pipestatus":
		special = true
	case "HISTCMD", "LINENO", "COLUMNS", "LINES":
		kind, special, readonly = "integer", true, true
	case "OPTARG":
		special = true
	case "HISTSIZE", "SAVEHIST", "SHLVL", "OPTIND":
		kind, special = "integer", true
	case "status", "?", "#", "$", "!", subshellLevel:
		kind, special, readonly = "integer", true, true
	case "argv":
		kind, special = "array", true
	case "@", "*":
		kind, special, readonly = "array", true, true
	default:
		if positionalName(name) {
			kind, special = "array", true
		}
	}
	if m != nil && (m.types[name] == "int" || isIntegerKind(m.types[name])) {
		kind = "integer"
	} else if m != nil && isFloatKind(m.types[name]) {
		kind = "float"
	}
	if !v.IsSet() && !(m != nil && m.pending[name] && name != "HOME" && name != "SHLVL" && name != "OPTIND" && name != "OPTARG") {
		switch name {
		case "argv", "status", "IFS":
		default:
			if !positionalName(name) {
				return ""
			}
		}
	}
	var out strings.Builder
	out.WriteString(kind)
	if m != nil && m.localParameter(name) {
		out.WriteString("-local")
	}
	if m != nil {
		out.WriteString(m.justifications[name].description())
		switch m.caseFlags[name] {
		case "l":
			out.WriteString("-lower")
		case "u":
			out.WriteString("-upper")
		}
	}
	if m != nil && m.readonly[name] {
		readonly = true
	}
	if readonly {
		out.WriteString("-readonly")
	}
	if pathPeer(name) != "" {
		special = true
		out.WriteString("-tied")
	} else if m != nil && m.tiedPeer(name) != "" {
		out.WriteString("-tied")
	}
	if m != nil && (kind == "scalar" || kind == "float" || kind == "integer" || m.pending[name]) {
		if st := m.varState(name); st.exported || st.pending || (name == contextScalar || name == subshellLevel) && (contextExported(name) || m.contextLocals[name]) {
			out.WriteString("-export")
		}
	}
	if m != nil && m.unique[name] {
		out.WriteString("-unique")
	}
	if hidden {
		out.WriteString("-hide-hideval")
	} else if m != nil && m.hideValue[name] {
		out.WriteString("-hideval")
	}
	if special {
		out.WriteString("-special")
	}
	return out.String()
}

func (m *machine) localParameter(name string) bool {
	if m.inheritedLocals[name] {
		return true
	}
	if _, ok := m.contextLocals[name]; ok {
		return true
	}
	for f := m.frame; f != nil; f = f.parent {
		if local, ok := f.locals[name]; ok && !local.peerOnly {
			return true
		}
	}
	return false
}

// Only expose type descriptors. A key is data, never another expansion or
// arithmetic expression. The special maps themselves need no contents here.
func (e wordEnv) parameterTable(key string, single bool) map[string]string {
	table := make(map[string]string)
	add := func(k string) {
		if k == shellVarsKey || k == "" || startsWithDigit(k) && k != "0" {
			return
		}
		var v expand.Variable
		switch k {
		case "galiases", "saliases", "aliases", "dis_aliases", "dis_galiases", "dis_saliases":
			if !single && e.machine.aliasParameter(k) && e.machine.lazyParams[k] != paramDetached {
				v = expand.Variable{Set: true, Kind: expand.Associative}
			} else {
				v = e.rawVariable(k)
			}

			if !v.IsSet() {
				return
			}
		case "reswords", "dis_reswords", "funcstack", "funcfiletrace", "funcsourcetrace", "functrace":
			if !single && e.machine.dynamicArrayParameter(k) {
				v = expand.Variable{Set: true, Kind: expand.Indexed}
			} else {
				v = e.rawVariable(k)
			}
		case "functions_source", "dis_functions_source":
			if !single && e.machine.functionSourceParameter(k) {
				v = expand.Variable{Set: true, Kind: expand.Associative}
			} else {
				v = e.rawVariable(k)
			}
		case "functions", "dis_functions":
			v = e.rawVariable(k)
			if !v.IsSet() {
				return
			}
		case "history", "widgets", "termcap", "terminfo":
			if single || k == "widgets" && !e.machine.widgetParameter(k) {
				v = e.rawVariable(k)
			} else {
				v = expand.Variable{Set: true, Kind: expand.Associative}
			}
		case "builtins", "dis_builtins", "commands", "options", "modules", "parameters":
			v = expand.Variable{Set: true, Kind: expand.Associative}
		case "0", "-", "?", "!", "#", "$", "*", "@":
			v = e.rawVariable(k)
		default:
			if !namePattern.MatchString(k) {
				return
			}
			v = e.rawVariable(k)
		}
		if t := e.parameterType(k, v); t != "" {
			table[k] = t
		}
	}
	if single {
		add(key)
		return table
	}
	for _, k := range e.machine.declarationNames() {
		add(k)
	}
	for _, pair := range e.assigned {
		k, _, _ := strings.Cut(pair, "=")
		add(k)
	}
	for _, k := range strings.Fields("0 - ? ! # $ * @ IFS argv status pipestatus reswords dis_reswords funcstack funcfiletrace funcsourcetrace functrace aliases galiases saliases dis_aliases dis_galiases dis_saliases builtins dis_builtins commands functions functions_source options widgets termcap terminfo history HISTCMD HISTSIZE SAVEHIST modules parameters COLUMNS LINES LINENO OPTIND OPTARG") {
		add(k)
	}
	return table
}
