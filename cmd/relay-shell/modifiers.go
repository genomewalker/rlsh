package main

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// The parser represents ${path:h} and ${path:h:t} as arithmetic slices.
// Recognize only literal modifiers. Never interpret variable contents as code.
func pathModifiers(p *syntax.ParamExp, suffix string) (string, int) {
	const supported = "htreul"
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
