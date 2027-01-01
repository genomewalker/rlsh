package main

import (
	"fmt"
	"os"
	"strings"
)

// _path_files expands the patterns itself, then uses -r to decide whether
// it can advance to the next component without a menu.
func (m *machine) compfiles(args []string) error {
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("compfiles: can only be called from completion function")
	}
	m.status = 1
	if len(args) < 2 {
		return nil
	}
	op, name := args[0], args[1]
	paths := m.arrays[name]
	switch op {
	case "-p", "-p-", "-P", "-P-":
		if len(args) < 7 {
			return nil
		}
		pats := args[7:]
		if op[1] == 'P' {
			pats = []string{"*(-/)"}
		} else if len(pats) == 0 {
			return nil
		}
		prefix, _ := m.lookupVar("PREFIX")
		prefix = strings.ReplaceAll(prefix, "\\", "")
		// All patterns share a literal prefix. A character in any
		// extension could already belong to the pattern's suffix.
		stem := prefix
		if strings.HasSuffix(op, "-") {
			stem = ""
		}
		for _, pat := range pats {
			if strings.HasPrefix(pat, "*") {
				ext, _, _ := strings.Cut(pat[1:], "(")
				if i := strings.IndexAny(stem, ext); i >= 0 {
					stem = stem[:i]
				}
			}
		}
		quotedStem := completionPatternPrefix(stem, args[4])
		var next []string
		for _, dir := range paths {
			base := dir + args[3]
			for _, pat := range pats {
				quoted := ""
				if strings.HasPrefix(pat, "*") {
					quoted = quotedStem
				}
				next = append(next, base+quoted+pat)
				if strings.HasPrefix(prefix, ".") && quoted == "" && !strings.HasPrefix(pat, ".") {
					next = append(next, base+"."+pat)
				}
				if len(next) > maxArraySize {
					return fmt.Errorf("compfiles: too many patterns")
				}
			}
			if strings.HasPrefix(prefix, ".") {
				switch args[5] {
				case "yes", "true", "on", "1":
					next = append(next, base+"..", base+".")
				case "..":
					next = append(next, base+"..")
				}
			}
		}
		if err := m.setArray(name, next); err != nil {
			return err
		}
	case "-r":
		if len(args) != 3 {
			return nil
		}
		first, _, more := strings.Cut(args[2], "/")
		if more {
			var exact []string
			for _, path := range paths {
				if strings.HasPrefix(path, first+"/") {
					exact = append(exact, path)
				}
			}
			if len(exact) > 0 {
				return m.replaceCompletionPaths(name, exact)
			}
		}
		for i, s := range paths {
			if more {
				var slash bool
				s, _, slash = strings.Cut(s, "/")
				if i > 0 && !slash {
					return nil
				}
			}
			if i == 0 {
				first = s
			} else if s != first {
				return nil
			}
		}
	case "-i":
		if len(args) != 5 {
			return nil
		}
		ignore := append([]string(nil), m.arrays[args[2]]...)
		pwd, _ := os.Stat(".")
		for _, path := range paths {
			info, err := os.Stat(path)
			if err != nil || !info.IsDir() {
				continue
			}
			if strings.Contains(args[3], "pwd") && pwd != nil && os.SameFile(info, pwd) {
				ignore = append(ignore, path)
				continue
			}
			if at := strings.LastIndexByte(path, '/'); at > 0 && strings.Contains(args[3], "parent") {
				if parent, err := os.Stat(path[:at]); err == nil && os.SameFile(info, parent) {
					ignore = append(ignore, path)
				}
			}
		}
		if err := m.setArray(args[2], ignore); err != nil {
			return err
		}
	default:
		return nil
	}
	m.status = 0
	return nil
}

type completionMatcher struct {
	lower, upper, path, punctuation bool
}

func parseCompletionMatcher(spec string) completionMatcher {
	var m completionMatcher
	for _, matcher := range strings.Fields(spec) {
		switch matcher {
		case "r:|/=*":
			m.path = true
		case "r:|[._-]=*":
			m.punctuation = true
		case "m:{a-z}={A-Z}":
			m.lower = true
		case "m:{A-Z}={a-z}":
			m.upper = true
		case "m:{a-zA-Z}={A-Za-z}", "m:{A-Za-z}={a-zA-Z}":
			m.lower, m.upper = true, true
		}
	}
	return m
}

func (m completionMatcher) equal(c, typed byte) bool {
	return c == typed || (c^typed == 32 && (m.lower && typed >= 'a' && typed <= 'z' || m.upper && typed >= 'A' && typed <= 'Z'))
}

// A right anchor can skip only to the next separator, never across it.
func (m completionMatcher) prefix(candidate, typed string) bool {
	anchor := func(c byte) bool {
		return m.path && c == '/' || m.punctuation && (c == '.' || c == '_' || c == '-')
	}
	for i := 0; i < len(typed); i++ {
		if anchor(typed[i]) {
			for len(candidate) > 0 && !anchor(candidate[0]) {
				candidate = candidate[1:]
			}
		}
		if len(candidate) == 0 || !m.equal(candidate[0], typed[i]) {
			return false
		}
		candidate = candidate[1:]
	}
	return true
}

func (m completionMatcher) suffix(candidate, typed string) bool {
	if len(candidate) < len(typed) {
		return false
	}
	candidate = candidate[len(candidate)-len(typed):]
	for i := 0; i < len(typed); i++ {
		if !m.equal(candidate[i], typed[i]) {
			return false
		}
	}
	return true
}

// Apply the common one-to-one ASCII case matchers after escaping
// metacharacters, so only generated brackets are active patterns.
func completionPatternPrefix(stem, spec string) string {
	quoted := strings.ReplaceAll(quotePattern(stem), "=", "\\=")
	m := parseCompletionMatcher(spec)
	lower, upper := m.lower, m.upper
	if !lower && !upper {
		return quoted
	}
	var out strings.Builder
	for i := 0; i < len(quoted); i++ {
		c := quoted[i]
		if lower && c >= 'a' && c <= 'z' || upper && c >= 'A' && c <= 'Z' {
			out.WriteByte('[')
			out.WriteByte(c)
			out.WriteByte(c ^ 32)
			out.WriteByte(']')
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}

func (m *machine) replaceCompletionPaths(name string, paths []string) error {
	if err := m.setArray(name, paths); err != nil {
		return err
	}
	m.status = 0
	return nil
}

func (m *machine) compquote(args []string) error {
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("compquote: can only be called from completion function")
	}
	word := m.editing.completion.word
	word.escape = false
	part := len(args) > 0 && args[0] == "-p"
	if part {
		args = args[1:]
	}
	quote := func(s string) string {
		if part && word.quote == 0 && (strings.HasPrefix(s, "~") || strings.HasPrefix(s, "=")) {
			rest, _ := word.quoteSuffix(s[1:], true)
			return s[:1] + rest
		}
		out, _ := word.quoteSuffix(s, true)
		return out
	}
	for _, name := range args {
		if list, ok := m.arrays[name]; ok {
			result := make([]string, len(list))
			for i, s := range list {
				result[i] = quote(s)
			}
			if err := m.setArray(name, result); err != nil {
				return err
			}
		} else if s, ok := m.lookupVar(name); ok {
			if err := m.setVar(name, quote(s)); err != nil {
				return err
			}
		}
	}
	m.status = 0
	return nil
}
