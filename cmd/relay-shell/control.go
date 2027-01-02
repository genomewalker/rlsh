package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"weak"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Fold a chain of simple subscripts into nested parameters. Only hide
// complete source indices, never quoted words or command substitutions.
// The final index stays in the normal arithmetic parser.
var chainIndex = regexp.MustCompile(`^\[(?:[@*]|(?:[+-]?[0-9]+|\$?[a-zA-Z_][a-zA-Z_0-9]*)(?:,(?:[+-]?[0-9]+|\$?[a-zA-Z_][a-zA-Z_0-9]*(?:[-+][0-9]+)?))?)\]$`)

// A signed scalar can supply the operator after a length in arithmetic.
// Only join a complete pair of simple expansions. The second parameter
// remains a real parser node, and its value is checked at evaluation.
var lengthOffset = regexp.MustCompile(`\$\(\([ \t]*\$#[a-zA-Z_][a-zA-Z_0-9]*([ \t]+)$`)
var offsetEnd = regexp.MustCompile(`^\$[a-zA-Z_][a-zA-Z_0-9]*[ \t]*\)\)`)

var errBareBackground = errors.New("parse error near `&'")

// Feed exactly one physical line per read. The parser requests more only
// for unfinished syntax. Keep the original text for jobs and the journal.
type commandInput struct {
	docCollision, retryDoc   bool
	joinedStops              []joinedStop
	joinCandidate            string
	joinTabWord              int
	docTabs                  map[int]int // protected tab offset -> delimiter word offset
	literalDocs, pendingDocs []literalDoc
	commandBudget            *int
	commandLines             map[int]int
	rest                     string
	source                   strings.Builder
	next                     func() (string, error)
	apostrophes              map[int]bool
	parseGrammar
	reserved       map[int]string
	multiNames     map[int]string
	comparisonScan int
	comparisonCost int
	comparisonErr  error
	replayed       string
	regexCost      int
	wordCost       int
	testWords      map[int]string
}

func (in *commandInput) Read(p []byte) (int, error) {
	if in.rest == "" {
		// A bare ]] cannot supply a missing comparison operand. Do not
		// ask an interactive reader for another line after this error.
		if err := in.missingComparison(); err != nil {
			return 0, err
		}
		if err := in.readLine(); err != nil {
			return 0, err
		}
		in.maskTestWords()
		in.maskRegexComments()
	}
	n := copy(p, in.rest)
	in.rest = in.rest[n:]
	return n, nil
}

func (in *commandInput) readLine() error {
	line, err := in.next()
	if err != nil {
		return err
	}
	if !in.disabled["repeat"] && strings.Contains(line, "repeat") {
		line = prepareRepeat(in.source.String()+"\n", line, in.next)
	}
	if strings.ContainsAny(line, "{}") {
		line = prepareAnonymous(in.source.String()+"\n", line, in.disabled)
		line = in.compactGroups(in.source.String()+"\n", line)
	}
	in.source.WriteByte('\n')
	in.source.WriteString(line)
	if err := in.joinedStopLine(line); err != nil {
		return err
	}
	if _, masked := in.docTabs[in.source.Len()-len(line)]; masked {
		line = " " + line[1:]
	}
	if len(in.pendingDocs) > 0 {
		revised, err := in.docLine(line)
		if err != nil {
			return err
		}
		line = revised
	}
	in.rest = in.parserLine(line) + "\n"
	in.prepareDocHeader()
	return nil
}

func parseCommand(first string, next func() (string, error)) ([]*syntax.Stmt, string, error) {
	list, full, _, err := parseSource(first, next, parseGrammar{}, requireDelimiter, false, nil)
	return list, full, err
}

func parseInput(first string, next func() (string, error), short bool, grammar parseGrammar, newline *bool) ([]*syntax.Stmt, string, error) {
	disabled := grammar.disabled
	if !disabled["repeat"] {
		first = prepareRepeat("", first, next)
	}
	original := first
	for tries := 0; ; tries++ {
		list, src, err := parsePreparedInput(first, next, short, grammar, original)
		if tries < 64 && !disabled["foreach"] && strings.Contains(src, "foreach") {
			revised, changed, problem := prepareForeach(src, next, 0, 0)
			if problem != nil {
				return nil, revised, problem
			}
			if changed {
				first = revised
				continue
			}
		}
		if err == nil && !disabled["end"] && strings.Contains(src, "end") {
			err = strayEnd(list, src)
		}
		pe, ok := err.(syntax.ParseError)
		if !ok || tries >= 64 {
			return list, src, err
		}
		// Retain consumed continuations even when a short form fails,
		// so diagnostics point to the last word actually read.
		var rest strings.Builder
		read := func() (string, error) {
			line, err := next()
			if err == nil {
				rest.WriteByte('\n')
				rest.WriteString(line)
			}
			return line, err
		}
		var revised string
		switch {
		case pe.Text == statementSeparatorError:
			if at := int(pe.Pos.Offset()); !disabled["if"] && at < len(src) && src[at] == '{' && !shortWhileHeader(src[:at], disabled) {
				var problem error
				revised, ok, problem = prepareBraceIf(src, at, read, newline, grammar)
				if problem != nil {
					return nil, src + rest.String(), problem
				}
				break
			}
			revised, ok = prepareShortCondition(src, &pe, read, newline, grammar)
			err = pe
		case !disabled["for"]:
			if grammar.noShortLoops && pe.Text == forBodyError {
				return list, src, disabledForBody(src, pe)
			}
			revised, ok = prepareShortFor(src, &pe, read, newline, grammar)
			err = pe
		default:
			return list, src, err
		}
		if !ok {
			src += rest.String()
			// Once short-form recovery has failed, an adjacent word in
			// a then-list consumes one more token before reporting it.
			if pe.Text == statementSeparatorError && int(pe.Pos.Offset()) < len(src) && strings.Contains(src, "then") && inThenList(src, pe) {
				at := int(pe.Pos.Offset())
				if word := diagnosticWord(src[at:]); word != "" {
					if next := diagnosticWord(strings.TrimLeft(src[at+len(word):], " \t")); next != "" {
						err = conditionNear(src, at, next)
					}
				}
			}
			if pe.Text == forBodyError {
				if _, probeErr := probeGroups(src); probeErr != nil {
					if e, ok := probeErr.(syntax.ParseError); ok && unexpectedOperator(src, e) != "" {
						err = e
					}
				}
			}
			return list, src, err
		}
		first = revised
	}
}

func parsePrepared(first string, next func() (string, error), short bool, grammar parseGrammar) ([]*syntax.Stmt, string, error) {
	return parsePreparedInput(first, next, short, grammar, first)
}

func parsePreparedInput(first string, next func() (string, error), short bool, grammar parseGrammar, original string) ([]*syntax.Stmt, string, error) {
	if strings.ContainsAny(first, "{}") {
		first = prepareAnonymous("", first, grammar.disabled)
		first = grammar.compactGroups("", first)
	}
	in := &commandInput{next: next, parseGrammar: grammar}
	in.source.WriteString(first)
	in.rest = in.parserLine(first) + "\n"
	list, src, err := parseShell(in, short, false)
	if e, ok := err.(syntax.ParseError); ok {
		err = in.branchError(src, original, e)
	}
	return list, src, err
}

func parseShell(in *commandInput, short, probe bool) ([]*syntax.Stmt, string, error) {
	in.prepareDocHeader()
	var parser *syntax.Parser
	var result []*syntax.Stmt
	empty := map[int]bool{}
	tails := map[int]bool{}
	bare := map[int]bool{}
	bodies := map[int]bool{}
	consume := func(stmts []*syntax.Stmt) bool {
		if parser.Incomplete() {
			return true
		}
		result = stmts
		if result == nil && len(empty) > 0 {
			// A completed empty list is distinct from incomplete input.
			result = []*syntax.Stmt{}
		}
		return false
	}
	parse := func(lang syntax.LangVariant) error {
		if probe {
			f, err := syntax.NewParser(syntax.Variant(lang), syntax.RecoverErrors(64)).Parse(strings.NewReader(in.rest), "")
			result = f.Stmts
			return err
		}
		in.maskTestWords()
		in.maskRegexComments()
		parser = syntax.NewParser(syntax.Variant(lang))
		if in.next == nil {
			// Printed child programs may contain multiple complete commands.
			f, err := parser.Parse(strings.NewReader(in.rest), "")
			if err == nil {
				result = f.Stmts
			}
			return err
		}
		return parser.Interactive(in, consume)
	}
	err := parse(syntax.LangBash)
	// Only mask syntax at a parser-reported error, never a lookalike in
	// literal data. Keep byte positions stable for jobs, functions and
	// diagnostics. Cap the number of reparses of a single statement.
	iterators := map[int]string{}
	always := map[int]bool{}
	suffix := map[int]bool{}
	clobber := map[int]bool{}
	fileSubs := map[int]bool{}
	positions := map[int]string{}
	inlineArrays := map[int]*syntax.Assign{}
	inlineIndexes := map[int]int{}
	separators := map[int]int{}
	masks := map[int]string{}
	qualifiers := map[int]string{}
	// A filter suffix becomes part of the variable name for one parse.
	// Require the corresponding parameter node before accepting the input.
	filters := map[int]string{}
	groups := map[int]string{}
	splitCommands := map[int]int{}
	commandFlags := map[int]string{}
	searches := map[int]bool{}
	writeSearches := map[int]bool{}
	keyIndexes := map[int]string{}
	mathNames := map[int]string{}
	targets := targetMasks{}
	operators := operatorMasks{}
	calls := mathCalls{}
	unknown := unknownTests{}
	braces := map[int]bool{}
	brokenDocs := map[int]syntax.ParseError{}
	offsets := map[int]int{}
	arrayPrefixes := map[int]string{}
	arrayAppends := map[int]bool{}
	arraySlices := map[int]int{}
	modifierMasks := map[int]bool{}
	emptyIndexes := map[int]bool{}
	chains := map[int]int{}
	var breaks []testBreak
	var closerCommands bool
	replay := func(lang syntax.LangVariant) error {
		buf := []byte(in.source.String())
		in.maskReserved(buf)
		in.maskFunctionNames(buf)
		for pos, names := range iterators {
			copy(buf[pos:], strings.Repeat("_", len(names)))
		}
		for pos := range always {
			copy(buf[pos:], "|     ")
		}
		for pos := range in.apostrophes {
			buf[pos] = '.'
		}
		for pos := range bodies {
			buf[pos] = ';'
		}
		for pos := range bare {
			buf[pos] = ':'
		}
		for pos := range tails {
			copy(buf[pos:], "; ")
		}
		for pos := range empty {
			buf[pos] = ' '
		}
		for _, pos := range separators {
			buf[pos] = ' '
		}
		for pos, name := range mathNames {
			buf[pos] = '_'
			if strings.HasPrefix(name, "#") {
				buf[pos+1] = '_'
			}
		}
		for pos := range positions {
			buf[pos] = '_'
		}
		for pos := range fileSubs {
			buf[pos] = '<'
		}
		for pos := range clobber {
			buf[pos] = '|'
		}
		for pos := range suffix {
			buf[pos] = ' '
		}
		// Let the Bash parser handle [key]+=value as [key ]=value.
		// Confirm that the rewritten bracket belongs to an array below.
		for pos := range arrayAppends {
			buf[pos], buf[pos+1] = ' ', ']'
		}
		for at, word := range masks {
			fill := "_"
			// A placeholder next to $name must not extend its identifier.
			if arrayPrefixes[at] != "" || qualifiers[at+len(word)] != "" || dotGroup(groups[at]) {
				fill = "."
			}
			copy(buf[at:], strings.Repeat(fill, len(word)))
			// A name cannot contain literal newlines. Use continuations
			// inside its placeholder, preserving the suffix position.
			if n := in.commandLines[at]; n > 0 {
				end := at + strings.LastIndexByte(word, '\n') + 1
				copy(buf[end-2*n:end], strings.Repeat("\\\n", n))
			}
		}
		// Parse the substitution as the operand of a temporary
		// default operator. Its command remains in the normal AST.
		for at, flag := range commandFlags {
			buf[at+len(flag)-1] = '-'
		}
		// Hide only independently parsed array values. A quoted word
		// preserves line breaks and byte offsets for the outer parser.
		for _, a := range inlineArrays {
			start, end := a.Array.Lparen.Offset(), a.Array.Rparen.Offset()
			buf[start], buf[end] = '\'', '\''
			for i := start + 1; i < end; i++ {
				if buf[i] != '\n' {
					buf[i] = ' '
				}
			}
		}
		for pos := range braces {
			buf[pos] = '.'
		}
		for pos := range brokenDocs {
			buf[pos+1] = '_'
		}
		operators.apply(buf)
		calls.apply(buf)
		targets.apply(buf)
		unknown.apply(buf)
		for _, br := range breaks {
			br.apply(buf)
		}
		in.testWords = nil
		in.wordCost = 0
		in.joinCandidate, in.joinTabWord = "", 0
		for tab := range in.docTabs {
			buf[tab] = ' '
		}
		for _, stop := range in.joinedStops {
			copy(buf[stop.start:stop.end], stop.revised)
		}
		in.maskDocWords(buf)
		in.replayed = string(buf)
		in.rest = in.replayed + "\n"
		in.prepareDocHeader()
		result = nil
		return parse(lang)
	}

	for attempts := 0; attempts < 128; attempts++ {
		if in.docCollision || in.retryDoc {
			if attempts == 127 {
				return nil, in.source.String(), errors.New("too many here-document collisions")
			}
			if in.docCollision {
				in.literalDocs = nil
			}
			in.docCollision, in.retryDoc = false, false
			err = replay(syntax.LangBash)
			continue
		}
		if e, ok := err.(syntax.ParseError); ok && e.Text == heredocParamError && attempts < 127 {
			src := in.source.String()
			if pos := incompleteDocParam(in.replayed+src[len(in.replayed):], e, probe); pos >= 0 {
				brokenDocs[pos] = e
				err = replay(syntax.LangBash)
				continue
			}
		}
		// An apparent block terminator can abort the parse before it
		// returns the preceding parameter. Recover its prefix for
		// delimiter locations only, then reparse the complete input.
		candidates := result
		if e, ok := err.(syntax.ParseError); ok && e.Text == `"}" can only be used to close a block` && strings.Contains(in.source.String(), "${") {
			src := in.replayed
			if src == "" {
				src = in.source.String()
			}
			if end := int(e.Pos.Offset()); end < len(src) {
				f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(src[:end]), "")
				candidates = f.Stmts
			}
		}
		if err == nil && !probe && in.regexCost > 0 {
			err = in.unmaskedRegexComment(result)
		}
		if at := defaultBrace(candidates, in.source.String(), braces); at >= 0 {
			if attempts == 127 {
				return nil, in.source.String(), errors.New("too many parameter delimiters")
			}
			braces[at] = true
			err = replay(syntax.LangBash)
			continue
		}
		if src := in.source.String(); (strings.Contains(src, "]=") || strings.Contains(src, "]+=")) && maskSplitAssignments(result, src, err, masks, groups, splitCommands) {
			err = replay(syntax.LangBash)
			continue
		}
		if src := in.source.String(); err == nil && (strings.Contains(src, "*(") || strings.Contains(src, "?(")) && maskMixedExtGlobs(result, src, masks, groups) {
			err = replay(syntax.LangBash)
			continue
		}
		if err == nil && strings.ContainsAny(in.source.String(), "<>") && maskNumericRedirects(result, in.source.String(), masks, groups) {
			err = replay(syntax.LangBash)
			continue
		}
		if err == nil && strings.Contains(in.source.String(), "=") && maskPositionals(result, in.source.String(), positions) {
			err = replay(syntax.LangBash)
			continue
		}
		// Zsh let is a regular builtin. Have the parser locate command
		// tokens first, then parse their arguments as ordinary shell words.
		if strings.Contains(in.source.String(), "let") && maskLet(in.source.String(), result, err, masks, groups) {
			err = replay(syntax.LangBash)
			continue
		}
		// Bash treats >!file as a redirect to !file. Only rewrite an
		// adjacent ! after the parser identifies the output operator.
		if err == nil && strings.Contains(in.source.String(), ">!") {
			src := in.source.String()
			count := len(clobber)
			for _, st := range result {
				syntax.Walk(st, func(n syntax.Node) bool {
					if r, ok := n.(*syntax.Redirect); ok && r.Op == syntax.RdrOut {
						at := int(r.OpPos.Offset()) + 1
						if at < len(src) && src[at] == '!' {
							clobber[at] = true
						}
					}
					return true
				})
			}
			if len(clobber) != count {
				err = replay(syntax.LangBash)
				continue
			}
		}
		if original := in.source.String(); strings.Contains(original, "else") || strings.Contains(original, "elif") || strings.Contains(original, "fi") {
			src := in.replayed + original[len(in.replayed):]
			if strings.ContainsAny(src, "=<>") {
				if at := branchSeparator(src, result, err, in.disabled); at >= 0 && !bodies[at] {
					bodies[at] = true
					err = replay(syntax.LangBash)
					continue
				}
			}
			if !in.disabled["else"] && strings.Contains(src, "else") {
				if pos := misplacedElse(src, result, err); pos.IsValid() {
					err = syntax.ParseError{Pos: pos, Text: `"else" can only be used in an if`}
				}
			}
		}
		if maskDisown(in.source.String(), result, err, suffix) {
			err = replay(syntax.LangBash)
			continue
		}
		e, ok := err.(syntax.ParseError)
		if !ok {
			break
		}
		at := int(e.Pos.Offset())
		src := in.source.String()
		if at < 0 || at >= len(src) || masks[at] != "" {
			break
		}
		// Recover only from a rejected token. Validate the word's
		// first AST part before accepting a file substitution below.
		if pos := fileSubstitutionToken(src, at, e.Text); pos >= 0 && !fileSubs[pos] {
			fileSubs[pos] = true
			err = replay(syntax.LangBash)
			continue
		}
		if e.Text == "expansions not allowed in heredoc words" && attempts < 127 {
			if d, ok := literalDocWord(in.replayed+src[len(in.replayed):], e); ok {
				in.literalDocs = append(in.literalDocs, d)
				err = replay(syntax.LangBash)
				continue
			}
		}
		// Zsh recognizes ]] only inside a test. Replay a rejected command
		// word as a literal, preserving its exact spelling in the AST.
		if e.Text == rejectedTestCloser && strings.HasPrefix(src[at:], "]]") {
			closerCommands = true
			masks[at], groups[at] = "]]", "]]"
			err = replay(syntax.LangBash)
			continue
		}
		// A closing reserved word can directly follow a bare !.
		// Confirm that the prefix really ends in a negation, not an
		// argument, quoted text or a disabled reserved word.
		if at > 1 && strings.Contains(e.Text, "can only be used") && (src[at-1] == ' ' || src[at-1] == '\t') && !bodies[at-1] {
			prefix := (in.replayed + src[len(in.replayed):])[:at]
			if strings.HasSuffix(strings.TrimRight(prefix, " \t"), "!") && !in.disabled["!"] {
				_, problem := syntax.NewParser().Parse(strings.NewReader(prefix), "")
				if pe, ok := problem.(syntax.ParseError); ok && pe.Text == loneNegation && int(pe.Pos.Offset()) == len(strings.TrimRight(prefix, " \t"))-1 {
					bodies[at-1] = true
					err = replay(syntax.LangBash)
					continue
				}
			}
		}
		if e.Text == loneNegation && src[at] == '!' && !bare[at] && invalidNegation(src, e) == "" {
			bare[at] = true
			err = replay(syntax.LangBash)
			continue
		}
		if e.Text == forHeaderError && !in.disabled["for"] {
			if pos, names, block := iteratorNames(src, at); names != "" && iterators[pos] == "" {
				iterators[pos] = names
				if block {
					bodies[pos+len(names)] = true
				}
				err = replay(syntax.LangBash)
				continue
			}
		}
		if !probe && !in.disabled["[["] && strings.HasSuffix(e.Text, " must be followed by a word") {
			if br, ok := in.testContinuation(e, breaks); ok {
				if br.invalid != nil {
					return nil, in.source.String(), br.invalid
				}
				breaks = append(breaks, br)
				err = replay(syntax.LangBash)
				continue
			}
		}
		if !probe && !in.disabled["[["] && e.Text == "reached LitWord without matching ( with )" {
			// Use the replayed spelling, including unary operators
			// that Zsh accepts as words before a closing delimiter.
			if line := missingTestParenLine(in.testPrefix(len(src)), at); line > 0 {
				e.Pos = syntax.NewPos(uint(at), uint(line), e.Pos.Col())
				e.Text = missingComparisonPrefix + "parse error near `]]'"
				return nil, src, e
			}
		}
		if !in.disabled["[["] && (isTestOperatorError(e) || e.Text == "test operator words must consist of a single literal") {
			masked, invalid := unknown.mask(in, e)
			if invalid != nil {
				return nil, in.source.String(), invalid
			}
			if masked {
				in.comparisonScan = 0
				err = replay(syntax.LangBash)
				continue
			}
		}
		// In ${name::=word}, let the parser read the first colon as
		// part of the name. Handle this before targets.mask, since
		// a preceding ? can make the = look like an arithmetic write.
		if at >= 2 && src[at-2:at+1] == "::=" && masks[at-2] == "" {
			start := at - 2
			// A subscript must end the parsed name. Keep the
			// source index with the colon for child serialization.
			if start > 0 && src[start-1] == ']' {
				open := strings.LastIndexByte(src[:start-1], '[')
				if open <= 0 || masks[open] != "" || forcedIndex(src[open:start]) == nil {
					break
				}
				// The whole index now travels as source text and is
				// parsed by forcedIndex instead of the outer parser.
				for pos := range operators {
					if open < pos && pos < start {
						delete(operators, pos)
					}
				}
				start = open
			}
			masks[start] = src[start : at-1]
			filters[at-1] = masks[start]
			err = replay(syntax.LangBash)
			continue
		}
		if calls.recover(src, e) || operators.mask(src, err) || targets.mask(src, err, operators) {
			err = replay(syntax.LangBash)
			continue
		}
		if e.Text == "not a valid arithmetic operator: $" && offsets[at] == 0 && offsetEnd.MatchString(src[at:]) {
			if loc := lengthOffset.FindStringSubmatchIndex(src[:at]); loc != nil {
				masks[loc[2]] = src[loc[2]:at]
				offsets[at] = loc[2]
				err = replay(syntax.LangBash)
				continue
			}
		}
		// Defer [] until expansion, when we know whether the key
		// belongs to a map and whether the reference was quoted.
		if e.Text == "[ must be followed by an expression" && strings.HasPrefix(src[at:], "[]") {
			masks[at] = "[]"
			emptyIndexes[at+2] = true
			err = replay(syntax.LangBash)
			continue
		}
		// Bash only allows subscripts on identifiers. Use a same-width
		// name for a braced positional and restore it on the parameter
		// node, leaving the index to the normal arithmetic/search parser.
		if e.Text == "cannot index a special parameter name" && src[at] == '[' {
			start := at
			if at > 0 && (src[at-1] == '@' || src[at-1] == '*') {
				start--
			} else {
				for start > 0 && src[start-1] >= '0' && src[start-1] <= '9' {
					start--
				}
			}
			if !positionalName(src[start:at]) || masks[start] != "" {
				break
			}
			masks[start] = src[start:at]
			if sub, _ := searchSpan(src[at:]); sub != "" {
				masks[at+1] = sub
				searches[at+1] = true
			}
			err = replay(syntax.LangBash)
			continue
		}
		if !always[at] && strings.HasPrefix(src[at:], "always") && e.Text == "statements must be separated by &, ; or a newline" && (len(src) == at+6 || strings.ContainsRune(" \t\n", rune(src[at+6]))) {
			always[at] = true
			err = replay(syntax.LangBash)
			continue
		}
		// A length expansion reports conflicting operators at the colon,
		// while a normal expansion points to the following operator.
		if src[at] == ':' && at+1 < len(src) && strings.ContainsRune("|*^", rune(src[at+1])) && e.Text == "cannot combine multiple parameter expansion operators" {
			at++
		}
		// A preceding numeric assignment can hide an array RHS. Ask
		// the parser which word started the call before the parenthesis.
		if src[at] == '(' && e.Text == "a command can only contain words and redirects; encountered (" {
			prefix := []byte(src[:at])
			for pos := range positions {
				if pos < len(prefix) {
					prefix[pos] = '_'
				}
			}
			if f, errPrefix := syntax.NewParser().Parse(strings.NewReader(string(prefix)), ""); errPrefix == nil && maskPositionals(f.Stmts, src, positions) {
				err = replay(syntax.LangBash)
				continue
			}
		}
		// A numeric word after an array looks like a command. Accept
		// only a complete array followed by a confirmed assignment.
		if e.Text == "inline variables cannot be arrays" && positions[at] != "" {
			if pos, key := afterPositionalArray(src, at); key != "" && positions[pos] == "" {
				positions[pos] = key
				err = replay(syntax.LangBash)
				continue
			}
		}
		if e.Text == "inline variables cannot be arrays" && inlineArrays[at] == nil && positions[at] == "" {
			// Hide only the subscript. The outer parser still handles
			// the entire RHS, including quotes and substitutions. Restore
			// the index only on an assignment spanning the exact mask.
			input := src
			if open := strings.IndexByte(src[at:], '['); open > 0 && namePattern.MatchString(src[at:at+open]) {
				open += at
				if masks[open] == "" {
					if token := prefixIndex(src[open:]); token != "" {
						masks[open] = token
						inlineIndexes[at] = open
						err = replay(syntax.LangBash)
						continue
					}
				} else if arraySlices[open+len(masks[open])+1] == open || arraySlices[open+len(masks[open])+2] == open {
					// A slice with a list RHS already had its index masked.
					input = src[:open] + strings.Repeat("_", len(masks[open])) + src[open+len(masks[open]):]
				}
			}
			if a := inlineArray(input, at); a != nil {
				inlineArrays[at] = a
				err = replay(syntax.LangBash)
				continue
			}
		}
		// A numeric array assignment looks like a malformed function
		// definition to Bash. Declaration builtins reject decimal names
		// during parsing. Verify both placeholders as assignment nodes.
		if positions[at] == "" && (e.Text == "invalid var name" || e.Text == `"foo(" must be followed by )` || e.Text == `"foo()" must be followed by a statement`) {
			if key := decimalAssignment(src[at:]); key != "" {
				positions[at] = key
				err = replay(syntax.LangBash)
				continue
			}
		}
		// Zsh allows an optional semicolon after a background operator.
		// Confirm the exact terminator on the final parse below.
		if src[at] == ';' && !strings.HasPrefix(src[at:], ";;") && !strings.HasPrefix(src[at:], ";&") {
			end := len(strings.TrimRight(src[:at], " \t"))
			if suffix[end-1] {
				end--
			}
			if end > 0 && src[end-1] == '&' && separators[end] == 0 {
				separators[end] = at
				err = replay(syntax.LangBash)
				continue
			}
		}
		current := in.replayed
		if len(current) < len(src) {
			// A replay may have requested further physical lines.
			current += src[len(current):]
		}
		if pos := emptyBody(current, e); pos >= 0 && !bodies[pos] {
			bodies[pos] = true
			err = replay(syntax.LangBash)
			continue
		}
		if pos := logicalTail(current, e); pos >= 0 && !tails[pos] {
			if strings.HasPrefix(current[skipListSpace(current, pos+2):], ";;") {
				empty[pos], empty[pos+1] = true, true
			} else {
				tails[pos] = true
			}
			err = replay(syntax.LangBash)
			continue
		}
		if pos := emptySeparator(current, e); pos >= 0 && !empty[pos] {
			empty[pos] = true
			err = replay(syntax.LangBash)
			continue
		}
		var mask string
		if e.Text == "arrays cannot be nested" && at > 0 && src[at-1:at+1] == "=(" {
			// Bash rejects name[index]=(words). Mask only the subscript,
			// then require an array assignment at this exact parenthesis.
			end := at - 1
			if end > 0 && src[end-1] == '+' {
				end--
			}
			if end < 3 || src[end-1] != ']' || arraySlices[at] != 0 {
				break
			}
			open := strings.LastIndexByte(src[:end-1], '[')
			for i := range writeSearches {
				if i+len(masks[i]) == end-1 {
					open = i - 1
				}
			}
			if open <= 0 || end-open > 4098 || masks[open] != "" || strings.ContainsAny(src[open:end], "\r\n") {
				break
			}
			arraySlices[at] = open
			at, mask = open, src[open:end]
		} else if probe && src[at] == '}' && strings.Contains(e.Text, "can only be used to close a block") {
			mask = "}"
		} else if src[at] == '=' && e.Text == "array element values must be words" {
			// Accept only a leading equals sign in a verified array word.
			mask = "="
			arrayPrefixes[at] = mask
		} else if src[at] == '[' && e.Text == `"[x]" must be followed by =` ||
			at > 0 && src[at-1] == '[' && strings.HasPrefix(src[at:], "[:") && e.Text == "[ must follow a name" ||
			at > 1 && src[at-2:at+1] == "[[:" && e.Text == "ternary operator missing ? before :" {
			// Bash treats a leading bracket as an assignment subscript.
			// Recover only inside a verified array word, never [key]=value.
			if src[at] == ':' {
				at -= 2
			} else if e.Text == "[ must follow a name" {
				at--
			}
			if masks[at] != "" {
				break
			}
			if end := strings.IndexByte(src[at:], ']'); end > 1 && strings.HasPrefix(src[at+end:], "]+=") && !arrayAppends[at+end] {
				arrayAppends[at+end] = true
				err = replay(syntax.LangBash)
				continue
			}
			// Include adjacent opening brackets so the placeholder
			// cannot itself become a subscripted variable.
			end := at + 1
			for i := end; i < len(src); i++ {
				c := src[i]
				if c == '[' {
					end = i + 1
					continue
				}
				if c != ']' && c != ':' && c != '-' && c != '!' && c != '^' && c != '_' && !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
					break
				}
			}
			mask = src[at:end]
			arrayPrefixes[at] = mask
		} else if e.Text == "not a valid parameter expansion operator: [" && at > 0 && src[at-1] == ']' {
			start := strings.LastIndexByte(src[:at], '[')
			if start < 0 || masks[start] != "" {
				break
			}
			if !chainIndex.MatchString(src[start:at]) {
				// A range with a flagged endpoint is already masked as
				// a search. The chain now owns the entire first index.
				if !searches[start+1] || masks[start+1] != src[start+1:at-1] || searchSubscript(src[start:at]) != masks[start+1] {
					break
				}
				delete(masks, start+1)
				delete(searches, start+1)
			}
			chains[at] = start
			// The second index may be a pattern rather than arithmetic.
			// Mask it while its original opening bracket is still known.
			if sub := searchSubscript(src[at:]); sub != "" && masks[at+1] == "" {
				masks[at+1] = sub
				searches[at+1] = true
			}
			mask, at = src[start:at], start
		} else if pos, sub := modifierMask(src, at); sub != "" && masks[pos] == "" {
			at, mask = pos, sub
			modifierMasks[pos] = true
		} else if pos, key := literalBracketKey(src, at); key != "" && masks[pos] == "" {
			at, mask = pos, key
			keyIndexes[at] = mask
		} else if pos, key := literalPunctuatedKey(src, at); key != "" && masks[pos] == "" {
			at, mask = pos, key
			keyIndexes[at] = mask
		} else if key := literalJobSelector(src, at); key != "" && masks[at] == "" {
			mask = key
			keyIndexes[at] = mask
		} else if pos, key := trailingIndex(src, e); key != "" && masks[pos] == "" {
			at, mask = pos, key
			keyIndexes[at] = mask
		} else if e.Text == "- must be followed by an expression" && strings.HasPrefix(src[at:], "-]") {
			// A trailing dash in a literal associative key is data.
			// Confirm the entire subscript on the final parse.
			open := strings.LastIndexByte(src[max(0, at-4096):at], '[')
			if open < 0 {
				break
			}
			start := max(0, at-4096) + open + 1
			key := src[start : at+1]
			if masks[start] != "" || !dashedKey.MatchString(key) {
				break
			}
			at, mask = start, key
			keyIndexes[at] = mask
		} else if key := nestedKeyIndex(src, at); e.Text == "[ must follow a name" && key != "" && masks[at] == "" {
			mask = key
			keyIndexes[at] = mask
		} else if open := mathSubscriptOffset(src, in.replayed, e); open >= 0 && masks[open] == "" && maskMathName(src, open, mathNames, masks, searches) {
			err = replay(syntax.LangBash)
			continue
		} else if pos, sub := assignmentSearchAt(src, at); sub != "" && masks[pos] == "" {
			at, mask = pos, sub
			writeSearches[at] = true
		} else if pos, sub := searchAt(src, at); sub != "" && masks[pos] == "" {
			at, mask = pos, sub
			searches[at] = true
		} else if at >= 2 && src[at-2:at] == "$"+"{" {
			mask = in.nestedMask(at)
			src = in.source.String()
			// An inner parameter can contain both colons and braces.
			// Use its validated boundary to find the outer modifier.
			if mask != "" {
				if pos, tail := nestedModifier(src, at+len(mask)); tail != "" {
					masks[pos] = tail
					modifierMasks[pos] = true
				}
			}
			// A nameless default is an unset parameter. Mask the colon
			// as its name and leave the operand to the normal word parser.
			if strings.HasPrefix(src[at:], ":-") || strings.HasPrefix(src[at:], ":+") {
				mask = ":"
			}
			if mask == "" {
				mask = flagPrefix(src[at:])
			}
			// A group here can only introduce parameter flags. Do not
			// let glob recovery mask malformed flags followed by # or *.
			if mask == "" && src[at] == '(' {
				break
			}
			if strings.HasPrefix(mask, "(") && strings.HasPrefix(src[at+len(mask):], "$(") {
				commandFlags[at] = mask
				masks[at] = mask
				err = replay(syntax.LangBash)
				continue
			}
			// A special parameter next to a masked flag would otherwise
			// parse as an operator on the placeholder variable.
			if pos := at + len(mask); mask != "" && !strings.HasSuffix(mask, "}") && pos < len(src) && (strings.ContainsRune("@*?$#!", rune(src[pos])) || src[pos] == '-' && mask != ":" || src[pos] == '+' && strings.HasPrefix(mask, "(")) {
				mask += src[pos : pos+1]
			}
		} else if at >= 3 && src[at-3:at] == "$"+"{#" && (strings.HasPrefix(src[at:], "$"+"{") || strings.HasPrefix(src[at:], "$(")) {
			mask = in.nestedMask(at)
			src = in.source.String()
		} else if e.Text == "cannot combine multiple parameter expansion operators" {
			// Zsh measures the result of the operator. Hide only the
			// length marker, keeping all operands in the normal parser.
			start := strings.LastIndex(src[:at], "$"+"{#")
			if start >= 0 && start+3 < at && masks[start+2] == "" {
				name := src[start+3 : at]
				if i := strings.IndexByte(name, '['); i >= 0 && strings.HasSuffix(name, "]") {
					name = name[:i]
				}
				if namePattern.MatchString(name) {
					at, mask = start+2, "#"
				}
			}
		} else if at > 0 && strings.HasPrefix(src[at-1:], ":#") {
			// The Bash parser rejects a length plus a prefix operator.
			// Preserve the length marker as part of this filter's name.
			start := strings.LastIndex(src[:at-1], "$"+"{#")
			if start >= 0 && namePattern.MatchString(src[start+3:at-1]) && masks[start+2] == "" {
				at, mask = start+2, "#"
			}
		} else if at > 0 && e.Text == "/ must follow an expression" && strings.HasPrefix(src[at-1:], ":/") {
			// Leave both pattern and replacement in the parser. Only
			// restore the colon on a confirmed parameter name.
			end := at
			at--
			if at > 0 && src[at-1] == ']' {
				if i := strings.LastIndexByte(src[:at-1], '['); i >= 0 && interleaveIndex(src[i:at]) != "" {
					at = i
				}
			} else if at >= 3 && src[at-3:at-1] == "$"+"{" && strings.ContainsRune("@*", rune(src[at-1])) {
				masks[at-1] = src[at-1 : at]
			}
			mask = src[at:end]
			filters[end] = mask
		} else if strings.HasPrefix(src[at:], ":#") {
			mask = ":"
			filters[at+1] = mask
		} else if at > 0 && src[at-1] == ':' && strings.ContainsRune("|*^", rune(src[at])) {
			end := strings.IndexByte(src[at:], '}')
			if end > 0 {
				start := at - 1
				op := src[start : at+end]
				if _, ok := arrayOperand(op); ok {
					// A subscript cannot be followed by extra name characters.
					// Preserve simple literal indexes with the operator.
					if op[1] == '^' && start > 0 && src[start-1] == ']' {
						if i := strings.LastIndexByte(src[:start-1], '['); i >= 0 && interleaveIndex(src[i:start]) != "" {
							start = i
						}
					}
					if masks[start] != "" {
						break
					}
					mask = src[start : at+end]
					at = start
					filters[at+len(mask)] = mask
				}
			}
		} else if e.Text == "case patterns must consist of words" && at > 0 && strings.HasPrefix(src[at-1:], "(#") {
			// Bash consumes a leading case parenthesis and takes # as a comment.
			at--
			mask = globGroup(src[at:], patternGroup)
			if mask != "" {
				groups[at] = mask
			}
		} else if src[at] == '(' && (e.Text == "not a valid test operator: (" || e.Text == "case patterns must be separated with |") {
			// A second or later literal group in the RHS of [[ ... ]].
			// Never mask substitutions, quoted data or command separators.
			if at > 0 && src[at-1] != '$' {
				context := patternGroup
				if e.Text == "not a valid test operator: (" {
					context = testGroup
				}
				if maskMixedGroup(src, at, context, masks, groups) {
					err = replay(syntax.LangBash)
					continue
				}
				mask = globGroup(src[at:], context)
				if mask != "" {
					groups[at] = mask
				}
			}
		} else if src[at] == '(' {
			if invalid := emptyGroupError(e.Pos, src[at:]); invalid != nil {
				return nil, in.source.String(), invalid
			}
			start := numericRangeStart(src, at-1)
			mask = qualifierAt(src, at, start >= 0 && groups[start] != "")
			if mask != "" {
				qualifiers[at+len(mask)] = mask
			}
		}
		if mask == "" {
			operand := at
			at, mask = patternOperandAt(src, at, e.Text)
			// Only a missing test operand advances past an operator.
			if mask == "" && at > operand && maskMixedGroup(src, at, testGroup, masks, groups) {
				err = replay(syntax.LangBash)
				continue
			}
			if mask == "" {
				at, mask = globGroupAt(src, at)
				// A simple group between a recognized case flag and a
				// filename suffix is a pattern, even without alternatives.
				if mask == "" && at > 0 && src[at-1] == ')' && isGlobCaseFlag(groups[strings.LastIndexByte(src[:at], '(')]) {
					g := globGroup(src[at:], patternGroup)
					if len(g) > 2 && at+len(g) < len(src) && groupChar(rune(src[at+len(g)])) {
						mask = g
					}
				}
				if mask == "" && maskParameterGroup(src, at, masks, groups) {
					err = replay(syntax.LangBash)
					continue
				}
			}
			if mask == "" || masks[at] != "" {
				break
			}
			groups[at] = mask
		}
		masks[at] = mask
		err = replay(syntax.LangBash)
	}
	// The Korn grammar recognizes ;| as a case terminator. Replay the
	// buffered input only on a parse error, without editing quoted text.
	if err != nil && strings.Contains(in.source.String(), ";|") {
		for {
			err = replay(syntax.LangMirBSDKorn)
			e, ok := err.(syntax.ParseError)
			if !ok || len(empty) >= 128 || e.Text != "; can only immediately follow a statement" {
				break
			}
			pos := emptySeparator(in.replayed, e)
			if pos < 0 || empty[pos] {
				break
			}
			empty[pos] = true
		}
	}
	if err == nil && len(in.docTabs) != 0 {
		err = in.restoreDocTabs(result)
	}
	for _, stop := range in.joinedStops {
		if err == nil {
			err = stop.restore(result)
		}
	}
	for _, doc := range in.literalDocs {
		err = doc.restore(in.source.String(), result, err)
	}
	if err == nil && !probe && strings.Contains(in.source.String(), "<<") {
		if invalid := checkHeredocStops(result, in.source.String()); invalid != nil {
			return nil, in.source.String(), invalid
		}
	}
	if err == nil && len(fileSubs) > 0 {
		for _, st := range result {
			syntax.Walk(st, func(n syntax.Node) bool {
				w, ok := n.(*syntax.Word)
				if ok && len(w.Parts) > 0 {
					if sub, ok := w.Parts[0].(*syntax.ProcSubst); ok && sub.Op == syntax.CmdIn {
						pos := int(sub.Pos().Offset())
						if fileSubs[pos] {
							markFileSubstitution(sub)
							delete(fileSubs, pos)
						}
					}
				}
				return true
			})
		}
		if len(fileSubs) > 0 {
			return nil, in.source.String(), errors.New("invalid file substitution")
		}
	}
	if err == nil && len(brokenDocs) > 0 {
		if invalid := restoreDocParams(result, brokenDocs); invalid != nil {
			return nil, in.source.String(), invalid
		}
	}
	if err == nil && strings.Contains(in.source.String(), "()") {
		err = emptyArgumentGroup(result)
	}
	if err == nil && len(bare) > 0 && !restoreNegations(result, bare) {
		return nil, in.source.String(), errors.New("invalid empty negation")
	}
	if err == nil && len(in.testWords) > 0 {
		err = in.restoreTestWords(result)
	}
	if err == nil && len(breaks) > 0 {
		if invalid := restoreBreaks(result, breaks); invalid != nil {
			return nil, in.source.String(), invalid
		}
	}
	if !probe && strings.Contains(in.source.String(), "]]") && !in.disabled["[["] {
		if err == nil && closerCommands {
			if invalid := testSubstitutionCloser(in.source.String(), result, groups); invalid != nil {
				return nil, in.source.String(), invalid
			}
		}
		if err != nil {
			if invalid := in.missingComparison(); invalid != nil {
				return nil, in.source.String(), invalid
			}
		} else if invalid := comparisonCloser(in.source.String(), result); invalid != nil {
			return nil, in.source.String(), invalid
		} else if strings.Contains(in.source.String(), "-") {
			if invalid := bareTestDash(in.source.String(), result); invalid != nil {
				return nil, in.source.String(), invalid
			}
		}
	}
	if e, ok := err.(syntax.ParseError); ok && !probe && !in.disabled["[["] {
		err = in.testExpressionError(e)
	}
	if err == nil && len(unknown) > 0 {
		if invalid := unknown.restore(result, in.source.String()); invalid != nil {
			return nil, in.source.String(), invalid
		}
	}
	if err == nil && len(targets) > 0 {
		for _, st := range result {
			targets.restore(st, operators, in.source.String())
		}
		for _, original := range targets {
			return nil, in.source.String(), original
		}
	}
	if err == nil && len(calls) > 0 {
		for _, st := range result {
			calls.restore(st, in.source.String())
		}
		if len(calls) > 0 {
			return nil, in.source.String(), errors.New("invalid arithmetic call")
		}
	}
	if err == nil && len(operators) > 0 {
		for _, st := range result {
			operators.restore(st, in.source.String())
		}
		for _, mask := range operators {
			return nil, in.source.String(), mask.original
		}
	}
	if err == nil && len(braces) != 0 && !restoreDefaultBraces(result, braces, in.source.String()) {
		return nil, in.source.String(), errors.New("invalid brace in parameter expansion")
	}
	if probe {
		return result, in.source.String(), err
	}
	if err == nil && result == nil {
		err = errors.New("incomplete command")
	}
	if err == nil && !in.restoreFunctionNames(result) {
		return nil, in.source.String(), errors.New("invalid function definition")
	}
	if err == nil && !in.restoreReserved(result) {
		return nil, in.source.String(), errors.New("invalid disabled reserved word")
	}
	if err == nil && !restoreApostrophes(result, in.apostrophes, in.source.String()) {
		return nil, in.source.String(), errors.New("invalid quote in parameter expansion")
	}
	if err == nil && len(always) > 0 {
		err = restoreAlways(result, always)
	}
	// The parser also accepts empty conditions, which would otherwise
	// be indistinguishable from an unconditional else during execution.
	for _, st := range result {
		syntax.Walk(st, func(n syntax.Node) bool {
			switch b := n.(type) {
			case *syntax.CaseItem:
				if err == nil {
					err = caseBodySeparator(b, in.source.String())
				}
			case *syntax.CallExpr:
				if len(splitCommands) > 0 && len(b.Args) > 0 {
					// Only the first command word can replace an assignment.
					start := int(b.Args[0].Pos().Offset())
					if pos, ok := splitCommands[start]; ok {
						if lit, ok := b.Args[0].Parts[0].(*syntax.Lit); ok && pos-start < len(lit.Value) && lit.Value[pos-start] == '.' {
							delete(splitCommands, start)
						}
					}
				}
			case *syntax.ArithmExp:
				if w, ok := b.X.(*syntax.Word); ok && len(w.Parts) == 3 && len(offsets) > 0 {
					mid, lit := w.Parts[1].(*syntax.Lit)
					right, param := w.Parts[2].(*syntax.ParamExp)
					at := int(w.Parts[2].Pos().Offset())
					if start := offsets[at]; start > 0 && param && right.Short && lit && int(mid.End().Offset()) == at && int(mid.Pos().Offset()) < start {
						mid.Value = in.source.String()[mid.Pos().Offset():at]
						delete(offsets, at)
					}
				}
			case *syntax.Assign:
				if pos := int(b.Pos().Offset()); inlineArrays[pos] != nil {
					a := inlineArrays[pos]
					if b.Name != nil && b.Name.Value == a.Name.Value && b.Append == a.Append && b.Index == nil && b.Value != nil && b.Value.Pos() == a.Array.Pos() && b.End() == a.End() {
						*b = *a
						delete(inlineArrays, pos)
					}
				}
				if b.Array != nil && b.Name != nil && b.Index == nil {
					at := int(b.Array.Lparen.Offset())
					if open := arraySlices[at]; open > 0 && restoreArraySlice(b, open, masks[open]) {
						delete(arraySlices, at)
					}
				}
				if pos := int(b.Pos().Offset()); inlineIndexes[pos] != 0 && b.Name != nil && b.Index == nil && b.Array == nil {
					open := inlineIndexes[pos]
					if restoreArraySlice(b, open, masks[open]) {
						delete(inlineIndexes, pos)
					}
				}
				if b.Name != nil && b.Index != nil {
					restoreKeyIndex(&b.Index, keyIndexes)
					start, end := b.Index.Pos(), b.Index.End()
					i, j := int(start.Offset()), int(end.Offset())
					src := in.source.String()
					// Even valid arithmetic like (i)*c denotes a search in this position.
					if i == int(b.Name.End().Offset())+1 && j > i && j < len(src) {
						if sub := flaggedSubscript(src[i-1:j+1], "iIrRkKew"); sub != "" && len(sub) == j-i {
							b.Index = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{ValuePos: start, ValueEnd: end, Value: sub}}}
							delete(writeSearches, i)
						}
					}
				}
				if b.Name != nil {
					pos := int(b.Name.Pos().Offset())
					if key := positions[pos]; key != "" && b.Name.Value == "_"+key[1:] {
						b.Name.Value = key
						delete(positions, pos)
					}
				}
			case *syntax.Redirect:
				// A last replay at the parser limit or the alternate grammar
				// must never let a range through as a destructive redirect.
				at := int(b.OpPos.Offset())
				if src := in.source.String(); b.Op == syntax.RdrIn && at < len(src) && numericPattern.MatchString(src[at:]) {
					err = errors.New("unresolved numeric glob")
				}
				if b.Op == syntax.ClbOut {
					delete(clobber, int(b.OpPos.Offset())+1)
				}
			case *syntax.Stmt:
				if b.Background {
					call, _ := b.Cmd.(*syntax.CallExpr)
					if (b.Cmd == nil || call != nil && len(call.Args) == 0 && len(call.Assigns) > 0) && err == nil {
						err = errBareBackground
					}
					i := int(b.Semicolon.Offset()) + 1
					delete(separators, i)
					if suffix[i] {
						b.Coprocess = true
						delete(suffix, i)
					}
				}
			case *syntax.Word:
				if err == nil {
					b.Parts, err = joinShortModifiers(b.Parts, in.source.String())
				}
			case *syntax.SglQuoted:
				if b.Dollar {
					b.Value = normalizeDollarQuote(b.Value)
				}
			case *syntax.DblQuoted:
				if err == nil {
					b.Parts, err = joinShortModifiers(b.Parts, in.source.String())
				}
			case *syntax.ArrayExpr:
				// The Bash parser consumes a word after "[i]= " as
				// the RHS. In Zsh that space starts a separate item.
				src := in.source.String()
				var elems []*syntax.ArrayElem
				for j, elem := range b.Elems {
					if elem.Index != nil && elem.Value != nil {
						end := int(elem.Index.End().Offset())
						next := int(elem.Value.Pos().Offset())
						if appendEntry(elem, src) {
							end++
						}
						if end+2 < next && next <= len(src) && src[end+1] == '=' && strings.ContainsAny(src[end+2:next], " \t\n") {
							if elems == nil {
								elems = append(make([]*syntax.ArrayElem, 0, len(b.Elems)+1), b.Elems[:j]...)
							}
							value := elem.Value
							elem.Value = nil
							elems = append(elems, elem)
							elem = &syntax.ArrayElem{Value: value}
						}
					}
					if elems != nil {
						elems = append(elems, elem)
					}
				}
				if elems != nil {
					b.Elems = elems
				}
			case *syntax.ArrayElem:
				if b.Index != nil {
					delete(arrayAppends, int(b.Index.End().Offset()))
				}
				if b.Value != nil && len(arrayPrefixes) != 0 {
					// A subscript can follow a short parameter anywhere in
					// the word. Restore only direct literal parts of this element.
					for _, part := range b.Value.Parts {
						lit, ok := part.(*syntax.Lit)
						if !ok {
							continue
						}
						start := int(lit.Pos().Offset())
						for pos, mask := range arrayPrefixes {
							i := pos - start
							if i >= 0 && i+len(mask) <= len(lit.Value) && lit.Value[i:i+len(mask)] == strings.Repeat(".", len(mask)) {
								lit.Value = lit.Value[:i] + mask + lit.Value[i+len(mask):]
								delete(arrayPrefixes, pos)
							}
						}
					}
				}
			case *syntax.Lit:
				for pos, g := range groups {
					i := pos - int(b.Pos().Offset())
					fill := "_"
					// Short search operands join groups only after parsing.
					// Their placeholders are still underscores, as for a
					// braced arithmetic subscript.
					if !searches[pos] && dotGroup(g) {
						fill = "."
					}
					if i >= 0 && i+len(g) <= len(b.Value) && b.Value[i:i+len(g)] == strings.Repeat(fill, len(g)) {
						b.Value = b.Value[:i] + g + b.Value[i+len(g):]
						delete(searches, pos)
					}
				}
				// A qualifier always ends its literal. Replace only the
				// exact bytes masked on a parser error, never quoted data.
				end := int(b.End().Offset())
				if q := qualifiers[end]; q != "" && strings.HasSuffix(b.Value, strings.Repeat(".", len(q))) {
					b.Value = b.Value[:len(b.Value)-len(q)] + q
				}
			case *syntax.ParamExp:
				if err == nil {
					err = restoreModifiers(b, in.source.String(), modifierMasks)
				}
				restoreMathName(b, mathNames)
				restoreKeyIndex(&b.Index, keyIndexes)
				// Even a valid arithmetic tree like (R)*b means a search
				// in a parameter. Use only its span in the original input.
				if b.Index != nil {
					start, end := b.Index.Pos(), b.Index.End()
					i, j := int(start.Offset()), int(end.Offset())
					src := in.source.String()
					if i > 0 && j < len(src) && j > i && src[j] == ']' {
						if sub, _ := searchSpan(src[i-1 : j+1]); sub != "" && len(sub) == j-i {
							b.Index = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{ValuePos: start, ValueEnd: end, Value: sub}}}
							delete(searches, i)
						}
					}
				} else if b.Short {
					pos := int(b.Param.End().Offset()) + 1
					if searches[pos] {
						groups[pos] = masks[pos]
					}
				}
				pos := int(b.Param.Pos().Offset())
				if flag := commandFlags[pos]; flag != "" {
					if b.Exp == nil || b.Exp.Op != syntax.DefaultUnset || b.Exp.Word == nil || len(b.Exp.Word.Parts) != 1 {
						err = errors.New("invalid flagged command substitution")
					} else if _, ok := b.Exp.Word.Parts[0].(*syntax.CmdSubst); !ok {
						err = errors.New("expected a command substitution")
					} else {
						// Keep the verified source intact for printing to a child.
						// The placeholder default operator must not escape.
						b.Param.Value = in.source.String()[b.Param.Pos().Offset():b.Rbrace.Offset()]
						b.Exp = nil
					}
				} else if flag := masks[pos]; flag != "" && len(b.Param.Value) >= len(flag)-2*in.commandLines[pos] {
					masked := len(flag) - 2*in.commandLines[pos]
					b.Param.Value = flag + b.Param.Value[masked:]
					if flag == "#" {
						b.Length = true
						b.Param.Value = b.Param.Value[1:]
						b.Param.ValuePos = syntax.NewPos(b.Param.Pos().Offset()+1, b.Param.Pos().Line(), b.Param.Pos().Col()+1)
					}
					if flag == ":" && b.Exp != nil {
						b.Param.Value = ""
						switch b.Exp.Op {
						case syntax.DefaultUnset:
							b.Exp.Op = syntax.DefaultUnsetOrNull
						case syntax.AlternateUnset:
							b.Exp.Op = syntax.AlternateUnsetOrNull
						default:
							err = errors.New("invalid nameless parameter")
						}
					}
				}
				end := int(b.Param.End().Offset())
				if emptyIndexes[end] && !b.Short && b.Index == nil && strings.HasSuffix(b.Param.Value, "__") && len(b.Param.Value) > 2 {
					b.Param.Value = strings.TrimSuffix(b.Param.Value, "__")
					b.Param.ValueEnd = syntax.NewPos(uint(end-2), b.Param.End().Line(), b.Param.End().Col()-2)
					at := syntax.NewPos(uint(end-1), b.Param.End().Line(), b.Param.End().Col()+1)
					b.Index = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{ValuePos: at, ValueEnd: at}}}
					delete(emptyIndexes, end)
				}
				if _, ok := chains[end]; ok {
					src := in.source.String()
					start := end
					var indexes []string
					for {
						i, ok := chains[start]
						if !ok {
							break
						}
						indexes = append(indexes, src[i:start])
						delete(chains, start)
						start = i
					}
					n := len(b.Param.Value) - (end - start)
					if b.Short || b.Index == nil || n <= 0 || len(indexes) > 16 {
						err = errors.New("invalid subscript chain")
						return false
					}
					base := b.Param.Value[:n]
					prefix := flagPrefix(base)
					name := base[len(prefix):]
					if !namePattern.MatchString(name) {
						err = errors.New("invalid subscript chain")
						return false
					}
					for i := len(indexes) - 1; i >= 0; i-- {
						name = "$" + "{(@)" + name + indexes[i] + "}"
					}
					b.Param.Value = prefix + name
				}
				if op := filters[end]; op != "" && len(b.Param.Value) > len(op) && strings.HasSuffix(b.Param.Value, strings.Repeat("_", len(op))) {
					b.Param.Value = b.Param.Value[:len(b.Param.Value)-len(op)] + op
					delete(filters, end)
				}
			case *syntax.WordIter:
				pos := int(b.Name.Pos().Offset())
				if names := iterators[pos]; names != "" && b.Name.Value == strings.Repeat("_", len(names)) {
					b.Name.Value = names
					delete(iterators, pos)
				}
			case *syntax.IfClause:
				if b.ThenPos.IsValid() && len(b.Cond) == 0 {
					err = errors.New("missing if condition")
				} else if !probe {
					end := b.FiPos
					if b.Else != nil {
						end = b.Else.Position
					}
					err = compoundSeparator(in.source.String(), b.Cond, b.ThenPos)
					if err == nil {
						err = compoundSeparator(in.source.String(), b.Then, end)
					}
				}
			case *syntax.WhileClause:
				if len(b.Cond) == 0 {
					err = errors.New("loop requires a condition")
				} else if !probe {
					err = compoundSeparator(in.source.String(), b.Cond, b.DoPos)
					if err == nil {
						err = compoundSeparator(in.source.String(), b.Do, b.DonePos)
					}
				}
			case *syntax.ForClause:
				if !probe && !b.Braces {
					err = compoundSeparator(in.source.String(), b.Do, b.DonePos)
				}
			}
			return err == nil
		})
	}
	if len(iterators) != 0 && err == nil {
		err = errors.New("invalid loop variables")
	}
	if (len(inlineArrays) != 0 || len(inlineIndexes) != 0) && err == nil {
		err = errors.New("invalid array prefix")
	}
	if len(positions) > 0 && err == nil {
		err = errors.New("invalid positional assignment")
	}
	if len(clobber) != 0 && err == nil {
		err = errors.New("invalid clobber operator")
	}
	if (len(suffix) > 0 || len(separators) > 0) && err == nil {
		err = errors.New("invalid background operator")
	}
	if len(emptyIndexes) > 0 && err == nil {
		err = errors.New("invalid subscript")
	}
	if len(chains) > 0 && err == nil {
		err = errors.New("invalid subscript chain")
	}
	if len(modifierMasks) > 0 && err == nil {
		err = errors.New("invalid parameter modifier")
	}
	if (len(arrayPrefixes) > 0 || len(arrayAppends) > 0 || len(arraySlices) > 0) && err == nil {
		err = errors.New("invalid array element")
	}
	if len(offsets) > 0 && err == nil {
		err = errors.New("invalid arithmetic offset")
	}
	if len(mathNames) > 0 && err == nil {
		err = errors.New("invalid arithmetic subscript")
	}
	if len(splitCommands) > 0 && err == nil {
		return nil, in.source.String(), errors.New("invalid split assignment")
	}
	if len(keyIndexes) > 0 && err == nil {
		err = errors.New("invalid nested subscript")
	}
	if (len(searches) > 0 || len(writeSearches) > 0) && err == nil {
		err = errors.New("invalid search subscript")
	}
	if len(filters) != 0 && err == nil {
		err = errors.New("invalid parameter filter")
	}
	// Zsh prints a parameter error operand verbatim. Keep its original
	// spelling (including quotes and command spacing) after validation,
	// before short parameters can be rewritten or sent to a child.
	if err == nil && strings.Contains(in.source.String(), "?") {
		preserveErrorWords(result, in.source.String())
	}
	if short && err == nil {
		if revised := braceShortParameters(in.source.String(), result); revised != in.source.String() {
			return parseInput(revised, func() (string, error) { return "", io.EOF }, false, in.parseGrammar, nil)
		}
	}
	if !probe && err == nil && strings.Contains(in.source.String(), "repeat") {
		if in.noShortRepeat && !in.disabled["repeat"] {
			err = checkRepeatForms(result, in.source.String())
		}
		normalizeRepeats(result)
	}
	return result, in.source.String(), err
}

// Keep the spelling of an error subscript separate from the arithmetic
// tree. Functions may outlive their input buffer, and the same tree may be
// evaluated repeatedly. A weak key lets both go when the AST is discarded.
var errorSubscripts sync.Map // weak.Pointer[syntax.Expansion] -> string

func errorSubscript(e *syntax.Expansion) string {
	value, _ := errorSubscripts.Load(weak.Make(e))
	raw, _ := value.(string)
	return raw
}

func preserveErrorWords(stmts []*syntax.Stmt, src string) {
	syntax.Walk(&syntax.File{Stmts: stmts}, func(n syntax.Node) bool {
		p, ok := n.(*syntax.ParamExp)
		if !ok || p.Exp == nil || (p.Exp.Op != syntax.ErrorUnset && p.Exp.Op != syntax.ErrorUnsetOrNull) {
			return true
		}
		start := p.Rbrace
		if p.Exp.Word != nil {
			start = p.Exp.Word.Pos()
		}
		i, j := int(start.Offset()), int(p.Rbrace.Offset())
		if p.Index != nil && i <= j && j < len(src) && src[j] == '}' {
			op := p.Exp.Op.String()
			lo, hi := int(p.Param.End().Offset()), i-len(op)
			if lo >= 0 && hi > lo+1 && src[lo] == '[' && src[hi-1] == ']' && src[hi:i] == op {
				key := weak.Make(p.Exp)
				errorSubscripts.Store(key, strings.Clone(src[lo:hi]))
				runtime.AddCleanup(p.Exp, func(k weak.Pointer[syntax.Expansion]) {
					errorSubscripts.Delete(k)
				}, key)
			}
		}
		if i > 0 && i < j && j < len(src) && src[i-1] == '?' && src[j] == '}' {
			p.Exp.Word = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{
				ValuePos: start, ValueEnd: p.Rbrace, Value: strings.Clone(src[i:j]),
			}}}
		}
		return false
	})
}

// Syntax errors and foreground interrupts abort script input. An invalid or unfinished block must
// never fall through to execution of individual body lines.
func (m *machine) runLines(read func() (string, error), profile bool, newline *bool, stdin bool) error {
	saved := m.sourceBase
	defer func() { m.sourceBase = saved }()
	mode := requireDelimiter
	if m.fixedGrammar && m.textDepth > 0 {
		mode = evalString
	} else if m.commandText && m.textDepth == 0 {
		mode = commandString
	} else if stdin {
		mode = stdinInput
	} else if !profile && m.sourceName != "" {
		mode = scriptInput
	}
	lines := 0
	if m.preparsed && m.textDepth == 0 {
		lines = m.sourceBase
	}
	next := func() (string, error) {
		line, err := read()
		if err == nil {
			lines++
		}
		return line, err
	}
	for !m.done && !m.interrupted && !m.returning() && m.jump.target == 0 {
		m.sourceBase = lines
		line, err := next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err = m.inputLine(nil, mode, line, newline, next); err != nil {
			if e, ok := err.(inputParseError); ok {
				e.base = m.sourceBase
				if (mode == requireDelimiter || mode == scriptInput || mode == stdinInput) && newline != nil && *newline {
					if err := e.readCaseFollower(next); err != nil {
						return err
					}
				}
				// Only the outer stdin reader can resume. A file or eval
				// executed by that reader must still stop at its error.
				if stdin && *newline && e.canResumeStdin(m.extra.noShortLoops) {
					if err := m.scriptParseError(e, "", true); err != exitStatus(1) {
						return err
					}
					// A parse failure has no pipeline of its own.
					m.status = 1
					continue
				}
				return e
			}
			return err
		}
		if profile && (m.done || m.status != 0) {
			return errors.New("profile command failed")
		}
	}
	return nil
}

func (m *machine) statements(list []*syntax.Stmt, src string) {
	for _, s := range list {
		if m.stopList() {
			return
		}
		m.eval(s, src)
	}
}

// Empty loop and conditional bodies succeed, including after a
// failed until test or a failed condition selecting an else branch.
func (m *machine) runBody(list []*syntax.Stmt, src string) {
	if len(list) == 0 {
		m.status, m.pipe = 0, nil
		return
	}
	m.statements(list, src)
}

func (m *machine) conditional(branch *syntax.IfClause, src string) {
	for ; branch != nil; branch = branch.Else {
		m.testList(branch.Cond, src)
		if m.stopList() {
			return
		}
		if len(branch.Cond) == 0 || m.status == 0 {
			m.runBody(branch.Then, src)
			return
		}
	}
	m.status, m.pipe = 0, nil
}

const forHeaderError = `"for foo" must be followed by "in", "do", ;, or a newline`

// Fold only a parser-reported for header. Leave the list and body to the
// normal parser, and restore the exact spelling on the matching WordIter.
func iteratorNames(src string, at int) (int, string, bool) {
	return scanIteratorNames(src, at, false)
}

func scanIteratorNames(src string, at int, parens bool) (int, string, bool) {
	if !listKeyword(src[at:], "for") {
		return 0, "", false
	}
	rest := strings.TrimLeft(src[at+3:], " \t")
	start := len(src) - len(rest)
	end := start
	for count := 0; ; count++ {
		// A brace body without an explicit list needs a separator
		// in the Bash grammar. Reuse the blank after the last name.
		if parens && count > 0 && strings.HasPrefix(rest, "(") {
			return start, src[start:end], true
		}
		block := listKeyword(rest, "{")
		if count > 0 && (block || rest == "" || rest[0] == ';' || rest[0] == '\n' || listKeyword(rest, "in") || listKeyword(rest, "do")) {
			if count > 1 || block {
				return start, src[start:end], block
			}
			break
		}
		word := rest
		if i := strings.IndexAny(word, " \t\n;"); i >= 0 {
			word = word[:i]
		}
		if !namePattern.MatchString(word) || count > 0 && listed(reservedWords, word) {
			break
		}
		end = len(src) - len(rest) + len(word)
		rest = strings.TrimLeft(src[end:], " \t")
	}
	return 0, "", false
}

func (m *machine) forWords(loop *syntax.ForClause, cfg *expand.Config, src string) {
	if c, ok := loop.Loop.(*syntax.CStyleLoop); ok && !loop.Select {
		m.arithmeticLoop(c, loop.Do, cfg, src)
		return
	}
	words, ok := loop.Loop.(*syntax.WordIter)
	if !ok || loop.Select {
		m.fail(errors.New("use for NAME in WORDS; do ...; done"))
		return
	}
	items := m.args
	if words.InPos.IsValid() {
		var err error
		items, err = arrayFields(cfg, words.Items...)
		if err != nil {
			m.fail(err)
			return
		}
	}
	if len(items) == 0 {
		m.status = 0
		return
	}
	m.loopDepth++
	defer func() { m.loopDepth-- }()
	names := []string{words.Name.Value}
	if strings.ContainsAny(words.Name.Value, " \t") {
		names = strings.Fields(words.Name.Value)
	}
	for len(items) > 0 {
		for _, name := range names {
			// A final incomplete tuple clears the remaining variables.
			item := ""
			if len(items) > 0 {
				item, items = items[0], items[1:]
			}
			if err := m.assign(name, item, m.types[name]); err != nil {
				m.fail(err)
				return
			}
		}
		m.runBody(loop.Do, src)
		if !m.nextIteration() {
			return
		}
	}
}

// Foreground children receive terminal signals directly. A loop made
// entirely of builtins has no child, so check the shell's signals here.
func (m *machine) stopList() bool {
	if m.returning() {
		return true
	}
	if m.done || m.interrupted {
		return true
	}
	select {
	case <-m.tstpSignals:
		m.handleTSTP()
		return m.done || m.interrupted || m.returning() || m.jump.target != 0
	case sig := <-m.signals:
		if sig == os.Interrupt || sig == syscall.SIGQUIT {
			m.interrupted = true
			m.status, m.pipe = 128+int(sig.(syscall.Signal)), nil
			m.jump = loopJump{}
			return true
		}
	default:
	}
	return m.jump.target != 0
}

// A jump crosses conditionals and logical lists until its target loop
// consumes it. Depth zero always means execution can proceed normally.
type loopJump struct {
	target int
	resume bool
}

func (m *machine) jumpCount(env wordEnv, expr string) (int, error) {
	// Zsh reads a decimal magnitude before applying the unary sign.
	// Keep the last prefix before an unsigned wrap, or a signed
	// overflow on the last digit, and diagnose the original magnitude.
	digits := expr
	if strings.HasPrefix(expr, "-") || strings.HasPrefix(expr, "+") {
		digits = expr[1:]
	}
	if len(digits) >= 19 && len(expr) <= 4096 && strings.Trim(digits, "0123456789") == "" {
		var n uint64
		for i := 0; i < len(digits); i++ {
			next := n*10 + uint64(digits[i]-'0')
			if next < n || (i == len(digits)-1 && next > 1<<63-1) {
				m.reportCommandError("", fmt.Errorf("number truncated after %d digits: %s", i, digits))
				break
			}
			n = next
		}
		if expr[0] == '-' {
			return -int(n), nil
		}
		return int(n), nil
	}
	n, err := m.letArgument(env, expr)
	return n.integer(), err
}

func (m *machine) jumpLoop(args []string) error {
	cmd, args := args[0], args[1:]
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) > 1 {
		return errors.New("too many arguments")
	}
	levels := 1
	if len(args) == 1 {
		env := wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc, opts: m.options()}
		n, err := m.jumpCount(env, strings.TrimSpace(args[0]))
		if err == errLetCharacter {
			m.interrupted, m.textFailure = true, jumpFailure
			// Only a break escaping all active loops leaves success.
			m.status = 1
			if cmd == "break" && m.loopDepth > 0 && int(int32(n)) >= m.loopDepth {
				m.status = 0
			}
			return nil
		}
		if err != nil {
			m.interrupted, m.textFailure = true, jumpFailure
			m.fail(err)
			return nil
		}
		// Zsh evaluates the expression before converting to a C int.
		levels = int(int32(n))
		if levels < 1 {
			m.interrupted, m.textFailure = true, jumpFailure
			return fmt.Errorf("argument is not positive: %d", levels)
		}
	}
	if m.loopDepth == 0 {
		m.interrupted, m.textFailure = true, jumpFailure
		return errors.New("not in while, until, select, or repeat loop")
	}
	// A count beyond the active nesting addresses the outermost loop.
	levels = min(levels, m.loopDepth)
	m.jump = loopJump{target: m.loopDepth - levels + 1, resume: cmd == "continue"}
	return nil
}

func (m *machine) nextIteration() bool {
	if !m.stopList() {
		return true
	}
	if m.jump.target != m.loopDepth {
		return false
	}
	resume := m.jump.resume
	m.jump = loopJump{}
	return resume
}

func (m *machine) whileLoop(loop *syntax.WhileClause, src string) {
	m.loopDepth++
	defer func() { m.loopDepth-- }()
	// The test which terminates the loop must not replace its result.
	last := 0
	var pipe []string
	for {
		m.testList(loop.Cond, src)
		if m.stopList() {
			if m.nextIteration() {
				continue
			}
			return
		}
		if (m.status == 0) == loop.Until {
			m.status, m.pipe = last, pipe
			return
		}
		m.runBody(loop.Do, src)
		if !m.nextIteration() {
			return
		}
		last, pipe = m.status, m.pipe
	}
}

func (m *machine) arithmeticLoop(c *syntax.CStyleLoop, body []*syntax.Stmt, cfg *expand.Config, src string) {
	env := cfg.Env.(wordEnv)
	eval := func(x syntax.ArithmExpr) (formatValue, error) {
		cfg.Env = arithmeticEnv{env, m, new(int)}
		if x == nil {
			return formatValue{i: 1}, nil
		}
		return m.arithmeticNumber(cfg, x)
	}
	if _, err := eval(c.Init); err != nil {
		m.fail(err)
		return
	}
	m.loopDepth++
	defer func() { m.loopDepth-- }()
	m.status = 0
	for !m.stopList() {
		n, err := eval(c.Cond)
		if err != nil {
			m.fail(err)
			return
		}
		// Zsh tests a C-style loop condition after conversion to an integer.
		if n.integer() == 0 {
			return
		}
		m.runBody(body, src)
		if !m.nextIteration() {
			return
		}
		if _, err := eval(c.Post); err != nil {
			m.fail(err)
			return
		}
	}
}

// Bash rejects array assignments before a command. At the reported
// assignment, accept only a complete array parsed in isolation. Keep
// original positions so nested substitutions still refer to the source.
func inlineArray(src string, at int) *syntax.Assign {
	name, rest, ok := strings.Cut(src[at:], "=")
	if !ok || !namePattern.MatchString(strings.TrimSuffix(name, "+")) || !strings.HasPrefix(rest, "(") {
		return nil
	}
	input := []byte(src)
	for i := 0; i < at; i++ {
		if input[i] != '\n' {
			input[i] = ' '
		}
	}
	for i, tries := at+len(name)+2, 0; i < len(src) && tries < 16; i++ {
		if input[i] != ')' {
			continue
		}
		tries++
		f, err := syntax.NewParser().Parse(strings.NewReader(string(input[:i+1])), "")
		if err != nil || len(f.Stmts) != 1 {
			continue
		}
		call, ok := f.Stmts[0].Cmd.(*syntax.CallExpr)
		if ok && len(call.Assigns) == 1 {
			a := call.Assigns[0]
			if a.Name != nil && a.Index == nil && a.Array != nil && int(a.Pos().Offset()) == at && int(a.End().Offset()) == i+1 {
				return a
			}
		}
	}
	return nil
}

// prefixIndex runs only after the parser recognized an indexed assignment.
// Require the closing bracket directly before its assignment operator.
func prefixIndex(src string) string {
	for i := 1; i < len(src) && i < 4098; i++ {
		switch src[i] {
		case '\n', '\r':
			return ""
		case ']':
			if i > 1 && (strings.HasPrefix(src[i+1:], "=") || strings.HasPrefix(src[i+1:], "+=")) {
				return src[:i+1]
			}
			return ""
		}
	}
	return ""
}

// The Bash parser accepts a closing ]] as an operand in a
// test and can consume a *second* ]] as the terminator. Check the actual
// operand node and its raw spelling so quoted and escaped words stay data.
const missingComparisonPrefix = "missing comparison: "

func missingTestParenLine(src string, at int) int {
	// Only the closing token of a recovered test clause counts.
	// Quoted operands can contain any number of literal brackets.
	if at >= len(src) || src[at] != '(' || !strings.Contains(src[:at], "[[") {
		return 0
	}
	f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(src), "")
	line := 0
	syntax.Walk(f, func(n syntax.Node) bool {
		group, ok := n.(*syntax.ParenTest)
		if ok && int(group.Lparen.Offset()) == at && group.Rparen.IsRecovered() && group.X != nil {
			end := skipListSpace(src, int(group.X.End().Offset()))
			if end < len(src) && testEnd(src[end:]) {
				line = 1 + strings.Count(src[:end], "\n")
			}
		}
		return line == 0
	})
	return line
}

func comparisonCloser(src string, list []*syntax.Stmt) error {
	var err error
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		if err != nil {
			return false
		}
		var operand syntax.TestExpr
		switch x := n.(type) {
		case *syntax.UnaryTest:
			operand = x.X
		case *syntax.BinaryTest:
			operand = x.Y
		default:
			return true
		}
		w, ok := operand.(*syntax.Word)
		if !ok {
			return true
		}
		// The Bash regex lexer can consume an empty group without
		// asking for an operand. Check the original spelling here too.
		if pos, op := testOperator(n); pos != nil {
			binary, _ := n.(*syntax.BinaryTest)
			if invalid := testGroupOperand(binary, op, src, int(w.Pos().Offset())); invalid != nil {
				err = invalid
				return false
			}
		}
		if w.Lit() != "]]" {
			return true
		}
		at, end := int(w.Pos().Offset()), int(w.End().Offset())
		if end > len(src) || end != at+2 || src[at:end] != "]]" {
			return true
		}
		b, binary := n.(*syntax.BinaryTest)
		if !binary {
			err = syntax.ParseError{Pos: w.Pos(), Text: missingComparisonPrefix + "parse error near `]]'"}
			return false
		}
		left, right := int(b.X.Pos().Offset()), int(b.X.End().Offset())
		if left >= right || right > at {
			return true
		}
		msg := "parse error: condition expected: " + src[left:right]
		if b.Op.String() == "<" || b.Op.String() == ">" {
			msg = "parse error near `]]'"
		}
		err = syntax.ParseError{Pos: w.Pos(), Text: missingComparisonPrefix + msg}
		return false
	})
	return err
}

// When parsing stops before returning a statement, probe the suspicious
// prefix with a synthetic terminator. Only accept an actual test operand.
var comparisonEnd = regexp.MustCompile(`(?:[=~<>]|-eq|-ne|-le|-lt|-ge|-gt|-nt|-ot|-ef)[ \t]+\]\](?:[ \t\n;&|()<>]|$)`)

func (in *commandInput) missingComparison() error {
	if in.disabled["[["] || in.comparisonErr != nil {
		return in.comparisonErr
	}
	// Replays reuse the same source. Only scan newly appended lines,
	// and bound total prefix parsing even in a long here-document.
	src := in.source.String()
	start := in.comparisonScan
	in.comparisonScan = len(src)
	if !strings.Contains(src[start:], "]]") {
		return nil
	}
	for start < len(src) {
		loc := comparisonEnd.FindStringIndex(src[start:])
		if loc == nil {
			break
		}
		end := start + loc[1]
		if src[end-1] != ']' {
			end--
		}
		if in.comparisonCost+end > 8*len(src)+4096 {
			break
		}
		in.comparisonCost += end
		if !strings.Contains(src, "[[") {
			break
		}
		f, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(strings.NewReader(in.testPrefix(end)+" ]]"), "")
		if f != nil {
			if err := comparisonCloser(src[:end], f.Stmts); err != nil {
				in.comparisonErr = err
				return err
			}
		}
		start = end
	}
	return nil
}
