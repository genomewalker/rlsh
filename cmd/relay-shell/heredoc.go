package main

import (
	"bytes"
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

// mvdan starts a new literal after a single escaped newline. An
// initial bare continuation may leave no preceding literal at all.
func afterDocJoin(src string, pos int) bool {
	return pos >= 2 && pos <= len(src) && src[pos-2:pos] == "\\\n" && (pos == 2 || src[pos-3] != '\\')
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
	if r.Op == syntax.DashHdoc || !quoted && strings.Contains(src, "\\\\\\\n") {
		parts := body.Parts
		body = &syntax.Word{Parts: make([]syntax.WordPart, len(parts))}
		start := true
		for i, part := range parts {
			body.Parts[i] = part
			lit, ok := part.(*syntax.Lit)
			if !ok {
				start = false
				continue
			}
			if !quoted && start && afterDocJoin(src, int(lit.Pos().Offset())) {
				start = false
			}
			var b strings.Builder
			for line := range strings.SplitAfterSeq(lit.Value, "\n") {
				if start && r.Op == syntax.DashHdoc {
					line = strings.TrimLeft(line, "\t")
				}
				// mvdan consumes a single backslash-newline, but leaves
				// longer odd runs intact. Keep each pair for Document
				// to unescape and join before stripping any more tabs.
				if !quoted && strings.HasSuffix(line, "\\\\\\\n") {
					raw := line[:len(line)-1]
					if (len(raw)-len(strings.TrimRight(raw, "\\")))%2 != 0 {
						line = raw[:len(raw)-1]
					}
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
			if _, err := expandHeredoc(cfg, &syntax.Word{Parts: body.Parts[:i]}); err != nil {
				return "", err
			}
			return "", errDocSubstitution
		}
	}
	return expandHeredoc(cfg, body)
}

// Use the same ordered Zsh expansions and stage-local writes as other
// redirects. Document still handles literal backslashes according to
// here-document rules, without tilde expansion, splitting or globbing.
func expandHeredoc(cfg *expand.Config, body *syntax.Word) (string, error) {
	// Parameter operands behave as quoted text (in particular, a
	// leading ~ is literal), but a backslash before " must survive.
	quoted := &syntax.DblQuoted{Parts: body.Parts}
	words, err := arrayWords(cfg, false, &syntax.Word{Parts: []syntax.WordPart{quoted}})
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for i, word := range words {
		// arrayWords keeps the original wrapper if nothing changed,
		// or wraps individual remaining literal parts after expansion.
		parts := make([]syntax.WordPart, 0, len(word.Parts))
		for _, part := range word.Parts {
			if q, ok := part.(*syntax.DblQuoted); ok {
				parts = append(parts, q.Parts...)
			} else {
				parts = append(parts, part)
			}
		}
		value, err := expand.Document(cfg, &syntax.Word{Parts: parts})
		if err != nil {
			return "", err
		}
		if i > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(value)
	}
	return out.String(), nil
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

// A partly quoted stop can look like an expansion in the body.
// Ask the parser which redirects are pending before reading another
// physical line. Close earlier documents only in the probe, so data
// resembling a redirect never changes how the next line is parsed.
func (in *commandInput) prepareDocHeader() {
	line := strings.TrimSuffix(in.rest, "\n")
	if !strings.Contains(line, "<<") || !strings.ContainsAny(line, "'\"") {
		return
	}
	src := in.source.String()
	base := len(src) - len(line)
	if base < 0 || (base != 0 && base < len(in.replayed)) {
		return
	}
	if base > 0 {
		src = in.replayed + src[len(in.replayed):base] + line
	} else {
		src = line
	}
	// EOF recovery may supply the entire command, including an
	// appended delimiter. Probe the header before that synthetic
	// stop hides a mixed quoted word.
	header, _, _ := strings.Cut(line, "\n")
	limit := base + len(header)
	probe := src[:limit] + "\n"
	for range 64 {
		_, err := syntax.NewParser().Parse(strings.NewReader(probe), "")
		pe, ok := err.(syntax.ParseError)
		if !ok || int(pe.Pos.Offset()) < base || int(pe.Pos.Offset()) >= limit {
			return
		}
		word, ok := strings.CutPrefix(pe.Text, "unclosed here-document '")
		if !ok || !strings.HasSuffix(word, "'") {
			return
		}
		word = strings.TrimSuffix(word, "'")
		if d, ok := literalDocWord(src, pe); ok {
			in.literalDocs = append(in.literalDocs, d)
			buf := []byte(src)
			d.maskHeader(buf)
			src = string(buf)
			in.rest = src[base:] + "\n"
			in.replayed = src
			probe = src[:limit] + probe[limit:]
			word = d.marker
			if d.marker != d.stop {
				in.pendingDocs = append(in.pendingDocs, d)
			}
		}
		probe += word + "\n"
	}
}

func docUnescape(raw string, double bool) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\\' && i+1 < len(raw) && (!double || strings.IndexByte("$`\"\\", raw[i+1]) >= 0) {
			i++
		}
		b.WriteByte(raw[i])
	}
	return b.String()
}

// Words supplies the extent of the rejected word, including spaces
// inside $(...), without evaluating any part of it.
type literalDoc struct {
	start, end   int
	stop, marker string
	quoted, tabs bool
	err          syntax.ParseError
	joins        int
}

func literalDocWord(src string, e syntax.ParseError) (literalDoc, bool) {
	at := int(e.Pos.Offset())
	line := strings.LastIndexByte(src[:at], '\n') + 1
	// When a quoted part is followed by a plain literal, mvdan
	// uses only the last part to decide whether to expand the body.
	// It may then miss the stop and report the redirect itself.
	mixed := strings.HasPrefix(e.Text, "unclosed here-document ")
	if mixed {
		line = at
		tail := strings.TrimLeft(src[at:], "0123456789")
		if !strings.HasPrefix(tail, "<<") {
			return literalDoc{}, false
		}
		at = len(src) - len(strings.TrimLeft(strings.TrimPrefix(tail[2:], "-"), " \t"))
		if at >= len(src) {
			return literalDoc{}, false
		}
	}
	for i := line; i < at; {
		j := strings.Index(src[i:at], "<<")
		if j < 0 {
			break
		}
		i += j + 2
		tail, tabs := strings.CutPrefix(src[i:], "-")
		tail = strings.TrimLeft(tail, " \t")
		start := len(src) - len(tail)
		if start > at {
			continue
		}
		var w *syntax.Word
		_ = syntax.NewParser().Words(strings.NewReader(tail), func(word *syntax.Word) bool { w = word; return false })
		if w == nil || w.Pos().Offset() != 0 {
			continue
		}
		end := start + int(w.End().Offset())
		if end <= at || end > len(src) || strings.ContainsAny(src[start:end], "\r\n") {
			continue
		}
		var stop strings.Builder
		quoted := false
		for _, p := range w.Parts {
			lo, hi := int(p.Pos().Offset()), int(p.End().Offset())
			if lo >= hi || hi > end-start {
				return literalDoc{}, false
			}
			raw := tail[lo:hi]
			switch part := p.(type) {
			case *syntax.SglQuoted:
				quoted = true
				raw = part.Value
				if part.Dollar {
					var decoded strings.Builder
					decodeEscapes(&decoded, raw, false, false, true)
					raw = decoded.String()
				}
			case *syntax.DblQuoted:
				if len(raw) < 2 || raw[0] == '$' {
					return literalDoc{}, false
				}
				quoted = true
				raw = docUnescape(raw[1:len(raw)-1], true)
			case *syntax.Lit:
				if strings.Contains(raw, "\\") {
					quoted = true
					raw = docUnescape(raw, false)
				}
			}
			stop.WriteString(raw)
		}
		if mixed {
			_, plain := w.Parts[len(w.Parts)-1].(*syntax.Lit)
			if !quoted || (e.Text == "unclosed here-document '"+stop.String()+"'" && (!plain || len(w.Parts) == 1 && !strings.ContainsAny(stop.String(), "$`"))) {
				return literalDoc{}, false
			}
		}
		if stop.Len() == 0 || strings.ContainsAny(stop.String(), "\x00\r\n") || quoted && stop.Len()+1 > end-start {
			return literalDoc{}, false
		}
		// A single-quoted spelling needs no body rewrite. This also
		// avoids marker collisions with one-byte decoded stops.
		if quoted && stop.Len()+2 <= end-start && !strings.Contains(stop.String(), "'") && stop.String()[0] < utf8.RuneSelf {
			return literalDoc{start, end, stop.String(), stop.String(), quoted, tabs, e, 0}, true
		}
		// Keep embedded apostrophes inside the original double quotes
		// when printing a child program. Never build an invalid quoted AST.
		if quoted && strings.Contains(stop.String(), "'") && tail[:end-start] != "\""+stop.String()+"\"" {
			return literalDoc{}, false
		}
		for c := byte('A'); c <= 'Z'; c++ {
			marker := strings.Repeat(string(c), stop.Len())
			if marker != stop.String() && !strings.Contains(src, marker) {
				return literalDoc{start, end, stop.String(), marker, quoted, tabs, e, 0}, true
			}
		}
		return literalDoc{}, false
	}
	return literalDoc{}, false
}

// Probe only candidate lines. A matching line can belong to a prior
// document or to a continued command header.
func (d *literalDoc) match(line string, prefix func() string) (string, bool) {
	value := line
	if d.tabs {
		value = strings.TrimLeft(value, "\t")
	}
	if value != d.stop {
		return line, false
	}
	src := prefix()
	if !d.quoted && value != line && afterDocJoin(src, len(src)) {
		return line, false
	}
	joins := 0
	if !d.quoted {
		// A bare continuation contributes no text to the logical
		// line. Zsh still accepts the stop after any number of them.
		for strings.HasSuffix(src, "\n\\\n") {
			src = src[:len(src)-2]
			joins++
		}
		prev := strings.TrimSuffix(src, "\n")
		if (len(prev)-len(strings.TrimRight(prev, "\\")))%2 != 0 {
			return line, false
		}
	}
	_, err := syntax.NewParser().Parse(strings.NewReader(src), "")
	if pe, ok := err.(syntax.ParseError); ok && pe.Text == "unclosed here-document '"+d.marker+"'" {
		d.joins = joins
		return line[:len(line)-len(value)] + d.marker, true
	}
	return line, false
}

func (d literalDoc) maskHeader(buf []byte) {
	header := d.marker
	if d.quoted {
		header = "'" + header + "'"
		if len(header) > d.end-d.start {
			header = "\\" + d.marker
		}
	}
	copy(buf[d.start:d.end], header+strings.Repeat(" ", d.end-d.start-len(header)))
}

func (in *commandInput) maskDocWords(buf []byte) {
	in.pendingDocs = nil
	for _, d := range in.literalDocs {
		d.maskHeader(buf)
	}
	for i := range in.literalDocs {
		d := &in.literalDocs[i]
		d.joins = 0
		if d.marker == d.stop {
			continue
		}
		closed := false
		for pos := d.end; pos < len(buf); {
			i := bytes.IndexByte(buf[pos:], '\n')
			if i < 0 {
				break
			}
			pos += i + 1
			end := pos
			for end < len(buf) && buf[end] != '\n' {
				end++
			}
			if line, ok := d.match(string(buf[pos:end]), func() string { return string(buf[:pos]) }); ok {
				// mvdan never ends a document after an escaped
				// newline. Use same-width padding for this parse only.
				for j := 1; j <= d.joins; j++ {
					buf[pos-2*j] = ' '
				}
				copy(buf[pos:], line)
				closed = true
				break
			}
			pos = end
		}
		if !closed {
			in.pendingDocs = append(in.pendingDocs, *d)
		}
	}
}

func (in *commandInput) docLine(line string) (string, error) {
	for i, d := range in.pendingDocs {
		value := line
		if d.tabs {
			value = strings.TrimLeft(value, "\t")
		}
		if value == d.marker {
			in.docCollision = true
			return "", d.err
		}
		if revised, ok := d.match(line, func() string {
			src := in.source.String()
			return in.replayed + src[len(in.replayed):len(src)-len(line)]
		}); ok {
			if d.joins > 0 {
				in.retryDoc = true
				return "", d.err
			}
			src := in.source.String()
			in.replayed = in.replayed + src[len(in.replayed):len(src)-len(line)] + revised
			in.pendingDocs = append(in.pendingDocs[:i], in.pendingDocs[i+1:]...)
			return revised, nil
		}
	}
	return line, nil
}

func (d literalDoc) restore(src string, list []*syntax.Stmt, err error) error {
	if err != nil {
		if pe, ok := err.(syntax.ParseError); ok && pe.Text == "unclosed here-document '"+d.marker+"'" {
			pe.Text = "unclosed here-document '" + d.stop + "'"
			return pe
		}
		return err
	}
	found := false
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		r, ok := n.(*syntax.Redirect)
		if !ok || (r.Op != syntax.Hdoc && r.Op != syntax.DashHdoc) || int(r.Word.Pos().Offset()) != d.start || len(r.Word.Parts) != 1 {
			return true
		}
		// Fail closed if a prefix probe missed a stop in this body.
		// Never allow text following it to run as a substitution.
		if r.Hdoc != nil {
			start, end := int(r.Hdoc.Pos().Offset()), int(r.Hdoc.End().Offset())
			if start > end || end > len(src) {
				return false
			}
			continued := !d.quoted && afterDocJoin(src, start)
			// The parser includes the delimiter line in the source span.
			raw := src[start:end]
			raw = raw[:strings.LastIndexByte(raw, '\n')+1]
			for line := range strings.SplitSeq(raw, "\n") {
				if d.tabs {
					line = strings.TrimLeft(line, "\t")
				}
				if !continued && line == d.stop {
					return false
				}
				continued = !d.quoted && (len(line)-len(strings.TrimRight(line, "\\")))%2 != 0
			}
		}
		if d.joins > 0 {
			if r.Hdoc == nil || len(r.Hdoc.Parts) == 0 {
				return false
			}
			last, ok := r.Hdoc.Parts[len(r.Hdoc.Parts)-1].(*syntax.Lit)
			pad := strings.Repeat(" \n", d.joins)
			if !ok || !strings.HasSuffix(last.Value, pad) {
				return false
			}
			last.Value = strings.TrimSuffix(last.Value, pad)
		}
		switch p := r.Word.Parts[0].(type) {
		case *syntax.Lit:
			if d.quoted && p.Value == "\\"+d.marker {
				r.Word.Parts[0] = &syntax.SglQuoted{Left: p.Pos(), Right: conditionPos(src, d.end-1), Value: d.stop}
				found = true
			} else if !d.quoted && p.Value == d.marker {
				p.Value = d.stop
				found = true
			}
		case *syntax.SglQuoted:
			if d.quoted && p.Value == d.marker {
				if strings.Contains(d.stop, "'") {
					q := &syntax.DblQuoted{Left: p.Left, Right: p.Right, Parts: []syntax.WordPart{&syntax.Lit{ValuePos: conditionPos(src, d.start+1), Value: d.stop}}}
					r.Word.Parts[0] = q
				} else {
					p.Value = d.stop
				}
				found = true
			}
		}
		return false
	})
	if !found {
		return d.err
	}
	return nil
}

// Zsh compares the logical line, so even EN\<newline>D can end
// <<END. mvdan does not check stops after an escaped newline. Move
// the joins into temporary blank lines, keeping the byte and line
// offsets of all subsequent commands and the original source intact.
type joinedStop struct {
	start, end, word int
	revised, pad     string
}

func (in *commandInput) joinedStopLine(line string) error {
	// Until this document ends, remember its expected stop.
	// Avoid reparsing an ever longer prefix for every pair
	// of continued body lines. Recheck the parser on a possible match.
	src := in.source.String()
	end := len(src)
	at := end - len(line)
	if stop := in.joinCandidate; stop != "" && strings.TrimLeft(line, "\t") == stop {
		prev := src[:at-1]
		if (len(prev)-len(strings.TrimRight(prev, "\\")))%2 == 0 {
			in.joinCandidate, in.joinTabWord = "", 0
		}
	}
	if at < 2 || src[at-2] != '\\' || strings.HasSuffix(line, "\\") || !strings.Contains(src[:at], "<<") {
		return nil
	}
	count := 0
	for at >= 2 {
		prev := src[:at-1]
		if (len(prev)-len(strings.TrimRight(prev, "\\")))%2 == 0 {
			break
		}
		count++
		at = strings.LastIndexByte(prev, '\n') + 1
	}
	if count == 0 || at == 0 || at < len(in.replayed) {
		return nil
	}
	// A tab after a continuation is data, even for <<-. The lexer
	// skips it when testing for a delimiter and can end the document
	// early. Confirm the active header before shielding that tab.
	tab := end - len(line)
	indent := strings.TrimLeft(line, "\t")
	protect := indent != line && afterDocJoin(src, tab)
	if protect && in.joinTabWord != 0 && indent == in.joinCandidate {
		in.docTabs[tab] = in.joinTabWord
		return nil
	}
	if stop := in.joinCandidate; stop != "" && !(protect && indent == stop) && strings.ReplaceAll(strings.TrimLeft(src[at:], "\t"), "\\\n", "") != stop {
		return nil
	}
	prefix := in.replayed + src[len(in.replayed):at]
	if len(in.docTabs) != 0 {
		buf := []byte(prefix)
		for offset := range in.docTabs {
			if offset < at {
				buf[offset] = ' '
			}
		}
		prefix = string(buf)
	}
	_, err := syntax.NewParser().Parse(strings.NewReader(prefix), "")
	pe, ok := err.(syntax.ParseError)
	if !ok || !strings.HasPrefix(pe.Text, "unclosed here-document '") {
		return nil
	}
	pos := int(pe.Pos.Offset())
	if pos >= at {
		return nil
	}
	tail := strings.TrimLeft(prefix[pos:], "0123456789")
	tail, ok = strings.CutPrefix(tail, "<<")
	if !ok {
		return nil
	}
	tail, tabs := strings.CutPrefix(tail, "-")
	tail = strings.TrimLeft(tail, " \t")
	word := at - len(tail)
	raw := src[at:]
	if tabs {
		raw = strings.TrimLeft(raw, "\t")
	}
	value := strings.ReplaceAll(raw, "\\\n", "")
	// A masked header must still match its original literal stop.
	expected := value
	in.joinTabWord = 0
	in.joinCandidate = strings.TrimSuffix(strings.TrimPrefix(pe.Text, "unclosed here-document '"), "'")
	for _, d := range in.literalDocs {
		if d.start == word {
			in.joinCandidate = d.stop
			if d.quoted || d.stop != value {
				return nil
			}
			expected = d.marker
			break
		}
	}
	if tabs && protect && indent == in.joinCandidate && strings.HasPrefix(tail, indent) {
		rest := tail[len(indent):]
		if rest == "" || strings.ContainsRune(" \t\n;&|<>()", rune(rest[0])) {
			if in.docTabs == nil {
				in.docTabs = make(map[int]int)
			}
			in.joinTabWord = word
			in.docTabs[tab] = word
			return nil
		}
	}
	if expected == "" || strings.ContainsAny(expected, "\\'\"\t ") || !strings.HasPrefix(tail, expected) || pe.Text != "unclosed here-document '"+expected+"'" {
		return nil
	}

	// Keep indentation off the stop line and include the padding
	// in the first blank line instead.
	pad := strings.Repeat(" ", end-at-len(raw)) + strings.Repeat(" \n", count)
	revised := pad + value
	in.joinedStops = append(in.joinedStops, joinedStop{at, end, word, revised, pad})
	in.retryDoc = true
	return pe
}

func (s joinedStop) restore(list []*syntax.Stmt) error {
	found := false
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		r, ok := n.(*syntax.Redirect)
		if !ok || r.Hdoc == nil || int(r.Word.Pos().Offset()) != s.word || quotedDelimiter(r) || len(r.Hdoc.Parts) == 0 {
			return true
		}
		last, ok := r.Hdoc.Parts[len(r.Hdoc.Parts)-1].(*syntax.Lit)
		if ok && strings.HasSuffix(last.Value, s.pad) {
			last.Value = strings.TrimSuffix(last.Value, s.pad)
			found = true
		}
		return false
	})
	if !found {
		return errors.New("invalid continued here-document delimiter")
	}
	return nil
}

// Protect tabs as the reader streams them to the lexer. Replaying a
// document for every lookalike would exhaust the parser retry budget.
// Restore only in the same unquoted <<- body, before running any code.
func (in *commandInput) restoreDocTabs(list []*syntax.Stmt) error {
	remaining := len(in.docTabs)
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		r, ok := n.(*syntax.Redirect)
		if !ok || r.Op != syntax.DashHdoc || r.Hdoc == nil || quotedDelimiter(r) {
			return true
		}
		for _, part := range r.Hdoc.Parts {
			lit, ok := part.(*syntax.Lit)
			if !ok || !strings.HasPrefix(lit.Value, " ") {
				continue
			}
			if word, ok := in.docTabs[int(lit.Pos().Offset())]; ok && word == int(r.Word.Pos().Offset()) {
				lit.Value = "\t" + lit.Value[1:]
				remaining--
			}
		}
		return true
	})
	if remaining != 0 {
		return errors.New("invalid continued here-document tab")
	}
	return nil
}
