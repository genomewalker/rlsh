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

// Only an unquoted tilde starts a directory reference. Its name can
// include quoted text and expansion results. Keep the directory quoted
// and preserve the original pattern syntax of the suffix.
func directoryWord(cfg *expand.Config, w *syntax.Word, assignment bool) (*syntax.Word, error) {
	env, ok := cfg.Env.(wordEnv)
	if !ok || env.machine == nil || w == nil {
		return w, nil
	}
	candidate := false
	for i, p := range w.Parts {
		if lit, ok := p.(*syntax.Lit); ok && (i == 0 && strings.HasPrefix(lit.Value, "~") || assignment && strings.Contains(lit.Value, "~")) {
			candidate = true
			break
		}
	}
	if !candidate {
		return w, nil
	}
	var result, component []syntax.WordPart
	flush := func() error {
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
