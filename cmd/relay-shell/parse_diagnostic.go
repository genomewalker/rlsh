package main

import (
	"errors"
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Keep the parser's source for diagnostics. A -c string may have already
// consumed complete lines, and the parser normalizes compact groups.
type inputParseError struct {
	error
	src  string
	base int
}

func (e inputParseError) Unwrap() error { return e.error }

func (m *machine) commandParseError(command string, err error) error {
	var e inputParseError
	if !errors.As(err, &e) {
		return err
	}
	src := e.src
	if strings.HasSuffix(command, "\n") {
		src += "\n"
	}
	var msg string
	if pe, ok := e.error.(syntax.ParseError); ok {
		if op := unexpectedOperator(src, pe); op != "" {
			m.sourceLine = m.sourceBase + e.base + int(pe.Pos.Line())
			msg = fmt.Sprintf("parse error near `%s'", op)
		}
	}
	if msg == "" {
		msg = parseDiagnostic(src, e.error)
		if msg == "" {
			return err
		}
		m.sourceLine = m.sourceBase + 1 + strings.Count(command, "\n")
	}
	m.reportCommandError("", errors.New(msg))
	return exitStatus(1)
}

func unexpectedOperator(src string, e syntax.ParseError) string {
	op, why, _ := strings.Cut(e.Text, " ")
	pos := int(e.Pos.Offset())
	if pos >= len(src) || !strings.HasPrefix(src[pos:], op) {
		return ""
	}
	switch why {
	case "can only be used in a case clause", "can only immediately follow a statement":
		switch op {
		case ";;&":
			return ";;"
		case ";;", ";|", ";&", "&&", "||", "|", "&":
			return op
		}
	case "must be followed by a word":
		tail := strings.TrimLeft(src[pos+len(op):], " \t")
		if strings.HasPrefix(tail, ";") {
			if len(tail) > 1 && strings.ContainsRune(";&|", rune(tail[1])) {
				return tail[:2]
			}
			return ";"
		}
	}
	return ""
}

func parseDiagnostic(src string, err error) string {
	if lang, ok := err.(syntax.LangError); ok {
		if lang.Feature == `"${ stmts;}"` && strings.HasSuffix(strings.TrimSpace(src), "${") {
			return "closing brace expected"
		}
		return ""
	}
	e, ok := err.(syntax.ParseError)
	if !ok {
		return ""
	}
	pos := int(e.Pos.Offset())
	if pos >= len(src) {
		return ""
	}
	// Operators at the end of an unfinished parameter can trigger
	// arithmetic or subscript errors before the closing brace is read.
	if start := strings.LastIndex(src[:pos], "${"); start >= 0 && !strings.Contains(src[start:], "}") {
		switch e.Text {
		case "cannot combine multiple parameter expansion operators", ": must be followed by an expression", "[ must be followed by an expression":
			return "closing brace expected"
		}
	}

	const quote = "reached EOF without closing quote "
	var token string
	switch {
	case e.Text == `"}" can only be used to close a block`, e.Text == ") can only be used to close a subshell":
		token = src[pos : pos+1]
	case e.Text == `"else" can only be used in an if`, e.Text == `"elif" can only be used in an if`,
		e.Text == `"do" can only be used in a loop`, e.Text == `"esac" can only be used to end a case`,
		e.Text == `"then" can only be used in an if`, e.Text == `"fi" can only be used to end an if`, e.Text == `"done" can only be used to end a loop`:
		token, _, _ = strings.Cut(e.Text[1:], `"`)
	case strings.HasPrefix(e.Text, quote):
		return "unmatched " + strings.TrimPrefix(e.Text, quote)
	case e.Text == "reached EOF without matching ${ with }", e.Text == "not a valid parameter expansion operator: Newl":
		return "closing brace expected"
	case e.Text == "reached EOF without matching ( with )" && strings.HasPrefix(src[pos:], "$("):
		token = src[pos:]
	case e.Text == "reached EOF without matching { with }", e.Text == `if statement must end with "fi"`:
		var missing bool
		token, missing = groupErrorToken(src)
		if missing {
			return "closing brace expected"
		}
	case strings.HasSuffix(e.Text, " must be followed by a statement"), strings.HasSuffix(e.Text, " must be followed by a word"), e.Text == "; can only immediately follow a statement":
		op, _, _ := strings.Cut(e.Text, " ")
		if pos+len(op) > len(src) || !strings.HasPrefix(src[pos:], op) {
			return ""
		}
		tail := strings.TrimLeft(src[pos+len(op):], " \t")
		if strings.HasSuffix(e.Text, " must be followed by a statement") {
			token = missingStatementToken(src, pos+len(op), op)
		} else if tail == "" {
			token = op
		} else if tail[0] == '#' || strings.TrimSpace(tail) == "" {
			token = "\\n"
		}
	}
	if token == "" {
		return ""
	}
	token, _, _ = strings.Cut(strings.ReplaceAll(token, "\\\n", ""), "\n")
	if len(token) >= 20 {
		token = token[:20] + "..."
	}
	return fmt.Sprintf("parse error near `%s'", token)
}

// Use recovered spans only for display. In particular, keep quoted words
// and nested substitutions intact, without expanding or executing them.
func groupErrorToken(src string) (string, bool) {
	line := strings.TrimRight(src, " \t")
	list, _ := probeGroups(src)
	var token string
	missing := false
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch x := n.(type) {
			case *syntax.ParamExp:
				if !x.Short && x.Rbrace.IsRecovered() {
					missing = true
				}
			case *syntax.CallExpr:
				// The internal process substitution around an anonymous
				// body is not part of the user's source.
				if anonymousBody(x.Args) != nil && int(x.Args[1].End().Offset()) == len(line) {
					token = "}"
					return false
				}
			case *syntax.Word:
				if len(x.Parts) == 0 {
					break
				}
				a, b := int(x.Pos().Offset()), int(x.End().Offset())
				if a < b && b == len(line) {
					token = line[a:b]
				}
			case *syntax.Assign:
				if x.Name != nil && !x.Naked && x.Array == nil && int(x.End().Offset()) == len(line) {
					a := int(x.Pos().Offset())
					if a < len(line) {
						token, _, _ = strings.Cut(line[a:], "=")
						return false
					}
				}
			case *syntax.ArithmCmd:
				a, b := int(x.Left.Offset())+2, int(x.Right.Offset())
				if a <= b && b+2 == len(line) {
					token = line[a:b]
				}
			}
			return true
		})
	}
	if token == "" && line != "" {
		if strings.HasSuffix(line, "\n") || trailingComment(line) {
			token = "\\n"
		} else if strings.HasSuffix(line, "]]") {
			token = "]]"
		} else if strings.ContainsRune(";}&){\\", rune(line[len(line)-1])) {
			token = line[len(line)-1:]
		} else {
			token = "\\n"
		}
	}
	return token, missing
}

// A comment can end with punctuation that looks like a group delimiter.
func trailingComment(src string) bool {
	if !strings.Contains(src[strings.LastIndexByte(src, '\n')+1:], "#") {
		return false
	}
	f, _ := syntax.NewParser(syntax.KeepComments(true), syntax.RecoverErrors(64)).Parse(strings.NewReader(src), "")
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		if c, ok := n.(*syntax.Comment); ok && int(c.End().Offset()) == len(src) {
			found = true
		}
		return !found
	})
	return found
}

// A missing pipeline operand may follow multiple continuation lines.
// Match the last separator at EOF or the token blocking the operand.
func missingStatementToken(src string, i int, op string) string {
	for {
		next := skipListSpace(src, i)
		if next == len(src) {
			if strings.TrimLeft(src[i:], " \t") != "" {
				return "\\n"
			}
			return op
		}
		tail := src[next:]
		for _, bad := range []string{";;", ";&", ";|", "&&", "||", "|", "&", ")"} {
			if strings.HasPrefix(tail, bad) {
				return bad
			}
		}
		if tail[0] != ';' {
			return ""
		}
		i, op = next+1, ";"
	}
}
