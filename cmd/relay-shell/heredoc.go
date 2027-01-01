package main

import (
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

const heredocParamError = "not a valid parameter expansion operator: Newl"

var errDocSubstitution = errors.New("bad substitution")

const crossedHeredoc = "substitution crosses here-document delimiter"

// Short bodies are probed one physical line at a time. An arithmetic
// operator at the end of a line can hide a still-pending redirect.
// Only continue a document the parser requested on the preceding line.
// The full input must still parse before the body can run.
func probeShortBody(src string, pending *syntax.ParseError) ([]*syntax.Stmt, error) {
	list, err := probeGroups(src)
	e, ok := err.(syntax.ParseError)
	if ok && strings.HasPrefix(e.Text, "unclosed here-document '") {
		*pending = e
		return list, err
	}
	if ok && pending.Text != "" {
		op, missing := strings.CutSuffix(e.Text, " must be followed by an expression")
		pos := int(e.Pos.Offset())
		if missing && pos < len(src) && strings.TrimRight(src[pos:], " \t") == op {
			return nil, *pending
		}
	}
	*pending = syntax.ParseError{}
	return list, err
}

// Zsh collects the body before parsing its substitutions. The Bash
// parser can instead consume the stop line as part of a substitution
// and find a closing parenthesis in a subsequent command. Reject that
// tree before any part of the command runs, including skipped branches.
func checkHeredocStops(list []*syntax.Stmt, src string) error {
	var problem error
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		r, ok := n.(*syntax.Redirect)
		if !ok || r.Hdoc == nil || quotedDelimiter(r) {
			return problem == nil
		}
		stop := r.Word.Lit()
		for _, part := range r.Hdoc.Parts {
			if _, literal := part.(*syntax.Lit); literal || part.Pos().Line() == part.End().Line() {
				continue
			}
			start, end := int(part.Pos().Offset()), int(part.End().Offset())
			if start >= end || end > len(src) {
				continue
			}
			for start < end {
				i := strings.IndexByte(src[start:end], '\n')
				if i < 0 {
					break
				}
				line := start + i + 1
				// A backslash-newline joins the following physical
				// line to this one before stop words are compared.
				raw := src[start : line-1]
				start = line
				if (len(raw)-len(strings.TrimRight(raw, "\\")))%2 != 0 {
					continue
				}
				value, _, _ := strings.Cut(src[line:], "\n")
				if r.Op == syntax.DashHdoc {
					value = strings.TrimLeft(value, "\t")
				}
				if value == stop {
					problem = syntax.ParseError{Pos: conditionPos(src, line), Text: crossedHeredoc}
					return false
				}
			}
		}
		return problem == nil
	})
	return problem
}

// Zsh expands an unfinished ${name in a here-document only when
// the redirect runs. Probe the parser's prefix for a pending document
// before temporarily parsing it as a short parameter of the same width.
func incompleteDocParam(src string, e syntax.ParseError, probe bool) int {
	pos := int(e.Pos.Offset()) - 2
	if pos < 0 || pos+2 > len(src) || src[pos:pos+2] != "${" || !strings.Contains(src[:pos], "<<") {
		return -1
	}
	name, _, _ := strings.Cut(src[pos+2:], "\n")
	if !namePattern.MatchString(name) {
		return -1
	}
	parser := syntax.NewParser()
	if probe {
		parser = syntax.NewParser(syntax.RecoverErrors(64))
	}
	_, err := parser.Parse(strings.NewReader(src[:pos]), "")
	if doc, ok := err.(syntax.ParseError); ok && strings.HasPrefix(doc.Text, "unclosed here-document '") {
		return pos
	}
	return -1
}

// Only accept a direct body part, never an argument, a nested command
// or a delimiter. Restore the original spelling for child programs.
func restoreDocParams(list []*syntax.Stmt, pending map[int]syntax.ParseError) error {
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		if r, ok := n.(*syntax.Redirect); ok && r.Hdoc != nil {
			for _, part := range r.Hdoc.Parts {
				p, ok := part.(*syntax.ParamExp)
				if !ok || !p.Short || !strings.HasPrefix(p.Param.Value, "_") {
					continue
				}
				pos := int(p.Pos().Offset())
				if _, exists := pending[pos]; exists {
					p.Param.Value = "{" + p.Param.Value[1:]
					delete(pending, pos)
				}
			}
		}
		return len(pending) > 0
	})
	for _, e := range pending {
		return e
	}
	return nil
}

func heredocBody(cfg *expand.Config, r *syntax.Redirect, src string) (string, error) {
	if r.Hdoc == nil {
		return "", nil
	}
	body := r.Hdoc
	quoted := quotedDelimiter(r)
	// mvdan v3.12 decides quoting from the final delimiter part. If
	// earlier parts were quoted, the AST may contain substitutions. Use
	// the original lines in that case, without evaluating any of them.
	last, plain := r.Word.Parts[len(r.Word.Parts)-1].(*syntax.Lit)
	if quoted && plain && !strings.Contains(last.Value, "\\") {
		start, end := r.Hdoc.Pos().Offset(), r.Hdoc.End().Offset()
		if start > end || int(end) > len(src) {
			return "", errors.New("invalid here-document span")
		}
		raw := src[start:end]
		// The parser includes the delimiter line in the source span.
		literal := raw[:strings.LastIndexByte(raw, '\n')+1]
		body = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: literal}}}
	}
	// Work on a copy: a loop can evaluate the same redirect repeatedly.
	// Strip only source tabs, never tabs produced by an expansion.
	if r.Op == syntax.DashHdoc {
		parts := body.Parts
		body = &syntax.Word{Parts: make([]syntax.WordPart, len(body.Parts))}
		start := true
		for i, part := range parts {
			body.Parts[i] = part
			lit, ok := part.(*syntax.Lit)
			if !ok {
				start = false
				continue
			}
			var b strings.Builder
			for line := range strings.SplitAfterSeq(lit.Value, "\n") {
				if start {
					line = strings.TrimLeft(line, "\t")
				}
				b.WriteString(line)
				start = strings.HasSuffix(line, "\n")
			}
			body.Parts[i] = &syntax.Lit{Value: b.String()}
		}
	}
	if quoted {
		// Document would still unescape backslashes in a literal body.
		var b strings.Builder
		for _, part := range body.Parts {
			lit, ok := part.(*syntax.Lit)
			if !ok {
				return "", errors.New("unexpected expansion in quoted here-document")
			}
			b.WriteString(lit.Value)
		}
		return b.String(), nil
	}
	// A short parameter cannot normally start with an opening brace.
	// Preserve expansion order and stop before any later substitutions.
	for i, part := range body.Parts {
		if p, ok := part.(*syntax.ParamExp); ok && p.Short && strings.HasPrefix(p.Param.Value, "{") {
			if _, err := expand.Document(cfg, &syntax.Word{Parts: body.Parts[:i]}); err != nil {
				return "", err
			}
			return "", errDocSubstitution
		}
	}
	return expand.Document(cfg, body)
}

// An unlinked file cannot block on pipe capacity or leave a writer behind
// if stdin is replaced by another redirect or the child never reads it.
func heredocInput(dir, body string) (*os.File, error) {
	f, err := os.CreateTemp(dir, "heredoc-")
	if err != nil {
		return nil, err
	}
	// The command must receive a read-only fd even when the target is
	// stdout or stderr. Open the reader before unlinking, still empty.
	defer f.Close()
	reader, err := os.Open(f.Name())
	removeErr := os.Remove(f.Name())
	if err != nil {
		return nil, err
	}
	if removeErr != nil {
		reader.Close()
		return nil, removeErr
	}
	if _, err := f.WriteString(body); err != nil {
		reader.Close()
		return nil, err
	}
	return reader, nil
}

func quotedDelimiter(r *syntax.Redirect) bool {
	for _, part := range r.Word.Parts {
		if lit, ok := part.(*syntax.Lit); !ok || strings.Contains(lit.Value, "\\") {
			return true
		}
	}
	return false
}

// Zsh allows clean EOF to terminate a pending here-document.
// Retry only a missing delimiter. The entire statement must parse.
func finishInputHeredoc(e inputParseError, grammar parseGrammar, mode inputMode, newline *bool) ([]*syntax.Stmt, string, error) {
	// Command strings already repair quoted stops during preflight.
	// Eval and scripts can still need a stop word the lexer recognizes.
	original := e
	// Scanner strips the last newline. A string reader already
	// represents it with a final empty line. Preserve the original
	// failed unit for diagnostics if the retry does not parse.
	if mode == stdinInput && newline != nil && *newline {
		e.src += "\n"
	}
	for tries := 0; mode != commandString && tries < 64; tries++ {
		src, ok := repairQuotedHeredoc(e.src, e, nil)
		if !ok {
			break
		}
		list, full, err := parseInput(src, func() (string, error) { return "", io.EOF }, true, grammar, nil)
		if err == nil {
			return list, full, nil
		}
		e = inputParseError{error: err, src: full}
	}
	pe, ok := e.error.(syntax.ParseError)
	if !ok {
		return nil, original.src, original
	}
	return finishCommandHeredoc(e.src, pe, grammar, original)
}

func finishCommandHeredoc(src string, pe syntax.ParseError, grammar parseGrammar, original inputParseError) ([]*syntax.Stmt, string, error) {
	if pe.Text == forBodyError {
		// A short for reports the missing "do" before its redirect.
		_, err := probeGroups(src)
		var ok bool
		if pe, ok = err.(syntax.ParseError); !ok {
			return nil, original.src, original
		}
	}
	// Add a blank line so even an empty body has an AST source span.
	// Multiple pending redirects receive empty bodies after the first.
	const prefix = "unclosed here-document '"
	suffix := ""
	var stops []string
	for len(stops) < 64 {
		stop, ok := strings.CutPrefix(pe.Text, prefix)
		if !ok || !strings.HasSuffix(stop, "'") || strings.ContainsAny(stop, "\r\n") {
			break
		}
		stop = strings.TrimSuffix(stop, "'")
		suffix += "\n\n" + stop
		stops = append(stops, stop)
		list, full, err := parseInput(src+suffix, func() (string, error) { return "", io.EOF }, true, grammar, nil)
		if err == nil {
			if trimCommandHeredocs(list, full, suffix, stops, src) {
				return list, full, nil
			}
			break
		}
		next, ok := err.(syntax.ParseError)
		// A later closing parenthesis may have hidden the real
		// delimiter until this retry supplied a synthetic one.
		if ok && next.Text == crossedHeredoc && int(next.Pos.Line()) <= 1+strings.Count(src, "\n") {
			return nil, src, inputParseError{error: next, src: src}
		}
		if !ok || next.Pos.Offset() <= pe.Pos.Offset() || int(next.Pos.Offset()) >= len(src) {
			break
		}
		pe = next
	}
	return nil, original.src, original
}

// Each appended delimiter must belong to a real redirect. Check the
// entire suffix, including the end offsets after short loop rewriting.
func trimCommandHeredocs(list []*syntax.Stmt, full, suffix string, stops []string, original string) bool {
	end := len(full)
	for !strings.HasSuffix(full[:end], suffix) {
		switch {
		case strings.HasSuffix(full[:end], "; done"):
			end -= len("; done")
		case strings.HasSuffix(full[:end], "; fi"):
			end -= len("; fi")
		case strings.HasSuffix(full[:end], "\ndone"):
			end -= len("\ndone")
		case strings.HasSuffix(full[:end], "\nfi"):
			end -= len("\nfi")
		default:
			return false
		}
	}
	docs := map[int]*syntax.Redirect{}
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		if r, ok := n.(*syntax.Redirect); ok && r.Hdoc != nil {
			docs[int(r.End().Offset())] = r
		}
		return true
	})
	at := end - len(suffix)
	for i, stop := range stops {
		at += 2 + len(stop)
		r := docs[at]
		if r == nil || int(r.Word.End().Offset()) > end-len(suffix) {
			return false
		}
		parts := r.Hdoc.Parts
		// Freeze partly quoted input as a single literal before stripping
		// padding. The ordinary mixed-quote path would reread the padding.
		last, plain := r.Word.Parts[len(r.Word.Parts)-1].(*syntax.Lit)
		if quotedDelimiter(r) && plain && !strings.Contains(last.Value, "\\") {
			start := int(r.Hdoc.Pos().Offset())
			if start > at-len(stop)-1 {
				return false
			}
			raw := full[start : at-len(stop)]
			parts = []syntax.WordPart{&syntax.Lit{ValuePos: r.Hdoc.Pos(), ValueEnd: r.Hdoc.End(), Value: raw}}
			r.Hdoc.Parts = parts
			r.Word.Parts = []syntax.WordPart{&syntax.SglQuoted{Left: r.Word.Pos(), Right: syntax.NewPos(last.ValueEnd.Offset()-1, last.ValueEnd.Line(), last.ValueEnd.Col()-1), Value: stop}}
		}
		lit, ok := parts[len(parts)-1].(*syntax.Lit)
		if !ok || !strings.HasSuffix(lit.Value, "\n") {
			return false
		}
		lit.Value = strings.TrimSuffix(strings.TrimSuffix(lit.Value, "\n"), "\n")
		// In an unquoted document a trailing backslash escaped the first
		// added newline. Zsh preserves it and supplies a space at EOF.
		if i == 0 && !quotedDelimiter(r) && (len(original)-len(strings.TrimRight(original, "\\")))%2 != 0 {
			lit.Value += "\\ "
		}
	}
	return true
}

// mvdan v3.12 compares a quoted stop word starting at the final byte
// of the line's first rune. On its specific error, give the parser an
// ASCII stop word and recheck the complete command before execution.
// Never change body text or guess where a rewritten header came from.
func repairQuotedHeredoc(src string, err error, stream *streamHeredoc) (string, bool) {
	var e inputParseError
	var pe syntax.ParseError
	if !errors.As(err, &e) || !errors.As(e.error, &pe) {
		return "", false
	}
	if pe.Text == forBodyError {
		_, err = probeGroups(e.src)
		if !errors.As(err, &pe) {
			return "", false
		}
	}
	stop, ok := strings.CutPrefix(pe.Text, "unclosed here-document '")
	if !ok || !strings.HasSuffix(stop, "'") || stop[0] < utf8.RuneSelf || strings.ContainsAny(stop, "\r\n") {
		return "", false
	}
	stop = strings.TrimSuffix(stop, "'")
	at := int(pe.Pos.Offset())
	// A short loop can have a rewritten prefix. Match every byte from
	// the failing redirect to EOF, including any subsequent commands.
	if at >= len(e.src) || !strings.HasSuffix(src, e.src[at:]) {
		return "", false
	}
	op := strings.TrimLeft(e.src[at:], "0123456789")
	if !strings.HasPrefix(op, "<<") {
		return "", false
	}
	word, tabs := strings.CutPrefix(op[2:], "-")
	word = strings.TrimLeft(word, " \t")
	var size int
	_ = syntax.NewParser().Words(strings.NewReader(word), func(w *syntax.Word) bool {
		if w.Pos().Offset() == 0 && quotedDelimiter(&syntax.Redirect{Word: w}) {
			size = int(w.End().Offset())
		}
		return false
	})
	if size == 0 || size > len(word) || strings.ContainsAny(word[:size], "\r\n") {
		return "", false
	}
	if stream != nil {
		// Avoid replaying an entire document for every Unicode body line.
		// The stream tracks the original bytes across marker changes.
		last := src[strings.LastIndexByte(src, '\n')+1:]
		if tabs {
			last = strings.TrimLeft(last, "\t")
		}
		if last != stop {
			stream.pending = stop
			return "", false
		}
	}
	marker := "__rlsh_hdoc_0"
	for i := 1; strings.Contains(src, marker); i++ {
		marker = "__rlsh_hdoc_" + strconv.Itoa(i)
	}
	header := "'" + marker + "'"
	rest := word[size:]
	// A matching line can be part of a continued header or a previous
	// document. Probe through this candidate only. An earlier or still
	// pending redirect means the line must be left alone.
	revised := e.src[:len(e.src)-len(word)] + header
	probes := 0
	for line := 0; ; {
		i := strings.IndexByte(rest[line:], '\n')
		if i < 0 {
			break
		}
		line += i + 1
		raw, _, _ := strings.Cut(rest[line:], "\n")
		value := raw
		if tabs {
			value = strings.TrimLeft(value, "\t")
		}
		if value != stop {
			continue
		}
		if probes == 64 {
			return "", false
		}
		probes++
		pos := line + len(raw) - len(stop)
		_, err := probeGroups(revised + rest[:pos] + marker)
		if err != nil {
			pending, ok := err.(syntax.ParseError)
			if !ok || !strings.HasPrefix(pending.Text, "unclosed here-document '") {
				return "", false
			}
			if pending.Pos.Offset() <= pe.Pos.Offset() {
				continue
			}
		}
		if stream != nil && pos+len(stop) != len(rest) {
			return "", false
		}
		rest = rest[:pos] + marker + rest[pos+len(stop):]
		return src[:len(src)-len(word)] + header + rest, true
	}
	// A temporary stream probe must never synthesize a stop.
	if stream != nil {
		return "", false
	}
	return src[:len(src)-len(word)] + header + rest, true
}

// A possible quoted delimiter must be checked before asking for another
// physical line. Only the parser can distinguish a stop from data in a
// previous document, a continued header or a quoted string.
type streamHeredoc struct {
	initials  map[rune]bool
	candidate bool
	pending   string
}

func (h *streamHeredoc) observe(line string) {
	value := strings.TrimLeft(line, "\t")
	r, _ := utf8.DecodeRuneInString(value)
	h.candidate = h.initials[r] && (h.pending == "" || value == h.pending)
	if strings.Contains(line, "<<") {
		for _, c := range line {
			if c >= utf8.RuneSelf {
				if h.initials == nil {
					h.initials = make(map[rune]bool)
				}
				h.initials[c] = true
			}
		}
	}
}

func (h *streamHeredoc) close(first string, lines []string, err error, encode, decode *strings.Replacer) (string, []string) {
	h.candidate = false
	h.pending = ""
	src := first + "\n" + strings.Join(lines, "\n")
	if encode != nil {
		src = encode.Replace(src)
	}
	revised, ok := repairQuotedHeredoc(src, err, h)
	if !ok {
		if decode != nil {
			h.pending = decode.Replace(h.pending)
		}
		return first, lines
	}
	if decode != nil {
		revised = decode.Replace(revised)
	}
	parts := strings.Split(revised, "\n")
	return parts[0], parts[1:]
}

// A failed substitution can swallow the delimiter and keep reading stdin.
// Only stop at an unescaped delimiter of a single unquoted document
// whose enclosing command parses completely with a blank body line.
func simpleDocStop(first string) (string, bool) {
	if strings.Count(first, "<<") != 1 {
		return "", false
	}
	_, tail, _ := strings.Cut(first, "<<")
	tail, tabs := strings.CutPrefix(tail, "-")
	// This is only a candidate. The parsed redirect below must
	// confirm both its literal spelling and the tab-stripping mode.
	stop := strings.TrimLeft(tail, " \t")
	if end := strings.IndexAny(stop, " \t;&|<>()"); end >= 0 {
		stop = stop[:end]
	}
	if strings.ContainsAny(stop, "'\"\\") {
		return "", false
	}
	return stop, tabs
}

func failedDocument(first, stop string, tabs bool, lines []string, grammar parseGrammar) bool {
	if len(lines) < 2 {
		return false
	}
	prev := lines[len(lines)-2]
	if (len(prev)-len(strings.TrimRight(prev, "\\")))%2 != 0 {
		return false
	}
	body := strings.Join(lines[:len(lines)-1], "\n") + "\n"
	if !strings.Contains(body, "$(") && !strings.Contains(body, "`") {
		return false
	}
	if _, err := syntax.NewParser().Document(strings.NewReader(body)); !syntax.IsIncomplete(err) {
		return false
	}
	// mvdan can miss a multibyte stop on the very first body line.
	list, _, err := parseInput(first+"\n\n"+stop, func() (string, error) { return "", io.EOF }, true, grammar, nil)
	if err != nil {
		return false
	}
	found := false
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		r, ok := n.(*syntax.Redirect)
		if !ok || (r.Op != syntax.Hdoc && r.Op != syntax.DashHdoc) {
			return true
		}
		if (r.Op == syntax.DashHdoc) == tabs && !quotedDelimiter(r) && r.Word.Lit() == stop {
			found = true
		}
		return true
	})
	return found
}
