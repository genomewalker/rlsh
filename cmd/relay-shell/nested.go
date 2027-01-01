package main

import (
	"errors"
	"io"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"strings"
)

// Mask only a nested parameter in the name position reported by the
// parser. Keep offsets stable. Leave quoting and command syntax outside
// this restricted grammar to avoid guessing where an operand ends.
func nestedMask(src string, at int) string {
	const open = "$" + "{"
	prefix := flagPrefix(src[at:])
	if strings.HasPrefix(src[at+len(prefix):], "#") {
		prefix += "#"
	}
	start := at + len(prefix)
	if !strings.HasPrefix(src[start:], open) {
		return ""
	}
	depth, flagEnd := 0, 0
	for i := start; i < len(src) && i-start < 4096; i++ {
		switch src[i] {
		case '{':
			if src[i-1] != '$' {
				return ""
			}
			// Recognized flag arguments may contain escapes.
			// Still inspect every byte for unsafe nested syntax.
			flagEnd = i + 1 + len(flagPrefix(src[i+1:]))
			// An invalid flag delimiter must not become a pattern escape.
			if flagEnd == i+1 && strings.HasPrefix(src[i+1:], "(") {
				return ""
			}
			depth++
			if depth > 16 {
				return ""
			}
		case '}':
			depth--
			if depth == 0 {
				return src[at : i+1]
			}
		case '\\':
			if i >= flagEnd {
				// Only consume escapes that cannot change the nesting
				// depth or conceal quotes, operators or a substitution.
				if i+1 < len(src) && strings.ContainsRune("\\\\[]*?.:%#=", rune(src[i+1])) {
					i++
					continue
				}
				return ""
			}
		case '\n', '\r', '\'', '"', 96, ';', '|', '&', '<', '>':
			return ""
		case '$':
			if strings.HasPrefix(src[i:], "$(") {
				return ""
			}
		}
	}
	return ""
}

// A command in the name position may have its own parentheses, quotes
// and braces. Only accept an exact command node, never an arithmetic
// expression or the command's output. Leave the suffix to the outer
// parser. Bound both the source size and the number of tentative parses.
func commandNameMask(src string, at int) string {
	prefix := flagPrefix(src[at:])
	start := at + len(prefix)
	if start < len(src) && src[start] == '#' {
		start++
	}
	if !strings.HasPrefix(src[start:], "$(") {
		return ""
	}
	raw := src[start:min(len(src), start+4096)]
	for i, attempts := 2, 0; i < len(raw) && attempts < 16; i++ {
		if raw[i] == '\n' || raw[i] == '\r' {
			break
		}
		if raw[i] != ')' {
			continue
		}
		attempts++
		valid := false
		err := syntax.NewParser().Words(strings.NewReader(raw[:i+1]), func(w *syntax.Word) bool {
			if len(w.Parts) == 1 {
				sub, ok := w.Parts[0].(*syntax.CmdSubst)
				valid = ok && int(sub.End().Offset()) == i+1
			}
			return false
		})
		if err == nil && valid {
			end := start + i + 1
			if end < len(src) && strings.ContainsRune("}[:#%/+-?", rune(src[end])) {
				return src[at:end]
			}
			break
		}
	}
	return ""
}

// Parse only the original source token. Never feed an expansion result
// back to the parser. Keep the distinction between an array of one and
// a single scalar so that an outer length or subscript is unambiguous.
type nestedResult struct {
	array bool
	assoc *expand.Variable
}

func nestedValue(cfg *expand.Config, src string, quoted bool) (expand.Variable, error) {
	invalid := errors.New("invalid nested parameter")
	stmts, _, err := parseCommand("print "+src, func() (string, error) { return "", io.EOF })
	if err != nil || len(stmts) != 1 || len(stmts[0].Redirs) != 0 {
		return expand.Variable{}, invalid
	}
	call, ok := stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) != 2 || len(call.Args[1].Parts) != 1 {
		return expand.Variable{}, invalid
	}
	p, ok := call.Args[1].Parts[0].(*syntax.ParamExp)
	if !ok {
		return expand.Variable{}, invalid
	}
	var result nestedResult
	values, _, handled, err := arrayParam(cfg, p, nil, quoted, true, &result)
	if err != nil {
		return expand.Variable{}, err
	}
	if !handled {
		return expand.Variable{}, invalid
	}
	if result.assoc != nil {
		return *result.assoc, nil
	}
	if result.array || len(values) > 1 {
		return expand.Variable{Set: true, Kind: expand.Indexed, List: values}, nil
	}
	return shellString(strings.Join(values, "")), nil
}

// Like nestedValue, accept only one expression from the original source.
// This input never contains the output of the substitution.
func flaggedCommand(src string) (*syntax.CmdSubst, error) {
	invalid := errors.New("invalid flagged command substitution")
	stmts, _, err := parseCommand("print "+src, func() (string, error) { return "", io.EOF })
	if err != nil || len(stmts) != 1 || len(stmts[0].Redirs) != 0 {
		return nil, invalid
	}
	call, ok := stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) != 2 || len(call.Args[1].Parts) != 1 {
		return nil, invalid
	}
	sub, ok := call.Args[1].Parts[0].(*syntax.CmdSubst)
	if !ok || int(sub.End().Offset()) != len("print ")+len(src) {
		return nil, invalid
	}
	return sub, nil
}
