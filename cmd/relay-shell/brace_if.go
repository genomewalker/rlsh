package main

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// A brace branch is an alternative to then. Confirm that the parser
// places the inserted keyword on a real conditional before reading a
// continuation or interpreting any of the following words as branches.
func prepareBraceIf(src string, at int, next func() (string, error), newline *bool) (string, bool, error) {
	if !strings.Contains(src[:at], "if") {
		return "", false, nil
	}
	head := src[:at] + " then "
	list, err := probeGroups(head + ":")
	if err != nil {
		return "", false, nil
	}
	valid := false
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if c, ok := n.(*syntax.IfClause); ok && int(c.ThenPos.Offset()) == at+1 && len(c.Cond) > 0 {
				valid = true
			}
			return !valid
		})
	}
	if !valid {
		return "", false, nil
	}
	block, tail, ok := ifBlock(src[at:], next)
	if !ok {
		return "", false, nil
	}
	head += block + "; "
	rest := strings.TrimLeft(tail, " \t")
	switch {
	case listKeyword(rest, "fi"), listKeyword(rest, "elif"):
		return head + rest, true, nil
	case listKeyword(rest, "else"):
		body := strings.TrimLeft(rest[4:], " \t")
		if !strings.HasPrefix(body, "{") {
			return head + rest, true, nil
		}
		alt, suffix, ok := ifBlock(body, next)
		if !ok {
			return "", false, nil
		}
		// The else block ends the whole conditional. A following
		// keyword cannot double as the enclosing list's terminator.
		after := strings.TrimLeft(suffix, " \t")
		if after != "" && !strings.ContainsAny(after[:1], ";\n&|<>#)}") {
			return "", false, conditionNear(head+alt, len(head+alt), braceWord(after))
		}
		return head + "else " + alt + "; fi" + suffix, true, nil
	case rest == "":
		// The execution parser synthesizes a final newline. Only a physical
		// line break can terminate a branch without else or fi.
		if newline != nil && !*newline {
			return "", false, conditionNear(head, len(head)-3, "}")
		}
	case strings.ContainsAny(rest[:1], ";\n#"):
	default:
		// After the first block Zsh reads one token ahead to decide
		// whether it continues the conditional.
		first := braceWord(rest)
		remaining := strings.TrimLeft(rest[len(first):], " \t")
		if remaining != "" && remaining[0] != '\n' {
			first = braceWord(remaining)
		}
		return "", false, conditionNear(head, len(head)-3, first)
	}
	return head + "fi" + tail, true, nil
}

func braceWord(s string) string {
	if strings.ContainsRune(";&|<>()", rune(s[0])) {
		if len(s) > 1 && s[1] == s[0] {
			return s[:2]
		}
		return s[:1]
	}
	if i := strings.IndexAny(s, " \t\n;&|<>()"); i > 0 {
		return s[:i]
	}
	return s
}

// Locate only the first group. A recovered closing brace is a request
// for more input, never a delimiter that authorizes execution.
func ifBlock(src string, next func() (string, error)) (string, string, bool) {
	for {
		s := compactGroups("", src)
		list, err := probeGroups(s)
		if len(list) > 0 {
			st := list[0]
			for {
				bin, ok := st.Cmd.(*syntax.BinaryCmd)
				if !ok {
					break
				}
				st = bin.X
			}
			block, ok := st.Cmd.(*syntax.Block)
			if !ok || block.Lbrace.Offset() != 0 {
				return "", "", false
			}
			if block.Rbrace.IsValid() && !block.Rbrace.IsRecovered() {
				end := int(block.Rbrace.Offset()) + 1
				if end <= len(s) && s[end-1] == '}' {
					return s[:end], s[end:], true
				}
			}
		}
		if next == nil || err != nil && !syntax.IsIncomplete(err) {
			return "", "", false
		}
		line, problem := next()
		if problem != nil {
			return "", "", false
		}
		src += "\n" + line
	}
}
