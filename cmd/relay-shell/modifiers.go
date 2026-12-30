package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The parser represents ${path:h} and ${path:h:t} as arithmetic slices.
// Recognize only literal modifiers. Never interpret variable contents as code.
func pathModifiers(p *syntax.ParamExp, suffix string) (string, int) {
	const supported = "htreulaA"
	if p.Short {
		var mods strings.Builder
		n := 0
		for len(suffix) >= 2 && suffix[0] == ':' && strings.IndexByte(supported, suffix[1]) >= 0 {
			mods.WriteByte(suffix[1])
			n += 2
			suffix = suffix[2:]
		}
		return mods.String(), n
	}
	if p.Slice == nil {
		return "", 0
	}
	mods := ""
	for _, x := range []syntax.ArithmExpr{p.Slice.Offset, p.Slice.Length} {
		if x == nil {
			break
		}
		w, ok := x.(*syntax.Word)
		if !ok || len(w.Lit()) != 1 || !strings.Contains(supported, w.Lit()) {
			return "", 0
		}
		mods += w.Lit()
	}
	return mods, 0
}

func modifyPath(s string, mod rune) string {
	switch mod {
	case 'a', 'A':
		if s == "" {
			return ""
		}
		path := filepath.Clean(s)
		if !filepath.IsAbs(s) {
			// Start at the physical directory even when PWD is a symlink.
			base, err := os.Getwd()
			if err != nil {
				return s
			}
			if real, err := filepath.EvalSymlinks(base); err == nil {
				base = real
			}
			path = filepath.Join(base, s)
		}
		if mod == 'A' {
			return resolveExistingPrefix(path)
		}
		return path
	case 'u':
		return strings.ToUpper(s)
	case 'l':
		return strings.ToLower(s)
	case 'h', 't':
		path := strings.TrimRight(s, "/")
		last := strings.LastIndexByte(path, '/')
		if mod == 't' {
			return path[last+1:]
		}
		if last < 0 {
			if path == "" && s != "" {
				return s
			}
			return "."
		}
		head := strings.TrimRight(path[:last], "/")
		if head == "" {
			return path[:last+1]
		}
		return head
	case 'r', 'e':
		dot := strings.LastIndexByte(s, '.')
		if dot > strings.LastIndexByte(s, '/') {
			if mod == 'e' {
				return s[dot+1:]
			}
			return s[:dot]
		}
		if mod == 'e' {
			return ""
		}
	}
	return s
}

// Zsh :A cleans dot segments before following symlinks. When the tail
// does not exist, resolve the longest existing prefix and keep the rest.
func resolveExistingPrefix(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	// Bound filesystem probes even for a long missing suffix.
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	resolved := "/"
	firstMissing := sort.Search(len(parts), func(i int) bool {
		prefix, err := filepath.EvalSymlinks("/" + strings.Join(parts[:i+1], "/"))
		if err != nil {
			return true
		}
		resolved = prefix
		return false
	})
	return filepath.Join(resolved, strings.Join(parts[firstMissing:], "/"))
}
