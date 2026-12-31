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
	case "aliases", "commands", "functions", "options", "builtins":
		if v.Kind == expand.Associative && e.assoc[name] == nil {
			special, hidden, readonly = true, true, name == "builtins"
		}
	case "dirstack":
		special, hidden = true, true
	case "funcstack":
		special, hidden, readonly = true, true, true
	case "-":
		special, readonly = true, true
	case "HOME", "TERM", "IFS", "0", "pipestatus":
		special = true
	case "SHLVL":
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
	}
	if !v.IsSet() && !(m != nil && m.pending[name]) {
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
	if m != nil {
		if _, local := m.contextLocals[name]; local {
			out.WriteString("-local")
		} else {
			for f := m.frame; f != nil; f = f.parent {
				if local, ok := f.locals[name]; ok && !local.peerOnly {
					out.WriteString("-local")
					break
				}
			}
		}
	}
	if m != nil {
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
	if m != nil && (kind == "scalar" || kind == "integer" || m.pending[name]) {
		if st := m.varState(name); st.exported || st.pending || (name == contextScalar || name == subshellLevel) && (contextExported(name) || m.contextLocals[name]) {
			out.WriteString("-export")
		}
	}
	if m != nil && m.unique[name] {
		out.WriteString("-unique")
	}
	if hidden {
		out.WriteString("-hide-hideval")
	}
	if special {
		out.WriteString("-special")
	}
	return out.String()
}
