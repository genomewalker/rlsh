package main

import (
	"fmt"
	"os/user"
	"strings"
	"unicode"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

type unknownDirectory string

func (e unknownDirectory) Error() string {
	return fmt.Sprintf("no such user or named directory: %s", string(e))
}

// MAGIC_EQUAL_SUBST applies assignment expansion after the first
// unquoted '=' in an argument. Keep the prefix and any pattern suffix
// as word parts so a wildcard still matches against the whole argument.
func magicArgument(cfg *expand.Config, w *syntax.Word) (*syntax.Word, error) {
	parts := literalEscapes(w).Parts
	for i, part := range parts {
		lit, ok := part.(*syntax.Lit)
		if !ok {
			continue
		}
		before, after, found := strings.Cut(lit.Value, "=")
		if !found {
			continue
		}
		var rhs []syntax.WordPart
		if after != "" {
			rhs = append(rhs, &syntax.Lit{Value: after})
		}
		rhs = append(rhs, parts[i+1:]...)
		value, err := pathWord(cfg, &syntax.Word{Parts: rhs}, true, true)
		if err != nil {
			return nil, err
		}
		out := append(parts[:i:i], &syntax.Lit{Value: before + "="})
		return &syntax.Word{Parts: append(out, value.Parts...)}, nil
	}
	return directoryWord(cfg, w, false)
}

// Only an unquoted tilde starts a directory reference. Its name can
// include quoted text and expansion results. Keep the directory quoted
// and preserve the original pattern syntax of the suffix.
func directoryWord(cfg *expand.Config, w *syntax.Word, assignment bool) (*syntax.Word, error) {
	return pathWord(cfg, w, assignment, false)
}

func pathWord(cfg *expand.Config, w *syntax.Word, assignment, commands bool) (*syntax.Word, error) {
	env, ok := cfg.Env.(wordEnv)
	if !ok || env.machine == nil || w == nil {
		return w, nil
	}
	candidate := false
	for i, p := range w.Parts {
		if lit, ok := p.(*syntax.Lit); ok && (i == 0 && strings.HasPrefix(lit.Value, "~") || assignment && strings.Contains(lit.Value, "~") || commands && !env.opts.noEquals && strings.Contains(lit.Value, "=")) {
			candidate = true
			break
		}
	}
	if !candidate {
		return w, nil
	}
	var result, component []syntax.WordPart
	flush := func() error {
		if commands && !env.opts.noEquals && equalsWord(&syntax.Word{Parts: component}) {
			value, err := expand.Literal(cfg, &syntax.Word{Parts: component})
			if err != nil {
				return err
			}
			path, err := lookupEquals(value, env)
			if err != nil {
				return err
			}
			result = append(result, directoryPart(path, true))
			component = nil
			return nil
		}
		parts, err := env.directoryComponent(component)
		if err != nil {
			return err
		}
		result = append(result, parts...)
		component = nil
		return nil
	}
	for _, part := range literalEscapes(w).Parts {
		var value string
		quoted := true
		switch p := part.(type) {
		case *syntax.Lit:
			value = p.Value
			quoted = false
		default:
			v, err := expand.Literal(cfg, &syntax.Word{Parts: []syntax.WordPart{part}})
			if err != nil {
				return nil, err
			}
			value = v
		}
		for {
			s, rest, more := value, "", false
			if assignment {
				s, rest, more = strings.Cut(value, ":")
			}
			if s != "" || !more && value == "" {
				component = append(component, directoryPart(s, quoted))
			}
			if !more {
				break
			}
			if err := flush(); err != nil {
				return nil, err
			}
			result = append(result, directoryPart(":", quoted))
			value = rest
			if value == "" {
				break
			}
		}
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return &syntax.Word{Parts: result}, nil
}

func directoryPart(s string, quoted bool) syntax.WordPart {
	if quoted {
		return &syntax.SglQuoted{Value: s}
	}
	return &syntax.Lit{Value: s}
}

func (env wordEnv) directoryComponent(parts []syntax.WordPart) ([]syntax.WordPart, error) {
	if len(parts) == 0 {
		return parts, nil
	}
	first, ok := parts[0].(*syntax.Lit)
	if !ok || !strings.HasPrefix(first.Value, "~") {
		return parts, nil
	}
	var name strings.Builder
	var suffix []syntax.WordPart
	for i, p := range parts {
		lit, plain := p.(*syntax.Lit)
		var s string
		if plain {
			s = lit.Value
		} else {
			s = p.(*syntax.SglQuoted).Value
		}
		if i == 0 {
			s = s[1:]
		}
		if j := strings.IndexByte(s, '/'); j >= 0 {
			name.WriteString(s[:j])
			suffix = append([]syntax.WordPart{directoryPart(s[j:], !plain)}, parts[i+1:]...)
			break
		}
		name.WriteString(s)
	}
	dir, matched, err := env.directoryName(name.String())
	if err != nil && !env.opts.allowUnmatched {
		return nil, err
	}
	if !matched || err != nil {
		return parts, nil
	}
	return append([]syntax.WordPart{&syntax.SglQuoted{Value: dir}}, suffix...), nil
}

func (env wordEnv) directoryName(key string) (string, bool, error) {
	switch key {
	case "":
		return env.Get("HOME").String(), true, nil
	case "-":
		if old := env.Get("OLDPWD").String(); old != "" {
			return old, true, nil
		}
		fallthrough
	case "+":
		return env.Get("PWD").String(), true, nil
	}
	if i, ok := env.machine.stackIndex(key, true); ok {
		if i < 0 {
			return "", false, errStackIndex
		}
		if i == 0 {
			return env.Get("PWD").String(), true, nil
		}
		return env.machine.arrays["dirstack"][i-1], true, nil
	}
	return env.lookupNamedDirectory(key)
}

// hash -d resolves names without the stack-index syntax used by tilde.
func (env wordEnv) lookupNamedDirectory(key string) (string, bool, error) {
	for _, r := range key {
		if r != '_' && r != '.' && r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return "", false, nil
		}
	}
	if dir, ok := env.machine.namedDirectories()[key]; ok {
		return dir, true, nil
	}
	if v := env.Get(key); v.Kind == expand.String && strings.HasPrefix(v.Str, "/") {
		return v.Str, true, nil
	}
	if account, err := user.Lookup(key); err == nil {
		return account.HomeDir, true, nil
	}
	return "", false, unknownDirectory(key)
}
