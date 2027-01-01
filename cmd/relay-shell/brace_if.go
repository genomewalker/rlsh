package main

import (
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// A brace branch is an alternative to then. Confirm that the parser
// places the inserted keyword on a real conditional before reading a
// continuation or interpreting any of the following words as branches.
func prepareBraceIf(src string, at int, next func() (string, error), newline *bool, grammar parseGrammar) (string, bool, error) {
	if !strings.Contains(src[:at], "if") {
		return "", false, nil
	}
	if grammar.braceBudget == nil {
		budget := 64
		grammar.braceBudget = &budget
	}
	if *grammar.braceBudget == 0 {
		return "", false, nil
	}
	*grammar.braceBudget--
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
	block, tail, ok, problem := ifBlock(src[:at], src[at:], next, grammar)
	if !ok {
		return "", false, problem
	}
	head += block + "; "
	rest := strings.TrimLeft(tail, " \t")
	switch {
	case listKeyword(rest, "fi"), listKeyword(rest, "elif"):
		return head + rest, true, nil
	case listKeyword(rest, "else"):
		// Newlines and comments after else still belong to this
		// branch. Read through them before deciding whether a real
		// fi is required. Preserve the lines for source positions.
		start := skipListSpace(rest, 4)
		for start == len(rest) && next != nil {
			line, err := next()
			if err != nil {
				if err != io.EOF {
					return "", false, err
				}
				return "", false, unfinishedBranch(rest)
			}
			rest += "\n" + line
			start = skipListSpace(rest, start)
		}
		body := rest[start:]
		if !strings.HasPrefix(body, "{") {
			return head + rest, true, nil
		}
		alt, suffix, ok, problem := ifBlock(head+rest[:start], body, next, grammar)
		if !ok {
			return "", false, problem
		}
		// The else block ends the whole conditional. A following
		// keyword cannot double as the enclosing list's terminator.
		after := strings.TrimLeft(suffix, " \t")
		if after != "" && !strings.ContainsAny(after[:1], ";\n&|<>#)}") {
			return "", false, conditionNear(head+rest[:start]+alt, len(head)+start+len(alt), braceWord(after))
		}
		return head + rest[:start] + alt + "; fi" + suffix, true, nil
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
func ifBlock(prefix, src string, next func() (string, error), grammar parseGrammar) (string, string, bool, error) {
	for {
		s := grammar.compactGroups("", src)
		list, err := probeGroups(grammar.probeText(s))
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
				return "", "", false, nil
			}
			// A recovered for can absorb the branch's closing brace
			// into its body. Finish just that loop before looking again.
			var loop *syntax.ForClause
			if !grammar.disabled["for"] && *grammar.braceBudget > 0 {
				syntax.Walk(block, func(n syntax.Node) bool {
					if f, ok := n.(*syntax.ForClause); ok && f.DoPos.IsRecovered() {
						loop = f
					}
					return loop == nil
				})
			}
			if loop != nil {
				if grammar.noShortLoops {
					return "", "", false, disabledForBody(s, syntax.ParseError{Pos: loop.ForPos, Text: forBodyError})
				}
				*grammar.braceBudget--
				if revised, changed := wrapForBody(s, int(loop.ForPos.Offset()), next, false, nil, nil, grammar); changed {
					src = revised
					continue
				}
				return "", "", false, nil
			}
			if block.Rbrace.IsValid() && !block.Rbrace.IsRecovered() {
				end := int(block.Rbrace.Offset()) + 1
				if end <= len(s) && s[end-1] == '}' {
					if e, ok := err.(syntax.ParseError); ok && int(e.Pos.Offset()) < end && misplacedBranchWord(e) != "" {
						return "", "", false, conditionNear(prefix+s, len(prefix)+int(e.Pos.Offset()), misplacedBranchWord(e))
					}
					return s[:end], s[end:], true, nil
				}
			}
		}
		// A nested short form can hide the closing brace. Resolve the
		// rejected header with the same options as the enclosing input,
		// then look for the delimiter again in the complete source.
		if e, ok := err.(syntax.ParseError); ok && *grammar.braceBudget > 0 {
			at := int(e.Pos.Offset())
			var revised string
			var changed bool
			switch e.Text {
			case statementSeparatorError:
				if at < len(s) && s[at] == '{' && !shortWhileHeader(s[:at], grammar.disabled) {
					var problem error
					revised, changed, problem = prepareBraceIf(s, at, next, nil, grammar)
					if problem != nil {
						return "", "", false, problem
					}
				} else if grammar.noShortLoops && at < len(s) && s[at] != '{' {
					return "", "", false, loopToken(s, at, diagnosticWord(s[at:]))
				} else {
					*grammar.braceBudget--
					revised, changed = prepareShortCondition(s, &e, next, nil, grammar)
				}
			case forHeaderError, forBodyError:
				if !grammar.disabled["for"] {
					*grammar.braceBudget--
					revised, changed = prepareShortFor(s, &e, next, nil, grammar)
				}
			}
			if changed {
				src = revised
				continue
			}
			// A misplaced keyword inside a branch belongs to the
			// block, even if recovery could not produce a block node.
			if word := misplacedBranchWord(e); word != "" && at < len(s) {
				return "", "", false, conditionNear(prefix+s, len(prefix)+at, word)
			}
		}
		if next == nil || err != nil && !syntax.IsIncomplete(err) {
			return "", "", false, nil
		}
		line, problem := next()
		if problem == io.EOF {
			return "", "", false, unfinishedBranch(src)
		}
		if problem != nil {
			return "", "", false, problem
		}
		src += "\n" + line
	}
}

// Reuse the end-of-input diagnostic so a physical trailing newline
// is distinguished from the delimiter supplied by the parser.
func unfinishedBranch(src string) error {
	token, missing := groupErrorToken(src)
	if missing {
		return syntax.ParseError{Pos: conditionPos(src, len(src)), Text: missingOperandEOFPref + "closing brace expected"}
	}
	if strings.TrimSpace(src) == "else" && !strings.Contains(src, "\n") {
		token = "else"
	}
	return syntax.ParseError{Pos: conditionPos(src, len(src)), Text: unfinishedInput + token}
}
