package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Keep expansion results quoted for pathname expansion while leaving literal
// patterns in the original syntax. Command substitutions still split on IFS.
func nativeFields(cfg *expand.Config, words ...*syntax.Word) ([]string, error) {
	return expandFieldWords(cfg, false, words...)
}

// Braces read with IGNORE_BRACES are literal even if the option is
// cleared later. An active option also suppresses expansion at runtime.
func (e wordEnv) ignoreBraces() bool {
	return e.opts.ignoreBraces || e.machine != nil && e.machine.grammar.ignoreBraces
}

func expandFieldWords(cfg *expand.Config, assignment bool, words ...*syntax.Word) ([]string, error) {
	var fields []string
	for _, word := range words {
		parts, err := nativeFieldWords(cfg, word)
		if err != nil {
			return nil, err
		}
		env, _ := cfg.Env.(wordEnv)
		resolve := !env.opts.noEquals && equalsWord(word)
		for _, part := range parts {
			variants := []*syntax.Word{part}
			if hasBrace(part) {
				variants, err = braceWords(part)
				if err != nil {
					return nil, err
				}
			}
			for _, v := range variants {
				if !assignment && env.opts.magicEqualSubst && !equalsWord(v) {
					v, err = magicArgument(cfg, v)
				} else {
					v, err = directoryWord(cfg, v, assignment)
				}
				if err != nil {
					return nil, err
				}
				if assignment && !env.opts.noEquals && assignmentEquals(v) {
					value, err := assignmentValue(cfg, v)
					if err != nil {
						return nil, err
					}
					fields = append(fields, value)
					continue
				}
				if resolve && equalsWord(v) {
					value, err := expand.Literal(cfg, literalEscapes(v))
					if err != nil {
						return nil, err
					}
					path, err := lookupEquals(value, env)
					if err != nil {
						return nil, err
					}
					fields = append(fields, path)
					continue
				}
				values, err := globFields(cfg, v)
				if err != nil {
					return nil, err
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
	env, _ := cfg.Env.(wordEnv)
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
			// Keep escaped metacharacters quoted through pathname expansion.
			lit := p.Value
			for i := 0; i < len(lit); i++ {
				// Quote just the opener so expand.Fields cannot re-expand
				// ignored braces, while adjacent glob operators stay active.
				if env.ignoreBraces() && lit[i] == '{' {
					if i > 0 {
						current = append(current, &syntax.Lit{Value: lit[:i]})
					}
					add([]string{"{"}, true)
					lit = lit[i+1:]
					i = -1
					continue
				}
				if i+1 == len(lit) {
					break
				}
				if lit[i] != '\\' {
					continue
				}
				if !strings.ContainsRune("*?[]\\^#~()|{},", rune(lit[i+1])) {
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
			if env.opts.shWordSplit {
				values, _, _ := splitCommand(cfg, value)
				add(values, false)
			} else {
				add([]string{value}, false)
			}
		case *syntax.ProcSubst:
			// Start each process once. Brace variants, glob probes and
			// NOMATCH diagnostics all reuse the same descriptor path.
			path, err := expand.Document(cfg, single)
			if err != nil {
				return nil, err
			}
			add([]string{path}, true)
		case *syntax.CmdSubst:
			value, err := expand.Document(cfg, single)
			if err != nil {
				return nil, err
			}
			if value == "" {
				continue
			}
			fields, leading, trailing := splitCommand(cfg, value)
			if leading {
				flush()
			}
			add(fields, false)
			if trailing {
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

func splitCommand(cfg *expand.Config, value string) ([]string, bool, bool) {
	if value == "" {
		return nil, false, false
	}
	ifs := " \t\n\x00"
	if v := cfg.Env.Get("IFS"); v.IsSet() {
		ifs = v.String()
	}
	isSeparator := func(r rune) bool { return strings.ContainsRune(ifs, r) }
	start, _ := utf8.DecodeRuneInString(value)
	end, _ := utf8.DecodeLastRuneInString(value)
	return strings.FieldsFunc(value, isSeparator), isSeparator(start), isSeparator(end)
}

// expand.Literal retains unquoted backslashes. Quote only escaped source
// characters, before expansion, so bytes supplied by variables remain intact.
func literalEscapes(w *syntax.Word) *syntax.Word {
	if w == nil {
		return nil
	}
	var parts []syntax.WordPart
	for i, part := range w.Parts {
		lit, ok := part.(*syntax.Lit)
		if !ok || !strings.Contains(lit.Value, "\\") {
			if parts != nil {
				parts = append(parts, part)
			}
			continue
		}
		if parts == nil {
			parts = append(make([]syntax.WordPart, 0, len(w.Parts)+1), w.Parts[:i]...)
		}
		s := lit.Value
		for len(s) > 0 {
			j := strings.IndexByte(s, '\\')
			if j < 0 {
				parts = append(parts, &syntax.Lit{Value: s})
				break
			}
			if j > 0 {
				parts = append(parts, &syntax.Lit{Value: s[:j]})
			}
			s = s[j+1:]
			if len(s) == 0 {
				break
			}
			_, n := utf8.DecodeRuneInString(s)
			parts = append(parts, &syntax.SglQuoted{Value: s[:n]})
			s = s[n:]
		}
	}
	if parts == nil {
		return w
	}
	return &syntax.Word{Parts: parts}
}

type missingCommand string

func (e missingCommand) Error() string { return string(e) + " not found" }

// Only a literal leading equals sign enables lookup. Do not reinterpret a
// parameter containing "=name" or parse the resulting path as shell code.
func equalsWord(w *syntax.Word) bool {
	if w == nil || len(w.Parts) == 0 {
		return false
	}
	lit, ok := w.Parts[0].(*syntax.Lit)
	return ok && strings.HasPrefix(lit.Value, "=")
}

func lookupEquals(value string, env wordEnv) (string, error) {
	if len(value) <= 1 || value[0] != '=' {
		return value, nil
	}
	path, err := env.machine.findCommand(command{argv: []string{value[1:]}, env: env.assigned}, false)
	opts := env.opts
	if err == nil {
		return path, nil
	}
	if opts.allowUnmatched {
		return value, nil
	}
	return "", missingCommand(value[1:])
}

func assignmentEquals(w *syntax.Word) bool {
	for _, part := range w.Parts {
		if lit, ok := part.(*syntax.Lit); ok && (strings.HasPrefix(lit.Value, "=") || strings.Contains(lit.Value, ":=")) {
			return true
		}
	}
	return false
}

// A colon in an expanded prefix starts a new path component, but the
// equals sign must come from unquoted syntax. Keep those offsets as we
// expand once, without reinterpreting arbitrary data as shell source.
func assignmentValue(cfg *expand.Config, w *syntax.Word) (string, error) {
	env, _ := cfg.Env.(wordEnv)
	w = literalEscapes(w)
	if env.opts.noEquals || !assignmentEquals(w) {
		return expand.Literal(cfg, w)
	}
	var raw strings.Builder
	var starts []int
	start := 0
	flush := func(end int) error {
		if end == start {
			return nil
		}
		value, err := expand.Literal(cfg, &syntax.Word{Parts: w.Parts[start:end]})
		if err != nil {
			return err
		}
		raw.WriteString(value)
		return nil
	}
	for i, part := range w.Parts {
		lit, ok := part.(*syntax.Lit)
		if !ok || (!strings.HasPrefix(lit.Value, "=") && !strings.Contains(lit.Value, ":=")) {
			continue
		}
		if err := flush(i); err != nil {
			return "", err
		}
		for j := 0; j < len(lit.Value); j++ {
			if lit.Value[j] == '=' && (raw.Len() == 0 || raw.String()[raw.Len()-1] == ':') {
				starts = append(starts, raw.Len())
			}
			raw.WriteByte(lit.Value[j])
		}
		start = i + 1
	}
	if err := flush(len(w.Parts)); err != nil {
		return "", err
	}
	value := raw.String()
	if len(starts) == 0 {
		return value, nil
	}
	var out strings.Builder
	last := 0
	for _, pos := range starts {
		out.WriteString(value[last:pos])
		component, _, _ := strings.Cut(value[pos:], ":")
		path, err := lookupEquals(component, env)
		if err != nil {
			return "", err
		}
		out.WriteString(path)
		last = pos + len(component)
	}
	out.WriteString(value[last:])
	return out.String(), nil
}
