package main

import (
	"fmt"
	"mvdan.cc/sh/v3/pattern"
	"os"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Restrict parser recovery to a trailing qualifier on an existing word.
var qualifierPrefix = regexp.MustCompile("^\\([ND./@*^-]+\\)")
var qualifierSuffix = regexp.MustCompile("\\([ND./@*^-]+\\)$")

func qualifierAt(src string, at int) string {
	if at == 0 || strings.ContainsRune(" \t\n;|&(<>{", rune(src[at-1])) {
		return ""
	}
	q := qualifierPrefix.FindString(src[at:])
	if end := at + len(q); end < len(src) && !strings.ContainsRune(" \t\n;|&<>)", rune(src[end])) {
		return ""
	}
	return q
}

// The Bash parser represents *(.) and ?(/) as extended globs. Other
// suffixes, e.g. *.go(N.), arrive as literals after parser recovery.
// Only inspect unquoted syntax. Values from substitutions stay data.
func splitQualifier(w *syntax.Word) (*syntax.Word, string) {
	if len(w.Parts) == 0 {
		return w, ""
	}
	last := len(w.Parts) - 1
	var prefix, suffix string
	switch p := w.Parts[last].(type) {
	case *syntax.ExtGlob:
		if p.Op != syntax.GlobZeroOrMore && p.Op != syntax.GlobZeroOrOne {
			return w, ""
		}
		prefix = p.Op.String()[:1]
		suffix = "(" + p.Pattern.Value + ")"
		if qualifierPrefix.FindString(suffix) != suffix {
			return w, ""
		}
	case *syntax.Lit:
		suffix = qualifierSuffix.FindString(p.Value)
		if suffix == "" {
			return w, ""
		}
		prefix = strings.TrimSuffix(p.Value, suffix)
	default:
		return w, ""
	}
	parts := append([]syntax.WordPart(nil), w.Parts[:last]...)
	if prefix != "" {
		parts = append(parts, &syntax.Lit{Value: prefix})
	}
	return &syntax.Word{Parts: parts}, suffix
}

func qualifies(path, suffix string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	negate, follow := false, false
	for _, flag := range suffix[1 : len(suffix)-1] {
		switch flag {
		case 'N', 'D':
			continue
		case '^':
			negate = !negate
			continue
		case '-':
			follow = !follow
			continue
		}
		mode := info.Mode()
		if follow && mode&os.ModeSymlink != 0 {
			if target, e := os.Stat(path); e == nil {
				mode = target.Mode()
			}
		}
		ok := false
		switch flag {
		case '.':
			ok = mode.IsRegular()
		case '/':
			ok = mode.IsDir()
		case '@':
			ok = mode&os.ModeSymlink != 0
		case '*':
			ok = mode.IsRegular() && mode.Perm()&0111 != 0
		}
		if ok == negate {
			return false
		}
	}
	return true
}

func globFields(cfg *expand.Config, w *syntax.Word) ([]string, error) {
	opts := *cfg
	env, _ := cfg.Env.(wordEnv)
	pattern, q := splitQualifier(w)
	if cfg.ReadDir2 == nil && q != "" {
		literal, err := expand.Literal(&opts, pattern)
		return []string{literal + q}, err
	}
	// Distinguish zero matches from a file literally named like the pattern.
	opts.NullGlob = true
	values, err := expandGlob(&opts, pattern, env.opts.globDots || strings.Contains(q, "D"))
	if err != nil {
		return nil, err
	}
	if q != "" {
		kept := values[:0]
		for _, v := range values {
			if qualifies(v, q) {
				kept = append(kept, v)
			}
		}
		values = kept
	}
	if len(values) > 0 || cfg.NullGlob || strings.Contains(q, "N") {
		return values, nil
	}
	literal, err := expand.Literal(&opts, pattern)
	if err != nil {
		return nil, err
	}
	if env.allowUnmatched {
		return []string{literal + q}, nil
	}
	return nil, noMatch(literal + q)
}

// The library globstar walker enters hidden directories and follows
// directory symlinks. Zsh **/ does neither. Keep the written prefix
// (including ./) and only traverse links named by an ordinary component.
func walkGlob(cfg *expand.Config, expr string, dots bool) ([]string, error) {
	dirs := []string{""}
	parts := strings.Split(expr, "/")
	for i, part := range parts {
		more := i+1 < len(parts)
		if part == "**" && more {
			for j := 0; j < len(dirs); j++ {
				entries, _ := cfg.ReadDir2(dirName(dirs[j]))
				for _, e := range entries {
					if e.IsDir() && (dots || e.Name()[0] != '.') {
						if len(dirs) >= maxArraySize {
							return nil, fmt.Errorf("too many recursive glob paths")
						}
						dirs = append(dirs, dirs[j]+e.Name()+"/")
					}
				}
			}
			continue
		}
		if !pattern.HasMeta(part, 0) && !strings.Contains(part, "\\") {
			for j := range dirs {
				dirs[j] += part
				if more {
					dirs[j] += "/"
				}
			}
			continue
		}
		re, err := pattern.Regexp(part, pattern.EntireString|pattern.NoGlobStar)
		if err != nil {
			return nil, err
		}
		rx, err := regexp.Compile(re)
		if err != nil {
			return nil, err
		}
		var next []string
		for _, dir := range dirs {
			entries, _ := cfg.ReadDir2(dirName(dir))
			for _, e := range entries {
				if !dots && e.Name()[0] == '.' && !strings.HasPrefix(part, ".") {
					continue
				}
				if !rx.MatchString(e.Name()) {
					continue
				}
				name := dir + e.Name()
				if more {
					if !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
						continue
					}
					name += "/"
				}
				next = append(next, name)
			}
		}
		dirs = next
	}
	out := dirs[:0]
	for _, name := range dirs {
		if _, err := os.Lstat(name); err == nil {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

func dirName(prefix string) string {
	if prefix == "" {
		return "."
	}
	return prefix
}

func expandGlob(cfg *expand.Config, w *syntax.Word, dots bool) ([]string, error) {
	if cfg.ReadDir2 != nil {
		for _, p := range w.Parts {
			if lit, ok := p.(*syntax.Lit); ok && (dots || strings.Contains(lit.Value, "**")) {
				expr, err := expand.Pattern(cfg, w)
				if err != nil {
					return nil, err
				}
				if (dots && pattern.HasMeta(expr, 0)) || strings.Contains("/"+expr, "/**/") {
					return walkGlob(cfg, expr, dots)
				}
				break
			}
		}
	}
	cfg.GlobStar = false // a terminal ** is equivalent to *
	return expand.Fields(cfg, w)
}
