package main

import (
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Zsh consumes the first parameter name and at most one adjacent index.
// Remaining text is not part of the name, even for a quoted reference.
var indirectPrefix = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z_0-9]*|[0-9]+|[@*#$?!-])`)

func indirectName(cfg *expand.Config, p *syntax.ParamExp, name string, v expand.Variable, inner bool, flags paramFlags) (string, *syntax.ParamExp, error) {
	if !v.IsSet() && !inner && cfg.NoUnset && p.Exp == nil && !flags.has("+") {
		return "", nil, declarationError{"", name + ": parameter not set"}
	}
	ref := *p
	if p.Index != nil && !inner {
		// In ${(P)names[2]}, select the reference before its target.
		source := &syntax.ParamExp{Param: &syntax.Lit{Value: name}, Index: p.Index}
		var result nestedResult
		var err error
		v, err = expandNestedParam(cfg, source, false, &result)
		if err != nil {
			return "", nil, err
		}
		ref.Index = nil
	}
	target := v.Str
	var names []string
	switch v.Kind {
	case expand.Indexed:
		names = v.List
	case expand.Associative:
		names = paramFlags{}.entries(cfg.Env, name, v.Map)
	}
	if len(names) > 0 {
		target = names[0]
	}
	if strings.IndexByte(target, 0) >= 0 {
		return "", nil, declarationError{"", "invalid indirect name"}
	}
	ref.Param = &syntax.Lit{Value: target}
	return indirectPrefix.FindString(target), &ref, nil
}

// An indirect index comes from data. Never evaluate commands, assignments
// or counter updates in it. Build literal keys and search words directly.
// Numeric selectors use the bounded read-only arithmetic evaluator.
func indirectSubscript(raw string, assoc bool) (syntax.ArithmExpr, error) {
	bad := declarationError{"", "invalid subscript"}
	sub, _, ok := strings.Cut(raw[1:], "]")
	if !ok || sub == "" || len(sub) > 4096 || strings.ContainsAny(sub, "`[") || strings.Contains(sub, "$(") {
		return nil, bad
	}
	word := func(s string) *syntax.Word { return &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: s}}} }
	if sub == "@" || sub == "*" {
		return word(sub), nil
	}
	if strings.Contains(sub, "++") || strings.Contains(sub, "--") {
		return nil, bad
	}
	if span, _ := searchSpan("[" + sub + "]"); span == sub {
		return word(sub), nil
	}
	if assoc {
		// Resolve variables once in the literal-key path. Their values
		// must never become search flags or another substitution.
		return word("(e)" + sub), nil
	}
	if strings.Trim(sub, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ_${}.+-*/%&|^~<>,() \t") != "" {
		return nil, bad
	}
	expr, err := syntax.NewParser().Arithmetic(strings.NewReader(sub))
	if err != nil || expr == nil || int(expr.End().Offset()) != len(strings.TrimRight(sub, " \t")) {
		return nil, bad
	}
	return expr, nil
}

func (e wordEnv) parameterType(name string, v expand.Variable) string {
	m := e.machine
	kind := "scalar"
	special, readonly, hidden := specialString(name), false, false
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
	case "userdirs", "usergroups", "jobdirs", "jobstates", "jobtexts":
		if m != nil && m.readonlyModuleParameter(name) {
			special, hidden, readonly = true, true, true
		}
	case "dirstack", "nameddirs":
		special, hidden = true, true
	case "keymaps", "zsh_scheduled_events", "patchars", "dis_patchars", "reswords", "dis_reswords", "historywords", "funcstack", "funcfiletrace", "funcsourcetrace", "functrace":
		if e.machine != nil && e.machine.dynamicArrayParameter(name) {
			special, hidden, readonly = true, true, true
		}
	case "-":
		special, readonly = true, true
	case "HOME", "TERM", "IFS", "0", "pipestatus":
		special = true
	case "HISTCMD", "LINENO":
		kind, special, readonly = "integer", true, true
	case "OPTARG":
		special = true
	case "TRY_BLOCK_ERROR", "TRY_BLOCK_INTERRUPT", "SECONDS", "HISTSIZE", "SAVEHIST", "SHLVL", "OPTIND", "FUNCNEST", "RANDOM", "COLUMNS", "LINES", "UID", "GID", "EUID", "EGID":
		kind, special = "integer", true
	case "ARGC", "PPID", "TTYIDLE", "status", "?", "#", "$", "!", subshellLevel:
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
	if m != nil && m.attributes[name].Plain && dimension(name) {
		kind, special = "scalar", false
	} else if m != nil && m.attributes[name].Plain {
		special = false
	}
	if m != nil && (m.types[name] == "int" || isIntegerKind(m.types[name])) {
		kind = "integer"
	} else if m != nil && isFloatKind(m.types[name]) {
		kind = "float"
	}
	if !v.IsSet() && !(m != nil && m.pending[name] && tiedScalars[name] == "" && !specialString(name) && name != "HOME" && name != "SHLVL" && !specialInteger(name) && name != "OPTIND" && name != "OPTARG" && name != "SECONDS") {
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
	if m != nil && m.watchParameter(name) {
		special = true
	} else if pathPeer(name) != "" {
		special = true
		out.WriteString("-tied")
	} else if m != nil && m.tiedPeer(name) != "" {
		out.WriteString("-tied")
	}
	if m != nil && (kind == "scalar" || kind == "float" || kind == "integer" || m.readonlyModuleParameter(name) || m.pending[name]) {
		if st := m.varState(name); st.exported || st.pending || (name == contextScalar || name == subshellLevel || name == "TTYIDLE") && (contextExported(name) || m.contextLocals[name]) {
			out.WriteString("-export")
		}
	}
	if m != nil && m.unique[name] {
		out.WriteString("-unique")
	}
	if m != nil && m.privateParameter(name) {
		out.WriteString("-hide")
		special = true
	} else if m != nil && m.attributes[name].Hide {
		out.WriteString("-hide")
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
	if m.inheritedLocals[name] && (m.frame == nil || m.inheritedPrivate == nil || !m.inheritedPrivate.private[name]) {
		return true
	}
	if _, ok := m.contextLocals[name]; ok {
		return true
	}
	for f := m.frame; f != nil; f = f.parent {
		if local, ok := f.locals[name]; ok && !local.peerOnly && (f == m.frame || !f.private[name]) {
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
		// An autoload placeholder appears in a scan without loading
		// its module. An explicit subscript still requests the value.
		if !single && !e.machine.localParameter(k) {
			if watchName(k) && e.machine.lazyParams[k] == paramUnloaded ||
				k == "keymaps" && e.machine.dynamicArrayParameter(k) && e.machine.lazyParams[k] == paramUnloaded {
				table[k] = "undefined"
				return
			}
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
		case "keymaps", "zsh_scheduled_events", "patchars", "dis_patchars", "reswords", "dis_reswords", "historywords", "funcstack", "funcfiletrace", "funcsourcetrace", "functrace":
			if !single && e.machine.dynamicArrayParameter(k) {
				v = expand.Variable{Set: true, Kind: expand.Indexed}
			} else {
				v = e.rawVariable(k)
			}
		case "functions_source", "dis_functions_source", "usergroups", "userdirs", "jobdirs", "jobstates", "jobtexts":
			if !single && e.machine.readonlyTable(k) {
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
	for _, k := range strings.Fields("0 - ? ! # $ * @ IFS argv ARGC PPID status pipestatus TRY_BLOCK_ERROR TRY_BLOCK_INTERRUPT WATCH watch keymaps zsh_scheduled_events patchars dis_patchars reswords dis_reswords funcstack funcfiletrace funcsourcetrace functrace aliases galiases saliases dis_aliases dis_galiases dis_saliases builtins dis_builtins commands functions dis_functions functions_source dis_functions_source usergroups userdirs jobdirs jobstates jobtexts options widgets termcap terminfo history historywords HISTCMD HISTSIZE SAVEHIST modules parameters COLUMNS LINES LINENO OPTIND OPTARG") {
		add(k)
	}
	return table
}
