package main

import (
	"fmt"
	"os/exec"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Keep expansion results quoted for pathname expansion while leaving literal
// patterns in the original syntax. Command substitutions still split on IFS.
func nativeFields(cfg *expand.Config, words ...*syntax.Word) ([]string, error) {
	var fields []string
	for _, word := range words {
		parts, err := nativeFieldWords(cfg, word)
		if err != nil {
			return nil, err
		}
		for _, part := range parts {
			variants := []*syntax.Word{part}
			if syntax.SplitBraces(part) {
				variants = expand.Braces(part)
			}
			for _, v := range variants {
				opts := *cfg
				env, _ := cfg.Env.(wordEnv)
				// NullGlob lets us distinguish no matches from a real file
				// whose name happens to be the pattern itself.
				opts.NullGlob = !env.allowUnmatched || cfg.NullGlob
				values, err := expand.Fields(&opts, v)
				if err != nil {
					return nil, err
				}
				if len(values) == 0 && !env.allowUnmatched && !cfg.NullGlob {
					pattern, err := expand.Literal(&opts, v)
					if err != nil {
						return nil, err
					}
					return nil, noMatch(pattern)
				}
				fields = append(fields, values...)
			}
		}
	}
	return fields, nil
}

type noMatch string

func (e noMatch) Error() string { return fmt.Sprintf("no matches found: %s", string(e)) }

func nativeFieldWords(cfg *expand.Config, word *syntax.Word) ([]*syntax.Word, error) {
	var words []*syntax.Word
	var current []syntax.WordPart
	flush := func() {
		if len(current) > 0 {
			words = append(words, &syntax.Word{Parts: current})
			current = nil
		}
	}
	add := func(values []string, keepEmpty bool) {
		first := true
		for _, value := range values {
			if value == "" && !keepEmpty {
				continue
			}
			if !first {
				flush()
			}
			current = append(current, &syntax.SglQuoted{Value: value})
			first = false
		}
	}

	for _, part := range word.Parts {
		single := &syntax.Word{Parts: []syntax.WordPart{part}}
		switch p := part.(type) {
		case *syntax.Lit:
			if len(word.Parts) == 1 && strings.HasPrefix(p.Value, "=") && len(p.Value) > 1 && !strings.ContainsAny(p.Value[1:], "=*?[/\\") {
				path, err := exec.LookPath(p.Value[1:])
				if err != nil {
					return nil, err
				}
				add([]string{path}, true)
				continue
			}
			// Keep escaped metacharacters quoted through pathname expansion.
			lit := p.Value
			for i := 0; i+1 < len(lit); i++ {
				if lit[i] != '\\' {
					continue
				}
				if !strings.ContainsRune("*?[]\\", rune(lit[i+1])) {
					i++
					continue
				}
				if i > 0 {
					current = append(current, &syntax.Lit{Value: lit[:i]})
				}
				add([]string{lit[i+1 : i+2]}, true)
				lit = lit[i+2:]
				i = -1
			}
			if lit != "" {
				current = append(current, &syntax.Lit{Value: lit})
			}
		case *syntax.ParamExp, *syntax.ArithmExp:
			if pe, ok := p.(*syntax.ParamExp); ok && plainPositional(pe, true) {
				add(cfg.Env.Get(pe.Param.Value).List, false)
				continue
			}
			value, err := expand.Document(cfg, single)
			if err != nil {
				return nil, err
			}
			add([]string{value}, false)
		case *syntax.CmdSubst:
			value, err := expand.Document(cfg, single)
			if err != nil {
				return nil, err
			}
			if value == "" {
				continue
			}
			ifs := " \t\n"
			if v := cfg.Env.Get("IFS"); v.IsSet() {
				ifs = v.String()
			}
			isSeparator := func(r rune) bool { return strings.ContainsRune(ifs, r) }
			start, _ := utf8.DecodeRuneInString(value)
			end, _ := utf8.DecodeLastRuneInString(value)
			if isSeparator(start) {
				flush()
			}
			add(strings.FieldsFunc(value, isSeparator), false)
			if isSeparator(end) {
				flush()
			}
		case *syntax.DblQuoted:
			var run []syntax.WordPart
			addRun := func() error {
				values, err := expand.Fields(cfg, &syntax.Word{Parts: []syntax.WordPart{
					&syntax.DblQuoted{Parts: run},
				}})
				add(values, true)
				run = nil
				return err
			}
			for _, inner := range p.Parts {
				if pe, ok := inner.(*syntax.ParamExp); ok && plainPositional(pe, false) {
					if len(run) > 0 {
						if err := addRun(); err != nil {
							return nil, err
						}
					}
					add(cfg.Env.Get("@").List, true)
				} else {
					run = append(run, inner)
				}
			}
			if len(run) > 0 || len(p.Parts) == 0 {
				if err := addRun(); err != nil {
					return nil, err
				}
			}
		default:
			current = append(current, part)
		}
	}
	flush()
	return words, nil
}

func plainPositional(p *syntax.ParamExp, allowStar bool) bool {
	name := p.Param.Value
	return (name == "@" || allowStar && name == "*") && !p.Excl && !p.Length &&
		!p.Width && p.Index == nil && p.Slice == nil && p.Repl == nil && p.Exp == nil
}
