package main

import (
	"errors"
	"io"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"strings"
)

// A name may have flags and a length marker before its operand.
func nameOperand(src string, at int) int {
	start := at + len(flagPrefix(src[at:]))
	if start < len(src) && src[start] == '#' {
		start++
	}
	return start
}

// Mask only a nested parameter or command in the name position reported
// by the parser. All commands within this name share the probe budget.
func (in *commandInput) nestedMask(at int) string {
	budget := in.commandBudget
	if budget == nil {
		remaining := 32
		budget = &remaining
	}
	src := in.source.String()
	start := nameOperand(src, at)
	quoted := strings.HasPrefix(src[start:], "${") &&
		strings.Contains(src[start:min(len(src), start+4096)], "'") && in.nestedQuoted(at)
	end := in.operandEnd(start, budget, quoted)
	if end == 0 {
		return ""
	}
	mask := in.source.String()[at:end]
	if n := strings.Count(mask, "\n"); n != 0 {
		// Leave at least one identifier byte before the
		// continuations and preserve the final line's column.
		if strings.LastIndexByte(mask, '\n') < 2*n {
			return ""
		}
		if in.commandLines == nil {
			in.commandLines = make(map[int]int)
		}
		in.commandLines[at] = n
	}
	return mask
}

// Replace the rejected expansion with a simple default at the same
// offset. The recovered syntax tree distinguishes outer double quotes
// from completed quotes and quotes outside a command substitution.
func (in *commandInput) nestedQuoted(at int) bool {
	src := in.source.String()
	if at >= 3 && src[at-3:at] == "${#" {
		at--
	}
	if at < 2 || src[at-2:at] != "${" {
		return false
	}
	prefix := src[:at]
	if len(in.replayed) >= at {
		prefix = in.replayed[:at]
	}
	if !strings.Contains(prefix, `"`) {
		return false
	}
	f, err := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(prefix+"x:-v}"), "")
	if err != nil {
		return false
	}
	quoted := false
	visitQuotedDefaults(f.Stmts, func(p *syntax.ParamExp) {
		if int(p.Pos().Offset()) == at-2 {
			quoted = true
		}
	})
	return quoted
}

func (in *commandInput) operandEnd(start int, budget *int, outerQuoted bool) int {
	src := in.source.String()
	// Inner quotes enclose exactly one substitution. The surrounding
	// expansion still controls its own field splitting and operators.
	quoted := strings.HasPrefix(src[start:], "\"$")
	if quoted {
		start++
	}
	var end int
	switch {
	case strings.HasPrefix(src[start:], "$("):
		end = in.commandEnd(start, budget)
	case strings.HasPrefix(src[start:], "$"+"{"):
		end = in.parameterEnd(start, budget, outerQuoted || quoted)
	}
	if end == 0 {
		return 0
	}
	src = in.source.String()
	if quoted {
		if end >= len(src) || src[end] != '"' {
			return 0
		}
		end++
	}
	if !operandSuffix(src, end) {
		return 0
	}
	return end
}

func operandSuffix(src string, end int) bool {
	return end < len(src) && strings.ContainsRune("}[:#%/+-?", rune(src[end]))
}

func (in *commandInput) parameterEnd(start int, budget *int, outerQuoted bool) int {
	src := in.source.String()
	depth, flagEnd, operand := 0, 0, -1
	for i := start; i < len(src) && i-start < 4096; i++ {
		switch src[i] {
		case '{':
			if src[i-1] != '$' {
				return 0
			}
			// Recognized flag arguments may contain escapes.
			// Still inspect every byte for unsafe nested syntax.
			flagEnd = i + 1 + len(flagPrefix(src[i+1:]))
			// An invalid flag delimiter must not become a pattern escape.
			if flagEnd == i+1 && strings.HasPrefix(src[i+1:], "(") {
				return 0
			}
			operand = flagEnd
			if operand < len(src) && src[operand] == '#' {
				operand++
			}
			depth++
			if depth > 16 {
				return 0
			}
			// A default word may contain a quoted closing brace or
			// another substitution. Let the word parser find its end.
			if end := in.defaultEnd(i-1, operand, depth, budget, outerQuoted); end != 0 {
				if depth == 1 {
					return end
				}
				depth--
				i = end - 1
			}
		case '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		case '\\':
			if i >= flagEnd {
				// Only consume escapes that cannot change the nesting
				// depth or conceal quotes, operators or a substitution.
				if i+1 < len(src) && strings.ContainsRune("\\\\[]*?.:%#=", rune(src[i+1])) {
					i++
					continue
				}
				return 0
			}
		case '\n', '\r', '\'', 96, ';', '|', '&', '<', '>':
			return 0
		case '$', '"':
			if src[i] == '"' && !strings.HasPrefix(src[i:], "\"$(") {
				return 0
			}
			if src[i] == '"' || strings.HasPrefix(src[i:], "$(") {
				// Only skip an exact command node at the start of a
				// name. Defaults are handled separately above.
				if i != operand {
					return 0
				}
				end := in.operandEnd(i, budget, outerQuoted)
				if end == 0 {
					return 0
				}
				src = in.source.String()
				i = end - 1
			}
		}
	}
	return 0
}

// Probe only the original source. Parsing never runs a default word.
// Match the entire parameter, including its operator, before skipping
// any bytes that could change the surrounding expression's structure.
func (in *commandInput) defaultEnd(start, operand, depth int, budget *int, outerQuoted bool) int {
	src := in.source.String()
	word := operand
	for word < len(src) && word-start < 4096 && (src[word] == '_' || src[word] >= 'a' && src[word] <= 'z' || src[word] >= 'A' && src[word] <= 'Z' || src[word] >= '0' && src[word] <= '9') {
		word++
	}
	if word < len(src) && src[word] == ':' {
		word++
	}
	if word >= len(src) || !strings.ContainsRune("-+=?", rune(src[word])) {
		return 0
	}
	for i := word + 1; i < len(src) && i-start < 4096 && *budget > 0; i++ {
		switch src[i] {
		case '\n', '\r':
			return 0
		case '}':
			raw := src[start : i+1]
			if strings.Count(raw, "$"+"{")+depth-1 > 16 {
				return 0
			}
			wantEnd := len("print ") + len(raw)
			if outerQuoted {
				raw = `"` + raw + `"`
				wantEnd++
			}
			stmts, err := in.probeOperand(raw, budget)
			if err != nil {
				continue
			}
			p, err := singleParameter(stmts, outerQuoted)
			if err != nil || !defaultOperator(p.Exp) || int(p.End().Offset()) != wantEnd {
				return 0
			}
			if p.Exp.Word != nil {
				for _, part := range p.Exp.Word.Parts {
					if lit, ok := part.(*syntax.Lit); ok && !validDefaultLiteral(lit.Value) {
						return 0
					}
				}
			}
			return i + 1
		}
	}
	return 0
}

// The parser has already located the word's closing brace. Only skip
// escapes within a single literal. Leave a trailing backslash pair to
// the ordinary scanner so it cannot hide a following substitution.
func validDefaultLiteral(value string) bool {
	groups := 0
	alternation := false
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case '\\':
			i++
			if i == len(value) || value[i] == '\\' && i+1 == len(value) {
				return false
			}
		case '(':
			groups++
		case ')':
			if groups > 0 {
				groups--
			}
		case '|':
			alternation = true
			if groups == 0 {
				return false
			}
		case ';', '&', '<', '>':
			return false
		}
	}
	return !alternation || groups == 0
}

// A command in the name position may have its own parentheses, quotes
// and braces. Only accept an exact command node, never an arithmetic
// expression or the command's output. Leave the suffix to the outer
// parser. Bound both the source size and the number of tentative parses.
func (in *commandInput) commandEnd(start int, budget *int) int {
	const limit = 4096
	for i, attempts := start+2, 0; attempts < 16 && *budget > 0; {
		src := in.source.String()
		end := min(len(src), start+limit)
		for ; i < end && attempts < 16; i++ {
			if src[i] != ')' {
				continue
			}
			attempts++
			if err := in.probeCommand(src[start:i+1], budget); err != nil {
				continue
			}
			// Once the command is complete, never consume a later
			// line in search of a more convenient closing delimiter.
			return i + 1
		}
		// Only a genuinely unfinished command can request more input.
		if in.next == nil || end-start >= limit || attempts == 16 || *budget <= 1 {
			break
		}
		if err := in.probeCommand(src[start:], budget); !syntax.IsIncomplete(err) || in.readLine() != nil {
			break
		}
	}
	return 0
}

// Use the native grammar for the command body as it can contain Zsh
// parameters. Never pass the interactive reader to a tentative parse.
func (in *commandInput) probeCommand(raw string, budget *int) error {
	stmts, err := in.probeOperand(raw, budget)
	if err != nil {
		return err
	}
	_, err = singleCommand(stmts, raw)
	return err
}

func (in *commandInput) probeOperand(raw string, budget *int) ([]*syntax.Stmt, error) {
	if *budget <= 0 {
		return nil, errors.New("command nesting limit")
	}
	*budget--
	sub := &commandInput{commandBudget: budget, parseGrammar: in.parseGrammar}
	sub.source.WriteString("print " + raw)
	sub.rest = sub.parserLine(sub.source.String()) + "\n"
	stmts, _, err := parseShell(sub, false, false)
	return stmts, err
}

// Parse only the original source token. Never feed an expansion result
// back to the parser. Keep the distinction between an array of one and
// a single scalar so that an outer length or subscript is unambiguous.
type nestedResult struct {
	patterns []defaultPattern
	array    bool
	assoc    *expand.Variable
}

func nestedValue(cfg *expand.Config, src string, quoted bool, result *nestedResult) (expand.Variable, error) {
	// Restore the surrounding double quotes when parsing the original
	// token. Apostrophes in a quoted default are literal, while quotes
	// inside its command substitutions keep their own meaning.
	if quoted {
		src = `"` + src + `"`
	}
	stmts, _, err := parseCommand("print "+src, func() (string, error) { return "", io.EOF })
	if err != nil {
		return expand.Variable{}, errors.New("invalid nested parameter")
	}
	p, err := singleParameter(stmts, quoted)
	if err != nil {
		return expand.Variable{}, err
	}
	return expandNestedParam(cfg, p, quoted, result)
}

func expandNestedParam(cfg *expand.Config, p *syntax.ParamExp, quoted bool, result *nestedResult) (expand.Variable, error) {
	values, _, handled, err := arrayParam(cfg, p, nil, quoted, true, result)
	if err != nil {
		return expand.Variable{}, err
	}
	if !handled {
		return expand.Variable{}, errors.New("invalid nested parameter")
	}
	if result.assoc != nil {
		return *result.assoc, nil
	}
	if result.array || len(values) > 1 {
		return expand.Variable{Set: true, Kind: expand.Indexed, List: values}, nil
	}
	return shellString(strings.Join(values, "")), nil
}

func singleParameter(stmts []*syntax.Stmt, quoted bool) (*syntax.ParamExp, error) {
	invalid := errors.New("bad substitution")
	if len(stmts) != 1 || len(stmts[0].Redirs) != 0 {
		return nil, invalid
	}
	call, ok := stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) != 2 || len(call.Args[1].Parts) != 1 {
		return nil, invalid
	}
	part := call.Args[1].Parts[0]
	if quoted {
		q, ok := part.(*syntax.DblQuoted)
		if !ok || q.Dollar || len(q.Parts) != 1 {
			return nil, invalid
		}
		part = q.Parts[0]
	}
	p, ok := part.(*syntax.ParamExp)
	if !ok {
		return nil, invalid
	}
	return p, nil
}

// Like nestedValue, accept only one expression from the original source.
// This input never contains the output of the substitution.
func flaggedCommand(src string) (*syntax.CmdSubst, error) {
	stmts, _, err := parseCommand("print "+src, func() (string, error) { return "", io.EOF })
	if err != nil {
		return nil, err
	}
	return singleCommand(stmts, src)
}

func singleCommand(stmts []*syntax.Stmt, src string) (*syntax.CmdSubst, error) {
	invalid := errors.New("invalid flagged command substitution")
	if len(stmts) != 1 || len(stmts[0].Redirs) != 0 {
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
