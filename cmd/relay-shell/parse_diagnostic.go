package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Keep the parser's source for diagnostics. A -c string may have already
// consumed complete lines, and the parser normalizes compact groups.
type inputParseError struct {
	error
	src            string
	base           int
	closedDocument bool
}

func (e inputParseError) Unwrap() error { return e.error }

// A misplaced reserved word or closer has a diagnostic at the
// offending token, independent of the following physical line.
func misplacedToken(pe syntax.ParseError) bool {
	if op, ok := strings.CutSuffix(pe.Text, " must be followed by a statement"); ok {
		return op == "|" || op == "|&" || op == "&&" || op == "||"
	}
	return strings.Contains(pe.Text, " can only be used to ") ||
		strings.Contains(pe.Text, " can only be used in ") ||
		pe.Text == "a command can only contain words and redirects; encountered )" ||
		pe.Text == "statements must be separated by &, ; or a newline"
}

// Never resume inside a pending document, substitution or unfinished
// compound command. For a stray token the prefix must parse on its own.
// These probes have no continuation reader and cannot consume stdin.
func (e inputParseError) canResumeStdin(noShortLoops bool) bool {
	if e.closedDocument {
		return true
	}
	pe, ok := e.error.(syntax.ParseError)
	if !ok || strings.Contains(e.src, "<<") {
		return false
	}
	complete := func(prefix string) bool {
		_, _, err := parseCommand(prefix, func() (string, error) { return "", io.EOF })
		return err == nil
	}
	at := int(pe.Pos.Offset())
	switch {
	case noShortLoops && (pe.Text == statementSeparatorError || strings.HasPrefix(pe.Text, loopTokenError)):
		// A disabled short form can fail in the middle of a compound
		// statement. Resume only if the entire unit parses with the
		// default grammar, without consuming another line.
		return complete(e.src)
	case misplacedToken(pe):
		if op, ok := thenTerminator(e.src, pe); ok {
			// Only a standalone fi that closes the entire failed unit
			// lets stdin resume. Never run possible body lines.
			tail := e.src[at+len(op):]
			i, word := caseFollower(tail, op)
			return i >= 0 && word == "fi" && strings.TrimSpace(tail[i:]) == "fi" && complete(e.src[:at]+"; fi")
		}
		if at >= len(e.src) || parseDiagnostic(e.src, pe) == "" {
			return false
		}
		if op, ok := strings.CutSuffix(pe.Text, " must be followed by a statement"); ok {
			tail := strings.TrimLeft(e.src[at+len(op):], " \t")
			if tail == "" || !strings.ContainsAny(tail[:1], "|&)") {
				return false
			}
		}
		return at == 0 || complete(e.src[:at])
	case pe.Text == unmatchedTestClose || strings.HasPrefix(pe.Text, missingComparisonPrefix):
		// Limit test recovery to a single, closed condition with
		// no nested expansions, quoting or continuation lines.
		if strings.HasPrefix(e.src, "[[ ") {
			body, _, closed := strings.Cut(e.src[3:], "]]")
			return closed && !strings.ContainsAny(body, "\n\\$`'\"[]")
		}
		// After a braced else, offsets refer to the rewritten if.
		// Validate the original block through its last closing brace.
		if strings.HasPrefix(e.src, "if ") && strings.HasPrefix(pe.Text, missingComparisonPrefix+"parse error near ") {
			end := strings.LastIndexByte(e.src, '}') + 1
			if end > 0 && end < len(e.src) {
				return complete(e.src[:end])
			}
		}
	}
	return false
}

// Use only the failed input unit for diagnostics. A stream can still
// be open, and subsequent file commands do not belong to this parse.
func (m *machine) scriptParseError(err error, file string, newline bool) error {
	var e inputParseError
	if !errors.As(err, &e) {
		return err
	}
	pe, ok := e.error.(syntax.ParseError)
	doc, _ := heredocDiagnostic(e.src, pe, 1, 0)
	if !ok || !(doc != "" || pe.Text == `if statement must end with "fi"` || misplacedToken(pe) || strings.HasPrefix(pe.Text, loopTokenError) || strings.HasPrefix(pe.Text, emptyGroupPrefix) || isTestExpressionError(pe) || isTestOperatorError(pe) ||
		strings.HasPrefix(pe.Text, missingComparisonPrefix) ||
		strings.HasPrefix(pe.Text, missingOperandEOFPref) ||
		strings.HasPrefix(pe.Text, unfinishedInput) ||
		strings.HasPrefix(pe.Text, substitutionCloser)) {
		return err
	}
	// A scanner strips the delimiter. File input may also have an
	// empty final line already consumed as part of the expression.
	src := e.src
	if newline || strings.Count(file, "\n") > e.base+strings.Count(src, "\n") {
		src += "\n"
	}
	diag := machine{sourceName: m.sourceName, sourceBase: e.base, stdinScript: m.stdinScript}
	e.base = 0
	return diag.commandParseError(src, e)
}

func (m *machine) commandParseError(command string, err error) error {
	var e inputParseError
	if !errors.As(err, &e) {
		return err
	}
	e.src = m.restoreCommandText(e.src)
	if pe, ok := e.error.(syntax.ParseError); ok {
		pe.Text = m.restoreCommandText(pe.Text)
		e.error = pe
	}
	src := e.src
	if strings.HasSuffix(command, "\n") {
		src += "\n"
	}
	lastLine := m.sourceBase + 1 + strings.Count(command, "\n")
	var msg string
	if pe, ok := e.error.(syntax.ParseError); ok {
		if token, ok := strings.CutPrefix(pe.Text, loopTokenError); ok {
			m.sourceLine = m.sourceBase + e.base + int(pe.Pos.Line())
			if token == ")" && strings.HasSuffix(command, "\n") && strings.HasSuffix(strings.TrimSpace(e.src), ")") {
				token = `\n`
				m.sourceLine = lastLine
			}
			return m.reportParseContext(src, pe, nearToken(token), lastLine)
		}
		if token, ok := strings.CutPrefix(pe.Text, emptyGroupPrefix); ok {
			m.sourceLine = 0
			if token == "body" {
				m.sourceLine = m.sourceBase + e.base + int(pe.Pos.Line())
				token = ")"
			}
			m.reportCommandError("", errors.New(nearToken(token)))
			return exitStatus(1)
		}
		if context, ok := strings.CutPrefix(pe.Text, substitutionCloser); ok {
			m.sourceLine = m.sourceBase + e.base + int(pe.Pos.Line())
			m.reportCommandError("", errors.New(nearToken("]]")))
			m.sourceLine = lastLine
			m.reportCommandError("", errors.New(context))
			return exitStatus(1)
		}
		if token, ok := strings.CutPrefix(pe.Text, unfinishedInput); ok {
			m.sourceLine = lastLine
			if strings.HasSuffix(command, "\n") && !strings.HasSuffix(command, "\\\n") {
				token = "\\n"
			}
			return m.reportParseContext(src, pe, nearToken(token), lastLine)
		}
		if msg, ok := strings.CutPrefix(pe.Text, missingOperandEOFPref); ok {
			m.sourceLine = lastLine
			m.reportCommandError("", errors.New(msg))
			return exitStatus(1)
		}
		if strings.HasPrefix(pe.Text, missingComparisonPrefix) {
			m.sourceLine = m.sourceBase + e.base + int(pe.Pos.Line())
			m.testFunctionLine(src, pe)
			msg = strings.TrimPrefix(pe.Text, missingComparisonPrefix)
			return m.reportParseContext(src, pe, msg, lastLine)
		}
		if msg, line := heredocDiagnostic(e.src, pe, lastLine, m.sourceBase+e.base); msg != "" {
			m.sourceLine = line
			m.reportCommandError("", errors.New(msg))
			return exitStatus(1)
		}
		if pe.Text == forHeaderError && int(pe.Pos.Offset())+3 <= len(src) {
			tail := strings.TrimLeft(src[int(pe.Pos.Offset())+3:], " \t")
			if i := strings.IndexByte(tail, '('); i > 0 {
				head, rest := tail[:i], tail[i:]
				switch {
				case strings.HasPrefix(rest, "()") && listKeyword(strings.TrimLeft(rest[2:], " \t;"), "do"):
					m.sourceLine = 0
					msg = "parse error near `do'"
				case strings.HasPrefix(rest, "(("):
					if _, end, ok := strings.Cut(rest, "))"); ok {
						if tok := diagnosticWord(strings.TrimLeft(end, " \t")); tok != "" {
							m.sourceLine = lastLine
							msg = fmt.Sprintf("parse error near `%s'", tok)
						}
					}
				case namePattern.MatchString(head):
					if word, _, ok := strings.Cut(tail, ")"); ok {
						m.sourceLine = lastLine
						msg = fmt.Sprintf("parse error near `%s)'", word)
					}
				}
			}
		}
		// A dangling redirect can fail before the parser reads the
		// line following its operand. Preserve that newline for display.
		if strings.HasSuffix(pe.Text, " must be followed by a word") && lastLine > m.sourceBase+e.base+1+strings.Count(src, "\n") {
			src += "\n"
		}
		if isTestExpressionError(pe) || isTestOperatorError(pe) {
			// A -c string may have unread lines after the failed test.
			// Only inspect supplied text, never pull more from a stream.
			if rest := strings.SplitN(command, "\n", e.base+1); len(rest) > e.base {
				if full := strings.TrimLeft(m.restoreCommandText(rest[e.base]), " \t"); strings.HasPrefix(full, e.src) {
					src = full
				}
			}
			if msg, line := invalidTestOperator(src, pe); msg != "" {
				m.sourceLine = m.sourceBase + e.base + line
				return m.reportParseContext(src, pe, msg, lastLine)
			}
			if msg, line := testExpressionDiagnostic(src, pe); msg != "" {
				m.sourceLine = m.sourceBase + e.base + line
				if strings.Contains(msg, "condition expected: ") {
					m.testFunctionLine(src, pe)
				}
				return m.reportParseContext(src, pe, msg, lastLine)
			}
		}
		if op := unexpectedOperator(src, pe); op != "" {
			m.sourceLine = m.sourceBase + e.base + int(pe.Pos.Line())
			if (pe.Text == loneNegation || pe.Text == "cannot negate a command multiple times") && int(pe.Pos.Offset()) < len(src) {
				tail := src[pe.Pos.Offset()+1:]
				m.sourceLine += strings.Count(tail[:len(tail)-len(negationTail(tail))], "\n")
			}
			// A then-list reads past a stray case terminator while
			// looking for a branch. Only inspect already supplied text.
			if _, branch := thenTerminator(src, pe); branch {
				full := src
				if lines := strings.SplitN(command, "\n", e.base+1); len(lines) > e.base {
					if rest := strings.TrimLeft(lines[e.base], " \t"); strings.HasPrefix(rest, e.src) {
						full = rest
					}
				}
				start := int(pe.Pos.Offset()) + len(op)
				tail := full[start:]
				if at, token := caseFollower(tail, op); token != "" {
					if at >= 0 {
						tail = tail[:at]
					}
					m.sourceLine += strings.Count(tail, "\n")
					return m.reportParseContext(src, pe, nearToken(token), lastLine)
				}
			}
			msg = fmt.Sprintf("parse error near `%s'", op)
		}
	}
	if msg == "" {
		msg = parseDiagnostic(src, e.error)
		if msg == "" {
			return err
		}
		m.sourceLine = lastLine
		// A misplaced closing keyword or bracket fails immediately,
		// even if more physical lines remain in the command string.
		if pe, ok := e.error.(syntax.ParseError); ok && misplacedToken(pe) && !(pe.Incomplete && msg == nearToken(`\n`)) {
			m.sourceLine = m.sourceBase + e.base + int(pe.Pos.Line())
		}
	}
	if pe, ok := e.error.(syntax.ParseError); ok {
		// The parser may stop before reading the next physical line.
		if lastLine > m.sourceBase+e.base+1+strings.Count(src, "\n") && strings.Contains(src, "$(") {
			lines := strings.Split(command, "\n")
			src = e.src + "\n" + strings.Join(lines[e.base+1+strings.Count(e.src, "\n"):], "\n")
		}
		return m.reportParseContext(src, pe, msg, lastLine)
	}
	m.reportCommandError("", errors.New(msg))
	return exitStatus(1)
}

func (m *machine) testFunctionLine(src string, pe syntax.ParseError) {
	// Function bodies have their own line numbering. A syntax
	// error on the declaration line has no line number in Zsh.
	at := int(pe.Pos.Offset())
	if at <= len(src) && strings.Contains(src[:at], "{") {
		f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(testDiagnosticPrefix(src[:at], pe)), "")
		syntax.Walk(f, func(n syntax.Node) bool {
			if fn, ok := n.(*syntax.FuncDecl); ok && fn.Pos().Offset() < pe.Pos.Offset() && (fn.End().IsRecovered() || fn.End().Offset() >= pe.Pos.Offset()) {
				m.sourceLine = int(pe.Pos.Line()) - int(fn.Pos().Line())
			}
			return true
		})
	}
}

func (m *machine) reportParseContext(src string, pe syntax.ParseError, msg string, lastLine int) error {
	msg, context := substitutionDiagnostics(src, pe, msg)
	m.reportCommandError("", errors.New(msg))
	for i := len(context) - 1; i >= 0; i-- {
		m.sourceLine = lastLine
		m.reportCommandError("", errors.New(context[i]))
	}
	return exitStatus(1)
}

const missingTestExpr = "missing test expression after "
const unfinishedInput = "unfinished input after "

// Complete just the clause for a diagnostic parse. The parser sees
// the replayed spelling, while the error names the original last word.
// Never evaluate substitutions or ask the input for another line.
func (in *commandInput) lastTestToken(at int) string {
	src := in.source.String()
	if at >= len(src) || !strings.Contains(src[:at+1], "[") {
		return ""
	}
	suffix := "\n ]]"
	if src[at] == '(' {
		suffix = "\n ) ]]"
	}
	f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(in.testPrefix(len(src))+suffix), "")
	var token string
	syntax.Walk(f, func(n syntax.Node) bool {
		var term syntax.TestExpr
		switch x := n.(type) {
		case *syntax.TestClause:
			if int(x.Pos().Offset()) != at || int(x.Right.Offset()) != len(src)+2 {
				return true
			}
			term = x.X
		case *syntax.ParenTest:
			if int(x.Lparen.Offset()) != at || int(x.Rparen.Offset()) != len(src)+2 {
				return true
			}
			term = x.X
		default:
			return true
		}
		for {
			switch x := term.(type) {
			case *syntax.BinaryTest:
				term = x.Y
			case *syntax.UnaryTest:
				term = x.X
			case *syntax.ParenTest:
				token = testEOFToken(src, int(x.Rparen.Offset()), int(x.End().Offset()))
				return false
			case *syntax.Word:
				token = testEOFToken(src, int(x.Pos().Offset()), int(x.End().Offset()))
				return false
			default:
				return false
			}
		}
	})
	return token
}

func testEOFToken(src string, start, end int) string {
	// A trailing backslash can absorb the newline from the diagnostic suffix.
	if end == len(src)+1 && strings.HasSuffix(src, "\\") {
		end--
	}
	if start >= end || end > len(src) {
		return ""
	}
	if negationTail(src[end:]) != "" {
		return "\\n"
	}
	return src[start:end]
}

func isTestExpressionError(e syntax.ParseError) bool {
	return strings.HasPrefix(e.Text, missingTestExpr)
}

// Arithmetic expressions can fail with the very same parser message.
// Confirm an actual test node using the spelling accepted on replay.
func (in *commandInput) testExpressionError(e syntax.ParseError) syntax.ParseError {
	switch e.Text {
	case "[[ must be followed by an expression", "test clause requires at least one expression":
		e.Text = missingTestExpr + "[["
		return e
	case "reached EOF without matching [[ with ]]", "reached EOF without matching ( with )":
		if token := in.lastTestToken(int(e.Pos.Offset())); token != "" {
			e.Text = unfinishedInput + token
		}
		return e
	}
	// For an unmatched ) the parser points at [[. It has already
	// stopped on the offending physical line. Keep the opener offset
	// for substitution diagnostics and never request another line.
	if e.Text == unmatchedTestClose {
		line := 1 + strings.Count(in.source.String(), "\n")
		e.Pos = syntax.NewPos(e.Pos.Offset(), uint(line), e.Pos.Col())
		return e
	}
	op, ok := strings.CutSuffix(e.Text, " must be followed by an expression")
	if !ok || (op != "!" && op != "(" && op != "&&" && op != "||") {
		return e
	}
	at := int(e.Pos.Offset())
	end := at + len(op)
	src := in.source.String()
	if end <= len(src) && src[at:end] == op && strings.Contains(src[:at], "[[") {
		if _, found := probeTestOperator(in.testPrefix(end), at, op); found {
			e.Text = missingTestExpr + op
		}
	}
	return e
}

func testExpressionDiagnostic(src string, e syntax.ParseError) (string, int) {
	op, ok := strings.CutPrefix(e.Text, missingTestExpr)
	at := int(e.Pos.Offset())
	if !ok || at+len(op) > len(src) {
		return "", 0
	}
	// Zsh looks past a bare ]] for the next token, falling back
	// to the last token at EOF. Comments count as line breaks.
	tail := src[at+len(op):]
	// The test lexer keeps an adjacent empty group as one token.
	if op == "(" && strings.HasPrefix(tail, ")") {
		return nearToken("()"), int(e.Pos.Line())
	}
	last := op
	closed, logical := false, false
	for {
		tail = negationTail(tail)
		if tail == "" {
			break
		}
		if tail[0] == '#' || tail[0] == '\n' {
			_, tail, _ = strings.Cut(tail, "\n")
			last = "\\n"
			continue
		}
		if !closed && testEnd(tail) {
			closed = true
			last, tail = "]]", tail[2:]
			continue
		}
		token := diagnosticWord(tail)
		if token == "" {
			break
		}
		last = token
		if closed && (token == "&&" || token == "||") {
			logical = true
			tail = tail[2:]
			continue
		}
		// Zsh treats a logical continuation after ]] as more
		// condition terms. Scan words only, never expand them.
		if logical && strings.HasPrefix(tail, "((") {
			// Use the parser for the span, including nested parentheses.
			syntax.NewParser().Stmts(strings.NewReader(tail), func(st *syntax.Stmt) bool {
				if ar, ok := st.Cmd.(*syntax.ArithmCmd); ok && int(ar.End().Offset()) <= len(tail) {
					last = tail[:ar.End().Offset()]
				}
				return false
			})
			break
		}
		if logical && !strings.ContainsAny(token[:1], ";&|()<>") {
			start := len(src) - len(tail)
			end := start + len(token)
			next := skipListSpace(src, end)
			rest := src[next:]
			if rest == "" {
				break
			}
			if strings.HasPrefix(rest, "(") {
				return "parse error: condition expected: " + token, 1 + strings.Count(src[:next], "\n")
			}
			if strings.ContainsAny(rest[:1], ";&|()") {
				tail = rest
				continue
			}
			if loc := startsComparison.FindStringIndex(rest); loc != nil {
				rest = rest[loc[1]:]
				if arg := diagnosticWord(rest); arg != "" {
					last, tail = arg, rest[len(arg):]
					if testEnd(negationTail(tail)) {
						return "condition expected: " + token, 1 + strings.Count(src[:len(src)-len(tail)], "\n")
					}
					continue
				}
			}
			// Once a bare ]] was consumed above, another ]] is
			// an operand of the malformed condition.
			if word := diagnosticWord(rest); word != "" {
				if !testEnd(rest) && !(len(word) == 2 && strings.HasPrefix(word, "-")) {
					third := negationTail(rest[len(word):])
					if arg := diagnosticWord(third); arg != "" && testEnd(negationTail(third[len(arg):])) {
						return "condition expected: " + token, 1 + strings.Count(src[:len(src)-len(third)], "\n")
					}
				}
				return testWordDiagnostic(src, start, end, next, word)
			}
		}
		break
	}
	return nearToken(last), 1 + strings.Count(src[:len(src)-len(tail)], "\n")
}

// Complete the failed condition for a recovery parse only. This
// keeps its surrounding function and substitution nodes reachable.
func testDiagnosticPrefix(prefix string, e syntax.ParseError) string {
	if e.Text == unmatchedTestClose || strings.HasPrefix(e.Text, unfinishedInput) || e.Text == missingTestExpr+"[[" {
		return prefix
	}
	if isTestOperatorError(e) || e.Text == missingTestExpr+"&&" || e.Text == missingTestExpr+"||" {
		return prefix + " ]]"
	}
	if isTestExpressionError(e) {
		return prefix + " arg ]]"
	}
	if strings.HasPrefix(e.Text, missingComparisonPrefix) {
		if e.Text == missingComparisonPrefix+"condition expected: -" {
			prefix += " ]]"
		} else {
			prefix += " arg ]]"
		}
	}
	return prefix
}

// Recover only the prefix preceding the error. A complete parse can drop
// the failing statement, while a text search also finds literal or already
// closed substitutions. These nodes are used only for diagnostics.
func substitutionDiagnostics(src string, e syntax.ParseError, msg string) (string, []string) {
	pos := int(e.Pos.Offset())
	if pos > len(src) || !strings.Contains(src[:pos], "$(") {
		return msg, nil
	}
	prefix := src[:pos]
	// Complete the rejected parameter name so an open command
	// substitution and its enclosing quotes survive recovery.
	if msg == "unmatched '" && (strings.HasSuffix(prefix, "${") || strings.HasSuffix(prefix, "${#")) {
		prefix += "x}"
	}
	prefix = testDiagnosticPrefix(prefix, e)
	stmts, err := probeGroups(prefix)
	if err != nil {
		return msg, nil
	}
	var path []syntax.Node
	var context []string
	start, inner := -1, -1
	syntax.Walk(&syntax.File{Stmts: stmts}, func(n syntax.Node) bool {
		if n == nil {
			path = path[:len(path)-1]
			return true
		}
		path = append(path, n)
		sub, ok := n.(*syntax.CmdSubst)
		if !ok || !sub.Right.IsRecovered() || !sub.Left.IsValid() {
			return true
		}
		left := int(sub.Left.Offset())
		if left >= pos || !strings.HasPrefix(src[left:], "$(") {
			return true
		}
		// Walk out to the enclosing word. A quoted or braced expansion
		// reports its own missing delimiter as the parser unwinds.
		delimiter := ""
		for _, parent := range path[:len(path)-1] {
			switch x := parent.(type) {
			case *syntax.CmdSubst:
				delimiter = ""
			case *syntax.DblQuoted:
				if delimiter == "" {
					delimiter = `unmatched "`
				}
			case *syntax.ParamExp:
				if delimiter == "" {
					delimiter = "closing brace expected"
				}
			case *syntax.Assign, *syntax.Word:
				if start < 0 {
					start = int(x.Pos().Offset())
				}
			}
		}
		if delimiter != "" {
			context = append(context, delimiter)
		} else if inner < 0 && start >= 0 && start <= left {
			context = append(context, nearToken(src[start:]))
		}
		inner = left
		return true
	})
	if inner < 0 {
		return msg, nil
	}
	if strings.HasSuffix(e.Text, " must be followed by a word") {
		op, _, _ := strings.Cut(e.Text, " ")
		if strings.HasPrefix(src[pos:], op) && strings.HasPrefix(strings.TrimLeft(src[pos+len(op):], " \t"), "\n") {
			msg = nearToken("\\n")
		}
	}
	// An unfinished if consumes the closing parenthesis before looking
	// for the next word. Use the recovered close, even for nested groups.
	if e.Text == `if statement must end with "fi"` {
		full, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(src), "")
		syntax.Walk(full, func(n syntax.Node) bool {
			sub, ok := n.(*syntax.CmdSubst)
			if !ok || int(sub.Left.Offset()) != inner || sub.Right.IsRecovered() {
				return true
			}
			at := int(sub.Right.Offset())
			if at >= len(src) || src[at] != ')' {
				return true
			}
			tail := strings.TrimLeft(src[at+1:], " \t\n;")
			switch {
			case strings.HasPrefix(tail, `"`):
				msg = `unmatched "`
			case tail == "":
				msg = nearToken(")")
			default:
				if token := diagnosticWord(tail); token != "" {
					msg = nearToken(token)
				}
			}
			return true
		})
	}
	return msg, context
}

// A then-list treats a case terminator as a possible branch boundary.
// Confirm the operator itself, not a redirect followed by that operator.
func thenTerminator(src string, pe syntax.ParseError) (string, bool) {
	at := int(pe.Pos.Offset())
	if at+2 > len(src) || src[at] != ';' || !strings.Contains(src[:at], "then") {
		return "", false
	}
	op := unexpectedOperator(src, pe)
	if (op == ";;" || op == ";&" || op == ";|") && inThenList(src, pe) {
		return op, true
	}
	return "", false
}

// A negative index means only whitespace, comments or single
// semicolons remain. The next physical line still belongs to this error.
func caseFollower(tail, last string) (int, string) {
	i := 0
	for {
		at := skipListSpace(tail, i)
		if at == len(tail) {
			if strings.ContainsAny(tail[i:], "#\n") {
				last = `\n`
			}
			return -1, last
		}
		if tail[at] != ';' {
			return at, diagnosticWord(tail[at:])
		}
		if at+1 < len(tail) && strings.ContainsRune(";&|", rune(tail[at+1])) {
			return at, tail[at : at+2]
		}
		i, last = at+1, ";"
	}
}

func (e *inputParseError) readCaseFollower(next func() (string, error)) error {
	pe, ok := e.error.(syntax.ParseError)
	if !ok {
		return nil
	}
	op, ok := thenTerminator(e.src, pe)
	if !ok {
		return nil
	}
	var extra strings.Builder
	tail := e.src[int(pe.Pos.Offset())+len(op):]
	for {
		if at, _ := caseFollower(tail, op); at >= 0 {
			break
		}
		line, err := next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		extra.WriteByte('\n')
		extra.WriteString(line)
		tail = line
	}
	e.src += extra.String()
	return nil
}

func unexpectedOperator(src string, e syntax.ParseError) string {
	if op := invalidNegation(src, e); op != "" {
		return op
	}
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
		if strings.HasPrefix(tail, ")") {
			return ")"
		}
		if strings.HasPrefix(tail, ";") {
			if len(tail) > 1 && strings.ContainsRune(";&|", rune(tail[1])) {
				return tail[:2]
			}
			return ";"
		}
	}
	return ""
}

func misplacedBranchWord(e syntax.ParseError) string {
	switch e.Text {
	case ") can only be used to close a subshell", "a command can only contain words and redirects; encountered )":
		return ")"
	case `"}" can only be used to close a block`, `"else" can only be used in an if`, `"elif" can only be used in an if`,
		`"do" can only be used in a loop`, `"esac" can only be used to end a case`,
		`"then" can only be used in an if`, `"fi" can only be used to end an if`, `"done" can only be used to end a loop`:
		token, _, _ := strings.Cut(e.Text[1:], `"`)
		return token
	}
	return ""
}

// Use the parser's view of the prefix for context, but show the next
// token exactly as spelled by the user. Never consume a continuation.
func (in *commandInput) branchError(src, original string, e syntax.ParseError) error {
	token := misplacedBranchWord(e)
	pos := int(e.Pos.Offset())
	if token == "" || token == "else" || token == "elif" || token == "fi" || pos+len(token) > len(src) {
		return e
	}
	tail := strings.TrimLeft(src[pos+len(token):], " \t")
	if strings.HasPrefix(tail, ";") && !strings.HasPrefix(tail, ";;") {
		tail = strings.TrimLeft(tail[1:], " \t")
	}
	// The short form inserts a closing fi. It is not a token the
	// user supplied after a stray final brace or parenthesis.
	if (token == "}" || token == ")") && strings.TrimSpace(tail) == "fi" && strings.HasSuffix(strings.TrimSpace(original), token) {
		return e
	}
	if tail == "" || !strings.Contains(src[:pos], "then") {
		return e
	}
	buf := []byte(src)
	in.maskReserved(buf)
	in.maskFunctionNames(buf)
	copy(buf, in.replayed)
	if inThenList(string(buf), e) {
		if next := diagnosticWord(tail); next != "" {
			return conditionNear(src, pos, next)
		}
	}
	return e
}

// A misplaced keyword in the then-list is read as a possible
// branch boundary. An else-list only accepts its closing fi.
func inThenList(src string, e syntax.ParseError) bool {
	prefix := src[:e.Pos.Offset()]
	_, err := syntax.NewParser().Parse(strings.NewReader(prefix), "")
	pe, ok := err.(syntax.ParseError)
	if !ok {
		return false
	}
	switch pe.Text {
	case `if statement must end with "fi"`, `"then" must be followed by a statement list`:
	case "&& must be followed by a statement", "|| must be followed by a statement":
		if skipListSpace(src, int(pe.Pos.Offset())+2) != len(prefix) {
			return false
		}
	default:
		return false
	}
	f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(prefix), "")
	found := false
	syntax.Walk(f, func(n syntax.Node) bool {
		if x, ok := n.(*syntax.IfClause); ok && x.FiPos.IsRecovered() {
			found = x.ThenPos.IsValid() && x.Else == nil
		}
		return true
	})
	return found
}

// Read the word at a parser-reported boundary without expanding it.
// The raw spelling, including quotes, is what appears in Zsh's diagnostic.
func diagnosticWord(tail string) string {
	for _, op := range []string{">>", "<<", ">", "<", "&&", "||", ";;", ";", "|", "&", "(", ")"} {
		if strings.HasPrefix(tail, op) {
			return op
		}
	}
	var token string
	syntax.NewParser().Words(strings.NewReader(tail), func(w *syntax.Word) bool {
		if end := int(w.End().Offset()); w.Pos().Offset() == 0 && end <= len(tail) {
			token = tail[:end]
		}
		return false
	})
	return token
}

// A failed nested name is reported at its flags or inner dollar.
// Inspect the operand itself to distinguish an unclosed single quote
// from a literal apostrophe followed by a malformed outer operator.
func nestedDiagnostic(src string, at int) string {
	if !strings.HasSuffix(src[:at], "${") && !strings.HasSuffix(src[:at], "${#") {
		return ""
	}
	start := nameOperand(src, at)
	if !strings.HasPrefix(src[start:], "${") || !strings.Contains(src[start:], "'") {
		return ""
	}
	var in commandInput
	in.source.WriteString(src)
	if in.nestedQuoted(at) {
		budget := 32
		if end := in.parameterEnd(start, &budget, true); end != 0 && end < len(src) && !operandSuffix(src, end) {
			return "bad substitution"
		}
	} else {
		_, err := syntax.NewParser().Parse(strings.NewReader(src[start:]), "")
		if e, ok := err.(syntax.ParseError); ok && e.Text == "reached EOF without closing quote '" {
			return "unmatched '"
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
	if e.Text == "invalid parameter name" || e.Text == "parameter expansion requires a literal" {
		if msg := nestedDiagnostic(src, pos); msg != "" {
			return msg
		}
	}
	// A quoted operand must wrap a substitution, and cannot
	// immediately follow the length marker.
	if e.Text == "parameter expansion requires a literal" && src[pos] == '"' &&
		(strings.HasSuffix(src[:pos], "$"+"{#") || strings.HasSuffix(src[:pos], "$"+"{")) {
		return "bad substitution"
	}
	if e.Text == `not a valid parameter expansion operator: "` && src[pos] == '"' {
		if start := strings.LastIndex(src[:pos], "$"+"{("); start >= 0 && nameOperand(src, start+2) == pos {
			return "bad substitution"
		}
	}
	// Flags go before the length marker, never after it.
	if e.Text == "parameter expansion requires a literal" && strings.HasSuffix(src[:pos], "${#") && src[pos] == '(' {
		return "bad substitution"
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
	case misplacedBranchWord(e) != "":
		token = misplacedBranchWord(e)
	case e.Text == "statements must be separated by &, ; or a newline":
		token = diagnosticWord(src[pos:])
	case strings.HasPrefix(e.Text, quote):
		return "unmatched " + strings.TrimPrefix(e.Text, quote)
	case e.Text == "reached EOF without matching ${ with }", e.Text == "not a valid parameter expansion operator: Newl":
		return "closing brace expected"
	case e.Text == "reached EOF without matching ( with )" && strings.TrimRight(src[pos:], " \t") == "(":
		token = "("
	case e.Text == "reached EOF without matching ( with )" && strings.HasPrefix(src[pos:], "$("):
		token = src[pos:]
	case e.Text == "reached EOF without matching ( with )" && src[pos] == '(',
		e.Text == "reached EOF without matching { with }", e.Text == `if statement must end with "fi"`,
		e.Text == `"if <cond>" must be followed by "then"`, e.Text == `"elif <cond>" must be followed by "then"`,
		e.Text == `for statement must end with "}"`, e.Text == `for statement must end with "done"`, e.Text == `while statement must end with "done"`,
		e.Text == `until statement must end with "done"`, e.Text == `"for foo [in words]" must be followed by "do"`:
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
	return nearToken(token)
}

func nearToken(token string) string {
	token, _, _ = strings.Cut(strings.ReplaceAll(token, "\\\n", ""), "\n")
	if len(token) >= 20 {
		token = token[:20] + "..."
	}
	return fmt.Sprintf("parse error near `%s'", token)
}

func loopEndToken(line string, do, done syntax.Pos) string {
	if done.IsValid() && !done.IsRecovered() && int(done.Offset())+4 == len(line) && strings.HasSuffix(line, "done") {
		return "done"
	}
	if do.IsValid() && !do.IsRecovered() && int(do.Offset())+2 == len(line) && strings.HasSuffix(line, "do") {
		return "do"
	}
	return ""
}

// Use recovered spans only for display. In particular, keep quoted words
// and nested substitutions intact, without expanding or executing them.
func groupErrorToken(src string) (string, bool) {
	line := strings.TrimRight(src, " \t")
	list, err := probeGroups(src)
	// Recovery can treat a semicolon after else as the whole body.
	// Use the same parser-confirmed empty separator as the main parse
	// to find the final word, keeping offsets into the original line.
	if err != nil && strings.Contains(src, "else") {
		_, strict := syntax.NewParser().Parse(strings.NewReader(src), "")
		if e, ok := strict.(syntax.ParseError); ok && e.Text == `if statement must end with "fi"` {
			if at := emptySeparator(src, e); at >= 0 {
				list, _ = probeGroups(src[:at] + " " + src[at+1:])
			}
		}
	}
	var token string
	missing := false
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch x := n.(type) {
			case *syntax.ForClause:
				if word := loopEndToken(line, x.DoPos, x.DonePos); word != "" {
					token = word
				}
			case *syntax.WhileClause:
				if word := loopEndToken(line, x.DoPos, x.DonePos); word != "" {
					token = word
				}
			case *syntax.IfClause:
				// Only real keyword positions can identify the last token.
				// Recovery also inserts missing then and fi positions.
				if pos := x.Position; pos.IsValid() && !pos.IsRecovered() && int(pos.Offset()) < len(line) {
					switch word := line[pos.Offset():]; word {
					case "if", "elif", "else":
						token = word
					}
				}
				if x.ThenPos.IsValid() && !x.ThenPos.IsRecovered() && int(x.ThenPos.Offset())+4 == len(line) {
					token = "then"
				}
				if x.FiPos.IsValid() && !x.FiPos.IsRecovered() && int(x.FiPos.Offset())+2 == len(line) {
					token = "fi"
				}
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
		for _, bad := range []string{";;", ";&", ";|", "&&", "||", "|&", "|", "&", ")"} {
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

// In a here-document an unfinished substitution is diagnosed in the
// context of the redirect. Probe only the prefix up to the expansion,
// so an earlier, complete document cannot change a later diagnostic.
func heredocDiagnostic(src string, e syntax.ParseError, last, base int) (string, int) {
	if e.Text == crossedHeredoc {
		return "parse error", min(last, base+int(e.Pos.Line())+1)
	}
	if !strings.Contains(src, "<<") {
		return "", 0
	}
	// In a short for the missing "do" can hide the redirect or an
	// incomplete arithmetic expression at the end of its body.
	if e.Text == forBodyError {
		_, err := probeGroups(src)
		if pe, ok := err.(syntax.ParseError); ok {
			e = pe
		}
	}
	const prefix = "unclosed here-document '"
	if strings.HasPrefix(e.Text, prefix) {
		if line := unfinishedDocLine(src, e, last, base); line != 0 {
			return "parse error", line
		}
		return "parse error near `\\n'", last
	}
	pos := int(e.Pos.Offset())
	if pos > len(src) {
		return "", 0
	}
	switch {
	case e.Text == heredocParamError:
		pos = strings.LastIndex(src[:pos], "${")
	case strings.HasPrefix(e.Text, "not a valid arithmetic operator: "),
		strings.HasSuffix(e.Text, " must be followed by an expression"):
		pos = strings.LastIndex(src[:pos], "$((")
	case e.Text == "reached EOF without closing quote `":
	case (e.Text == "reached EOF without matching ( with )" || e.Text == "reached EOF without matching $(( with ))") && strings.HasPrefix(src[pos:], "$("):
	default:
		return "", 0
	}
	if pos < 0 {
		return "", 0
	}
	_, err := probeGroups(src[:pos])
	doc, ok := err.(syntax.ParseError)
	if !ok || !strings.HasPrefix(doc.Text, prefix) {
		return "", 0
	}
	if e.Text == heredocParamError {
		return "bad substitution", base + int(doc.Pos.Line())
	}
	if line := unfinishedDocLine(src, doc, last, base); line != 0 {
		return "parse error", line
	}
	return "", 0
}

// A recovery parse can report a missing stop even when it read past
// one. Confirm an incomplete expansion on the body alone, without
// parsing any subsequent command as part of the expansion.
func unfinishedDocLine(src string, doc syntax.ParseError, last, base int) int {
	at := int(doc.Pos.Offset())
	if at >= len(src) {
		return 0
	}
	op := strings.TrimLeft(src[at:], "0123456789")
	if !strings.HasPrefix(op, "<<") {
		return 0
	}
	head, body, found := strings.Cut(op, "\n")
	if !found || !(strings.Contains(body, "$(") || strings.Contains(body, "`")) {
		return 0
	}
	stop := strings.TrimSuffix(strings.TrimPrefix(doc.Text, "unclosed here-document '"), "'")
	dash := strings.HasPrefix(head, "<<-")
	line := base + int(doc.Pos.Line()) + 1
	joined := false
	for offset := 0; offset < len(body); {
		raw, _, _ := strings.Cut(body[offset:], "\n")
		text := raw
		if dash {
			text = strings.TrimLeft(raw, "\t")
		}
		if !joined && text == stop {
			body = body[:offset]
			last = min(last, line+1)
			break
		}
		joined = (len(raw)-len(strings.TrimRight(raw, "\\")))%2 != 0
		offset += len(raw) + 1
		line++
	}
	if _, err := syntax.NewParser().Document(strings.NewReader(body)); syntax.IsIncomplete(err) {
		return last
	}
	return 0
}

const unmatchedTestClose = "reached ) without matching [[ with ]]"

func isTestOperatorError(e syntax.ParseError) bool {
	return strings.HasPrefix(e.Text, "not a valid test operator: ") ||
		e.Text == "expected &&, || or ]] after complex expr" ||
		e.Text == unmatchedTestClose
}

// The parser flags the unexpected operator. Zsh instead names the
// subject of a two-word condition or the middle word of a triple.
// Recover only the prefix to keep substitutions and quotes intact.
func invalidTestOperator(src string, e syntax.ParseError) (string, int) {
	at := int(e.Pos.Offset())
	if at >= len(src) {
		return "", 0
	}
	if e.Text == unmatchedTestClose {
		return nearToken(")"), int(e.Pos.Line())
	}
	if !isTestOperatorError(e) {
		return "", 0
	}
	tail := src[at:]
	if strings.ContainsAny(tail[:1], ";&|()") {
		token := diagnosticWord(tail)
		if strings.HasPrefix(tail, "()") {
			token = "()"
		}
		if strings.HasPrefix(tail, "|&") {
			token = "|&"
		}
		return nearToken(token), int(e.Pos.Line())
	}
	token := diagnosticWord(tail)
	if token == "" {
		return "", 0
	}
	switch x := previousTestTerm(src, at).(type) {
	case *syntax.UnaryTest:
		if strings.HasPrefix(token, "<") || strings.HasPrefix(token, ">") {
			return nearToken(token), int(e.Pos.Line())
		}
		if w, ok := x.X.(*syntax.Word); ok && len(w.Lit()) == 2 && strings.HasPrefix(w.Lit(), "-") {
			return nearToken(token), int(e.Pos.Line())
		}

	case *syntax.BinaryTest:
		term := x.X
		if term != nil && term.Pos().Offset() < term.End().Offset() && term.End().Offset() <= uint(at) {
			return "condition expected: " + src[term.Pos().Offset():term.End().Offset()], int(e.Pos.Line())
		}
	case *syntax.Word:
		start, end := int(x.Pos().Offset()), int(x.End().Offset())
		if start >= end || end > at {
			return "", 0
		}
		return testWordDiagnostic(src, start, end, at, token)
	}
	return "", 0
}

func testWordDiagnostic(src string, start, end, at int, token string) (string, int) {
	next := skipListSpace(src, at+len(token))
	line := 1 + strings.Count(src[:next], "\n")
	rest := src[next:]
	prefix := conditionName.MatchString(src[start:end])
	// At EOF there is no delimiter for the unknown-condition replay.
	// Prefix conditions consume all arguments, infix ones exactly two.
	if prefix || len(token) > 2 && conditionName.MatchString(token) {
		pos, stop, count := at, at+len(token), 1
		if rest != "" {
			syntax.NewParser().Words(strings.NewReader(rest), func(w *syntax.Word) bool {
				i, j := next+int(w.Pos().Offset()), next+int(w.End().Offset())
				if j > len(src) || i >= j || testEnd(src[i:]) {
					return false
				}
				pos, stop = i, j
				count++
				tail := conditionTail(src, stop)
				return prefix && tail != "" && !conditionBoundary(tail)
			})
		}
		if (prefix || count == 2) && conditionTail(src, stop) == "" {
			return nearToken(testEOFToken(src, pos, stop)), 1 + strings.Count(src, "\n")
		}
	}
	if prefix && rest != "" && strings.ContainsAny(rest[:1], ";&|<>") && !strings.HasPrefix(rest, "&&") && !strings.HasPrefix(rest, "||") {
		return nearToken(diagnosticWord(rest)), line
	}
	if prefix && len(token) == 2 && strings.HasPrefix(token, "-") && rest != "" && !testEnd(rest) {
		return nearToken(diagnosticWord(rest)), line
	}
	if strings.HasPrefix(rest, "(") && !strings.HasPrefix(rest, "()") && !prefix && !strings.HasPrefix(token, "-") {
		return "condition expected: " + token, line
	}
	if rest == "" || testEnd(rest) || strings.ContainsAny(rest[:1], ";&|()") || (strings.HasPrefix(token, "-") && len(token) <= 2) {
		return "parse error: condition expected: " + src[start:end], line
	}
	if third := diagnosticWord(rest); third != "" {
		after := conditionTail(src, next+len(third))
		if len(token) > 2 && conditionName.MatchString(token) && after != "" && !conditionBoundary(after) {
			line += strings.Count(rest[:len(rest)-len(after)], "\n")
			if strings.HasPrefix(after, "(") {
				return nearToken("("), line
			}
		}
		if (prefix || len(token) > 2 && conditionName.MatchString(token)) && after != "" && strings.ContainsAny(after[:1], ";&|<>") && !strings.HasPrefix(after, "&&") && !strings.HasPrefix(after, "||") {
			return nearToken(diagnosticWord(after)), line
		}
		if after != "" && !testEnd(after) && !strings.ContainsAny(after[:1], ";&|()") {
			// A user-defined infix condition accepts exactly two
			// operands. Zsh scans any extra words to the delimiter
			// before rejecting the condition. Keep quoted words intact.
			if len(token) > 2 && conditionName.MatchString(token) {
				tail := after
				syntax.NewParser().Words(strings.NewReader(after), func(w *syntax.Word) bool {
					stop := int(w.End().Offset())
					if stop > len(after) || testEnd(after[w.Pos().Offset():]) {
						return false
					}
					tail = conditionTail(after, stop)
					return !conditionBoundary(tail)
				})
				line += strings.Count(after[:len(after)-len(tail)], "\n")
			}
			return "condition expected: " + src[start:end], line
		}
	}
	return "condition expected: " + token, line
}

// Recover the last term before a rejected operator, peeling off
// grouping, negation and the left sides of logical expressions.
func previousTestTerm(src string, at int) syntax.TestExpr {
	f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(src[:at]+" ]]"), "")
	var term syntax.TestExpr
	syntax.Walk(f, func(n syntax.Node) bool {
		if t, ok := n.(*syntax.TestClause); ok && (t.Right.IsRecovered() || int(t.Right.Offset()) == at+1) {
			term = t.X
		}
		return true
	})
	for {
		switch x := term.(type) {
		case *syntax.ParenTest:
			term = x.X
		case *syntax.UnaryTest:
			if x.Op != syntax.TsNot {
				return x
			}
			term = x.X
		case *syntax.BinaryTest:
			if x.Op == syntax.AndTest || x.Op == syntax.OrTest {
				term = x.Y
				continue
			}
			return x
		default:
			return term
		}
	}
}
