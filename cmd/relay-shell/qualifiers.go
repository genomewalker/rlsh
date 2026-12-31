package main

import (
	"cmp"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// Restrict parser recovery to a trailing qualifier on an existing word.
const qualifierSyntax = "\\((?:#q|(?:#q)?(?:[ND./@*^-]|[oO][nmLacN]|\\[-?[0-9]{1,9}(?:,-?[0-9]{1,9})?\\])+)\\)"

var qualifierPrefix = regexp.MustCompile("^" + qualifierSyntax)
var qualifierSuffix = regexp.MustCompile(qualifierSyntax + "$")

func qualifierAt(src string, at int, afterRange bool) string {
	if at == 0 || !afterRange && strings.ContainsRune(" \t\n;|&(<>{", rune(src[at-1])) {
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

// Apply the file tests before sorting and slicing. A range that selects
// nothing from existing matches is not a NOMATCH error.
var qualifierModifier = regexp.MustCompile("\\[[^]]+\\]|[oO][nmLacN]")

func parseGlobModifiers(q string) (tests, order, span string) {
	var keys strings.Builder
	tests = qualifierModifier.ReplaceAllStringFunc(strings.TrimPrefix(q[1:len(q)-1], "#q"), func(s string) string {
		if s[0] == '[' {
			span = s[1 : len(s)-1]
		} else {
			keys.WriteString(s)
		}
		return ""
	})
	return tests, keys.String(), span
}

// File.ReadDir preserves filesystem order for oN and for equal sort keys.
func readDirectoryOrder(path string) ([]os.DirEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

type globMetadata struct {
	size, modified, accessed, changed int64
}

func orderGlob(values []string, order, span string, numeric bool) []string {
	unsorted := len(order) >= 2 && order[1] == 'N'
	if !unsorted && order != "" && len(values) > 1 {
		var meta map[string]globMetadata
		if strings.ContainsAny(order, "macL") {
			meta = make(map[string]globMetadata, len(values))
			for _, name := range values {
				if fi, err := os.Lstat(name); err == nil {
					access, change := globTimes(fi.Sys().(*syscall.Stat_t))
					meta[name] = globMetadata{size: fi.Size(), modified: fi.ModTime().UnixNano(), accessed: access.Nano(), changed: change.Nano()}
				}
			}
		}
		slices.SortStableFunc(values, func(a, b string) int {
			x, y := meta[a], meta[b]
			for i := 0; i < len(order); i += 2 {
				var c int
				switch order[i+1] {
				case 'n':
					if numeric {
						c = compareNumbered(a, b, false)
					} else {
						c = strings.Compare(a, b)
					}
				case 'L':
					c = cmp.Compare(x.size, y.size)
				case 'm':
					c = cmp.Compare(y.modified, x.modified)
				case 'a':
					c = cmp.Compare(y.accessed, x.accessed)
				case 'c':
					c = cmp.Compare(y.changed, x.changed)
				}
				if c != 0 {
					if order[i] == 'O' {
						return -c
					}
					return c
				}
			}
			return 0
		})
	}
	if span == "" {
		return values
	}
	index := func(s string) int {
		n, _ := strconv.Atoi(s)
		if n < 0 {
			n += len(values) + 1
		}
		return n
	}
	left, right, pair := strings.Cut(span, ",")
	if !pair {
		right = left
	}
	start, stop := max(1, index(left)), min(len(values), index(right))
	if start > stop {
		return nil
	}
	// Zsh counts unsorted ranges from the end of the directory stream.
	if unsorted {
		return values[len(values)-stop : len(values)-start+1]
	}
	return values[start-1 : stop]
}

func qualifies(path, suffix string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	negate, follow := false, false
	for _, flag := range suffix {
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
	// Without its reserved-word meaning, [[ opens an incomplete
	// character class. The single [ test builtin remains a literal.
	if cfg.ReadDir2 != nil && env.opts.disabledPatterns.quote(w.Lit()) == "[[" {
		return nil, fmt.Errorf("bad pattern: [[")
	}
	pattern, q := splitQualifier(w)
	if cfg.ReadDir2 == nil && q != "" {
		literal, err := expand.Literal(&opts, pattern)
		return []string{literal + q}, err
	}
	// Distinguish zero matches from a file literally named like the pattern.
	opts.NullGlob = true
	original := pattern
	if mask := env.opts.disabledPatterns; mask != 0 && cfg.ReadDir2 != nil {
		pattern = mask.globWord(pattern)
		// A word with no remaining operators is data, except when an
		// explicit qualifier requests a filesystem lookup even for a literal.
		if q == "" {
			expr, err := expand.Pattern(&opts, pattern)
			if err != nil {
				return nil, err
			}
			if !patternHasOperators(expr, env.opts.extendedGlob) {
				literal, err := expand.Literal(&opts, original)
				return []string{literal}, err
			}
		}
	}
	var tests, order, span string
	if q != "" {
		tests, order, span = parseGlobModifiers(q)
		if order != "" {
			opts.ReadDir2 = readDirectoryOrder
		}
	}
	values, err := expandGlob(&opts, pattern, env.opts.globDots || strings.Contains(tests, "D"), q != "", order != "")
	if err != nil {
		return nil, err
	}
	// Sort a single expansion before applying qualifier spans and
	// reverse order. Equal numeric runs use their original spelling.
	if order == "" && env.opts.numericGlobSort && len(values) > 1 {
		slices.SortFunc(values, func(a, b string) int { return compareNumbered(a, b, false) })
	}
	if q != "" {
		if strings.HasPrefix(q, "(#q") && !env.opts.extendedGlob {
			return nil, fmt.Errorf("unknown file attribute: #")
		}
		kept := values[:0]
		for _, name := range values {
			if qualifies(name, tests) {
				kept = append(kept, name)
			}
		}
		if len(kept) > 0 {
			return orderGlob(kept, order, span, env.opts.numericGlobSort), nil
		}
		values = kept
	}
	if len(values) > 0 || cfg.NullGlob || strings.Contains(tests, "N") {
		return values, nil
	}
	literal, err := expand.Literal(&opts, original)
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
func walkGlob(cfg *expand.Config, expr string, dots, zsh, extended, raw bool) ([]string, error) {
	env, _ := cfg.Env.(wordEnv)
	fold := env.opts.noCaseGlob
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
		// With CASE_PATHS, only components containing a pattern are folded.
		literal := !fold || env.opts.casePaths || part == "" || part == "." || part == ".."
		if literal && !(zsh && (strings.ContainsAny(part, "(^#~") || hasNumericPattern(part))) && !pattern.HasMeta(part, 0) && !strings.Contains(part, "\\") {
			for j := range dirs {
				dirs[j] += part
				if more {
					dirs[j] += "/"
				}
			}
			continue
		}
		var matches func(string) bool
		if zsh {
			m, err := compilePathPattern(part, extended, fold)
			if err != nil {
				return nil, err
			}
			matches = m.matches
		} else {
			re, err := pattern.Regexp(part, pattern.EntireString|pattern.NoGlobStar)
			if err != nil {
				return nil, err
			}
			rx, err := regexp.Compile(re)
			if err != nil {
				return nil, err
			}
			matches = rx.MatchString
		}
		var next []string
		for _, dir := range dirs {
			entries, _ := cfg.ReadDir2(dirName(dir))
			for _, e := range entries {
				if !dots && e.Name()[0] == '.' && !strings.HasPrefix(part, ".") {
					continue
				}
				if !matches(e.Name()) {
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
	if !raw {
		slices.Sort(out)
	}
	return out, nil
}

func dirName(prefix string) string {
	if prefix == "" {
		return "."
	}
	return prefix
}

func expandGlob(cfg *expand.Config, w *syntax.Word, dots, qualified, raw bool) ([]string, error) {
	if cfg.ReadDir2 != nil {
		env, _ := cfg.Env.(wordEnv)
		if expr, active, err := zPattern(cfg, w, env.opts.extendedGlob, qualified); active {
			if err != nil {
				return nil, err
			}
			return walkGlob(cfg, expr, dots, true, env.opts.extendedGlob, raw)
		}
		for _, p := range w.Parts {
			if lit, ok := p.(*syntax.Lit); ok && (dots || strings.Contains(lit.Value, "**")) {
				expr, err := expand.Pattern(cfg, w)
				if err != nil {
					return nil, err
				}
				if (dots && pattern.HasMeta(expr, 0)) || strings.Contains("/"+expr, "/**/") {
					return walkGlob(cfg, expr, dots, false, false, raw)
				}
				break
			}
		}
	}
	cfg.GlobStar = false // a terminal ** is equivalent to *
	return expand.Fields(cfg, w)
}
