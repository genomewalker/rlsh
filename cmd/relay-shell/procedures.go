package main

import (
	"fmt"
	"github.com/genomewalker/rlsh/internal/housekeeping"
	"mvdan.cc/sh/v3/syntax"
	"os"
	"regexp"
	"strconv"
	"strings"
)

type savedLocal struct {
	tie               parameterTie
	peerOnly          bool // saved for restoration, not itself declared local
	state             varState
	kind              string
	typed             bool
	unique, hideValue bool
	attributes        parameterAttributes
	justify           justification
	caseFlag          string
	readonly          bool
}

type callFrame struct {
	savedErrorTrap *errorTrap
	savedTSTP      *string
	localTSTP      bool
	localErrorTrap bool
	contexts       map[string]savedContext
	// Only standalone calls can release their expansion scratch before
	// exec. A nil entry indicates a hook or a supervised pipeline stage.
	scratch   *housekeeping.Scratch
	parent    *callFrame
	locals    map[string]savedLocal
	private   map[string]bool
	hidden    map[string]savedLocal
	returning bool
	depth     int
}

// Zsh quotes an autoload directory separately from its lookup key.
// A copy or nested declaration instead records the full filename.
type functionOrigin struct {
	IgnoreBraces bool `json:"ignorebraces,omitempty"`
	File         string
	Autoload     bool
	Line, Gap    int
	Lines        []int `json:"lines,omitempty"`
	Nested       []int `json:"nested,omitempty"`
}

func (m *machine) setFunctionFile(name string, origin functionOrigin) {
	if !origin.IgnoreBraces && origin.File == "" && origin.Line == 0 && origin.Gap == 0 && len(origin.Lines) == 0 {
		delete(m.functionFiles, name)
		return
	}
	if m.functionFiles == nil {
		m.functionFiles = make(map[string]functionOrigin)
	}
	m.functionFiles[name] = origin
}

// Fold literal names into a single token of the same width. Check command
// position before masking and require an actual declaration on restoration.
// In particular, text in quotes and heredocs must remain data.
// No expansions in double quotes, including a literal dollar sign.
// Escaped and single-quoted characters cannot introduce substitutions.
const dollarNamePart = `\$'(?:[^'\\\n]|\\[^\n])*'`
const literalNamePart = `(?:` + dollarNamePart + `|[` + literalNameChars + `]|\\[` + quotedNameChars + `]|'[` + quotedNameChars + `]*'|"[` + doubleNameChars + `]*")`

var nameFragment = regexp.MustCompile(literalNamePart)
var nameField = regexp.MustCompile(literalNamePart + `+`)

var multiHeader = regexp.MustCompile(`(?:^|[;{}&|(\n])[ \t]*(?:(?:then|else|do)[ \t]+)?(function[ \t]+)?(` + literalNamePart + `+(?:[ \t]+` + literalNamePart + `+)*)[ \t]*(\([ \t]*\)|\{)`)
var nameQuotes = strings.NewReplacer(`'`, "", `"`, "", `\`, "")

func (in *commandInput) maskFunctionNames(buf []byte) {
	for pos, names := range in.multiNames {
		copy(buf[pos:], strings.Repeat("_", len(names)))
	}
}

func bareFunctionEqual(field string) bool {
	for i := 0; i < len(field); i++ {
		switch field[i] {
		case '=':
			return true
		case '\\':
			i++
		case '\'', '"':
			// literalNamePart only accepts balanced, literal quotes.
			end := strings.IndexByte(field[i+1:], field[i])
			if end < 0 {
				return true
			}
			i += 1 + end
		}
	}
	return false
}

func (in *commandInput) prepareFunctionNames(line string) string {
	if !strings.Contains(line, "(") && !strings.Contains(line, "function") {
		return line
	}
	start := in.source.Len() - len(line)
	var buf []byte
	for _, idx := range multiHeader.FindAllStringSubmatchIndex(line, 64) {
		pos := idx[4]
		if idx[2] >= 0 {
			if in.disabled["function"] {
				continue
			}
			pos = idx[2]
		} else if line[idx[6]] != '(' {
			continue
		}
		names := line[idx[4]:idx[5]]
		// Only literal fragments can match the header. Keep the original
		// spelling until restoration so offsets survive parser retries.
		if !strings.ContainsAny(names, "= \t'\"\\") {
			continue
		}
		fields := functionFields(names)
		valid := len(fields) > 0
		for _, field := range fields {
			// A bare # starts a comment. Outside a keyword declaration,
			// an unquoted equals sign can introduce an array assignment.
			if strings.HasPrefix(field, "#") || idx[2] < 0 && bareFunctionEqual(field) ||
				!validFunctionName(decodeFunctionName(field, false)) {
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		first := fields[0]
		switch first {
		case "function", "for", "while", "if", "until", "then", "else", "elif", "do", "case", "select", "repeat", "time", "coproc", "done", "esac", "fi", "in":
			continue
		}
		if buf == nil {
			buf = []byte(in.source.String())
			in.maskFunctionNames(buf)
			copy(buf[start:], line)
		}
		prefix := string(buf[:start+pos])
		if !groupStart(prefix) && !groupStartWithSuffix(prefix, ")") {
			continue
		}
		if in.multiNames == nil {
			in.multiNames = make(map[int]string)
		}
		at := start + idx[4]
		in.multiNames[at] = names
		copy(buf[at:], strings.Repeat("_", len(names)))
	}
	if buf == nil {
		return line
	}
	return string(buf[start:])
}

func (in *commandInput) restoreFunctionNames(list []*syntax.Stmt) bool {
	if len(in.multiNames) == 0 {
		return true
	}
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if f, ok := n.(*syntax.FuncDecl); ok {
				at := int(f.Name.Pos().Offset())
				if names := in.multiNames[at]; names != "" && f.Name.Value == strings.Repeat("_", len(names)) {
					// A child may print this nested declaration before it
					// executes. Keep its quoting until the name is consumed.
					f.Name.Value = names
					delete(in.multiNames, at)
				}
			}
			return true
		})
	}
	return len(in.multiNames) == 0
}

// Split before removing quotes. A quoted or escaped space belongs to
// the current name, even when the header declares several functions.
func functionFields(raw string) []string {
	if !strings.ContainsAny(raw, " \t'\"\\") {
		return []string{raw}
	}
	var fields []string
	end := 0
	for _, span := range nameField.FindAllStringIndex(raw, -1) {
		if strings.Trim(raw[end:span[0]], " \t") != "" {
			return nil
		}
		fields = append(fields, raw[span[0]:span[1]])
		end = span[1]
	}
	if end != len(raw) {
		return nil
	}
	return fields
}

// Decode literal fragments individually so adjacent quotes and escaped
// dollars cannot start an ANSI-C quote. The raw spelling stays in the AST.
// Apply the current locale to Unicode escapes only when declaring the name.
func decodeFunctionName(field string, byteMode bool) string {
	if !strings.Contains(field, "$'") {
		return nameQuotes.Replace(field)
	}
	out := parameterEscapeWriter{byteMode: byteMode}
	for _, part := range nameFragment.FindAllString(field, -1) {
		if strings.HasPrefix(part, "$'") {
			if !decodeEscapes(&out, part[2:len(part)-1], false, false, true) {
				return ""
			}
		} else {
			out.WriteString(nameQuotes.Replace(part))
		}
	}
	return out.String()
}

func (m *machine) singleFunctionName(raw string) string {
	if fields := functionFields(raw); len(fields) == 1 {
		return decodeFunctionName(fields[0], byteLocale(wordEnv{machine: m, shell: m.vars}))
	}
	return ""
}

func (m *machine) declareFunction(f *syntax.FuncDecl, s *syntax.Stmt) {
	names := functionFields(f.Name.Value)
	for i, field := range names {
		name := decodeFunctionName(field, strings.Contains(field, "$'") && byteLocale(wordEnv{machine: m, shell: m.vars}))
		names[i] = name
		if name != "]]" && !validFunctionName(name) {
			m.fail(fmt.Errorf("expected a foreground function definition"))
			return
		}
	}
	if len(names) == 0 || s.Background || len(s.Redirs) != 0 {
		m.fail(fmt.Errorf("expected a foreground function definition"))
		return
	}
	if m.procedures == nil {
		m.procedures = make(map[string]*syntax.Stmt)
	}
	origin := m.definitionOrigin()
	m.recordLines(&origin, f.Body, m.stmtLine(s))
	for _, name := range names {
		m.recordFunction(name)
		// A child prelude reinstalls the parsed +X file before its first call.
		if !m.lazy[name].pendingCall() || m.procedures[name] != nil {
			delete(m.lazy, name)
		}
		m.procedures[name] = f.Body
		m.setFunctionFile(name, origin)
	}
	m.status = 0
}

func (m *machine) definitionOrigin() functionOrigin {
	// An eval frame starts at its caller's line. Definitions count from
	// that base, even though eval calls on the first line share its location.
	line := m.sourceLine
	if frames := m.trace.Frames; len(frames) != 0 {
		line += frames[len(frames)-1].Line
	}
	return functionOrigin{File: m.definitionFile, Line: line, IgnoreBraces: m.grammar.ignoreBraces}
}

// A child prelude may reformat the body, and bare autoload files parse
// each command separately. Preserve statement lines relative to the definition.
func (m *machine) recordLines(o *functionOrigin, body *syntax.Stmt, start int) {
	o.Gap = m.stmtLine(body) - start
	o.Lines = nil
	if block, ok := body.Cmd.(*syntax.Block); ok {
		for _, st := range block.Stmts {
			o.Lines = append(o.Lines, m.stmtLine(st)-start)
		}
	}
	m.recordNested(o, body)
}

// A child reparses pretty-printed functions. Keep the parser coordinates
// of nested statements separately from the top-level file line offsets.
// Do not change AST positions used by the printer or by source slicing.
func (m *machine) stmtLine(st *syntax.Stmt) int {
	if n, ok := m.childLines[st]; ok {
		return n
	}
	return int(st.Pos().Line())
}

func (m *machine) recordNested(o *functionOrigin, body *syntax.Stmt) {
	lines := m.statementLines(body)
	if len(lines) > 1+len(o.Lines) {
		o.Nested = lines
	}
}

func (m *machine) statementLines(body syntax.Node) []int {
	var lines []int
	syntax.Walk(body, func(n syntax.Node) bool {
		if st, ok := n.(*syntax.Stmt); ok {
			lines = append(lines, m.stmtLine(st))
		}
		return true
	})
	return lines
}

func (m *machine) restoreNested(body *syntax.Stmt, lines []int) {
	if body == nil || len(lines) == 0 {
		return
	}
	var stmts []*syntax.Stmt
	syntax.Walk(body, func(n syntax.Node) bool {
		if st, ok := n.(*syntax.Stmt); ok {
			stmts = append(stmts, st)
		}
		return true
	})
	if len(stmts) != len(lines) {
		return
	}
	if m.childLines == nil {
		m.childLines = make(map[*syntax.Stmt]int)
	}
	for i, st := range stmts {
		m.childLines[st] = lines[i]
	}
}

func (m *machine) evalFunctionBody(body *syntax.Stmt, origin functionOrigin, src string) {
	saved := m.grammar.ignoreBraces
	defer func() { m.grammar.ignoreBraces = saved }()
	m.grammar.ignoreBraces = origin.IgnoreBraces
	m.sourceBase = origin.Gap - m.stmtLine(body)
	block, ok := body.Cmd.(*syntax.Block)
	if !ok || len(body.Redirs) != 0 || body.Negated || body.Background || len(block.Stmts) != len(origin.Lines) {
		m.eval(body, src)
		return
	}
	for i, st := range block.Stmts {
		if m.stopList() {
			return
		}
		m.sourceBase = origin.Lines[i] - m.stmtLine(st)
		m.eval(st, src)
	}
}

// Ordinary shell functions share the current directory and globals. Only
// positional parameters and declarations explicitly marked local unwind.
func (m *machine) callFunction(body *syntax.Stmt, argv []string, src string, scratch *housekeeping.Scratch) {
	m.invokeFunction(body, argv, src, scratch, nil)
}

const defaultFuncNest = 700

// Eager Ksh setup runs the replacement definition in a new call frame.
// Only that invocation retains the autoload file as its trace location.
func (m *machine) invokeFunction(body *syntax.Stmt, argv []string, src string, scratch *housekeeping.Scratch, first *functionOrigin) {
	if body == nil && m.lazy[argv[0]].copyFailed {
		m.status = 0
		return
	}
	depth := 1
	if m.frame != nil {
		depth += m.frame.depth
	}
	// Include calls inherited across a native pipeline or subshell,
	// but do not count source frames. Unsetting FUNCNEST hides the
	// parameter without disabling its last configured limit.
	limit := m.hiddenFuncNest
	if raw, ok := m.lookupVar("FUNCNEST"); ok {
		limit, _ = integerNumber(raw)
	} else if m.types["FUNCNEST"] == "" {
		// A zero-value machine has not initialized its special parameters.
		limit = defaultFuncNest
	}
	if m.trace.FunctionDepth >= limit && limit >= 0 {
		prefix := clean(argv[0]) + ":"
		if m.sourceLine > 0 && !m.tty {
			prefix += strconv.Itoa(m.sourceLine) + ":"
		}
		fmt.Fprintln(os.Stderr, prefix, "maximum nested function level reached; increase FUNCNEST?")
		m.status, m.pipe, m.interrupted, m.textFailure = 1, nil, true, nestingFailure
		return
	}
	// Bound runaway recursion even if the script disables FUNCNEST.
	if depth > 4096 {
		m.interrupted = true
		m.fail(fmt.Errorf("function nesting limit reached"))
		return
	}
	var reveal func()
	if owner := m.privateOwner(); owner != nil {
		reveal = m.hidePrivate(owner)
	}
	index, pos, off := m.varState("OPTIND"), m.optPosition, m.optOffset
	if index.set {
		pos, off = m.optionCursor(index.value)
	}
	m.optPosition, m.optOffset = 0, 0
	if index.set {
		if err := m.storeScalar("OPTIND", "1"); err != nil {
			m.fail(err)
			return
		}
	}
	defer func() {
		// A function scopes the cursor, but changes to the visibility and
		// export attribute of OPTIND survive unless explicitly localized.
		if _, set := m.lookupVar("OPTIND"); set {
			value := index.value
			if !index.set {
				value = strconv.Itoa(max(1, pos))
			}
			if err := m.storeScalar("OPTIND", value); err != nil {
				m.fail(err)
			}
		}
		m.optPosition, m.optOffset = pos, off
	}()
	savedOpts := m.options()
	origin := m.functionFiles[argv[0]]
	if argv[0] == "(anon)" {
		// Anonymous functions are defined at the call site and have no
		// entry in the function table.
		origin = m.definitionOrigin()
	}
	if first != nil {
		origin.File, origin.Line = first.File, first.Line
	}
	fileName := origin.File
	if fileName == "" {
		fileName = "zsh"
	}
	spec := m.lazy[argv[0]]
	if spec.init {
		fileName = ""
	}
	popTrace := m.pushTrace(argv[0], fileName, origin.Line, false)
	prev, args, zero := m.frame, m.args, m.zero
	m.trace.FunctionDepth++
	m.frame = &callFrame{scratch: scratch, parent: prev, locals: make(map[string]savedLocal), depth: depth}
	m.args = argv[1:]
	if !savedOpts.noFunctionArgZero {
		m.zero = argv[0]
	}
	savedAliases := m.suppressAliases
	name := argv[0]
	m.suppressAliases = spec.unalias
	source, base := m.sourceName, m.sourceBase
	m.sourceName = argv[0]
	outerTrap := m.exitTrap
	m.exitTrap = nil
	restoreContext := m.pushContext("shfunc")
	// Lazy ksh initialization shares this frame, including locals and shifts.
	// +X keeps the parsed file as a fallback and calls again after unwinding.
	eager := spec.pendingCall()
	if eager {
		*spec.eager = false
	} else if spec.loading {
		stored := spec
		stored.loading, stored.init = false, false
		m.lazy[name] = stored
		if spec.init {
			delete(m.procedures, name)
		}
	}
	if spec.loading {
		context := "loadautofunc"
		if spec.init {
			context = "evalautofunc"
		}
		pop := m.pushContext(context)
		// Only a first lazy Zsh call defines nested functions in the file.
		// Ksh setup and later calls use the caller's current script.
		file := m.definitionFile
		if !spec.init {
			m.definitionFile = m.functionFiles[name].File
		}
		m.evalFunctionBody(body, origin, src)
		m.definitionFile = file
		pop()
	} else {
		m.evalFunctionBody(body, origin, src)
	}
	var repeat []string
	if eager && !m.stopList() {
		repeat = append([]string{name}, m.args...)
	} else if spec.init && !m.done && !m.interrupted {
		if def := m.procedures[name]; def == nil {
			m.fail(fmt.Errorf("%s: function not defined by file", name))
		} else if !m.stopList() {
			pop := m.pushContext("loadautofunc")
			// Ksh setup replaces the current frame with the new definition.
			// The declaration line applies to subsequent invocations.
			declared := m.functionFiles[name]
			file := declared.File
			if file == "" {
				file = "zsh"
			}
			m.trace.Frames[len(m.trace.Frames)-1].File = file
			m.evalFunctionBody(def, declared, src)
			pop()
		}
	}
	restoreContext()
	m.sourceName, m.sourceBase = source, base
	m.suppressAliases = savedAliases
	for m.events.auto == m.frame && m.events.parent != nil {
		m.popHistory()
	}
	m.restoreLocals(m.frame.locals)
	m.restoreContexts()
	popTrace()
	m.trace.FunctionDepth--
	// LOCAL_PATTERNS and LOCAL_OPTIONS restore independent state.
	if m.extra.localPatterns {
		m.extra.disabledPatterns = savedOpts.disabledPatterns
	} else {
		savedOpts.disabledPatterns = m.extra.disabledPatterns
	}
	if m.extra.localOptions {
		m.applyOptions(savedOpts)
	} else {
		m.extra.localOptions = savedOpts.localOptions
	}
	if m.frame.localTSTP {
		m.restoreTSTP(m.frame.savedTSTP)
	}
	if m.frame.localErrorTrap {
		m.errorTrap = m.frame.savedErrorTrap
	}
	m.frame, m.args = prev, args
	if reveal != nil {
		reveal()
	}
	if !savedOpts.noFunctionArgZero {
		m.zero = zero
	}
	// Crossing the function boundary replaces the handler's pipeline
	// with the function's own return status.
	if m.errorHandled {
		m.pipe = nil
	}
	localTrap := m.exitTrap
	m.exitTrap = outerTrap
	// An explicit exit unwinds functions before shell cleanup. Keep its
	// requested code separate from the status visible to each local trap.
	if !m.interrupted {
		overridden := m.runTrap(localTrap, true)
		if m.done && m.deferredExit != nil && m.frame == nil {
			if !overridden {
				m.status = *m.deferredExit
			}
			m.deferredExit = nil
			m.finishExitTrap()
		}
	}
	// A fatal interruption unwinds the remaining frames without
	// executing their EXIT actions.
	if m.interrupted {
		m.exitAfterError = false
	}
	if repeat != nil && !m.stopList() {
		// A replacement +X file must not start another setup after the
		// frame has unwound, bypassing the function depth limit.
		if def := m.procedures[name]; def != nil && !m.lazy[name].pendingCall() {
			m.invokeFunction(def, repeat, src, scratch, &origin)
		} else {
			m.fail(fmt.Errorf("%s: function not defined by file", name))
		}
	}
}

func (m *machine) restoreLocals(locals map[string]savedLocal) {
	for k, old := range locals {
		m.restoreVar(k, old.state)
		m.bindTie(k, old.tie)
		m.markHideValue(k, old.hideValue)
		m.setAttributes(k, old.attributes)
		m.markUnique(k, old.unique)
		m.markJustify(k, old.justify)
		m.markCase(k, old.caseFlag)
		m.markReadonly(k, old.readonly)
		if old.typed {
			if m.types == nil {
				m.types = map[string]string{}
			}
			m.types[k] = old.kind
		} else {
			delete(m.types, k)
		}
	}
}

func (m *machine) captureLocal(k string) savedLocal {
	kind, typed := m.types[k]
	state := m.varState(k)
	// Zsh restores a shadowed RANDOM by reseeding from one saved draw.
	if k == "RANDOM" && state.set {
		state.value = m.randomValue()
	}
	return savedLocal{
		tie: m.ties[k], state: state, kind: kind, typed: typed, unique: m.unique[k], hideValue: m.hideValue[k], attributes: m.attributes[k],
		justify: m.justifications[k], caseFlag: m.caseFlags[k], readonly: m.readonly[k],
	}
}

// A native stage inherits the enclosing scope without inheriting its
// control flow. Only a function call crosses a private visibility boundary.
func (m *machine) privateOwner() *callFrame {
	if m.frame == nil {
		return m.inheritedPrivate
	}
	if len(m.frame.private) > 0 {
		return m.frame
	}
	return nil
}

func (m *machine) privateParameter(k string) bool {
	f := m.privateOwner()
	return f != nil && f.private[k]
}

// Find the nearest hidden binding, stopping at an intervening local.
func (m *machine) hiddenPrivate(k string) *callFrame {
	if m.frame == nil {
		return nil
	}
	for f := m.frame; f != nil; f = f.parent {
		if old, ok := f.locals[k]; ok && !old.peerOnly {
			if f != m.frame && f.private[k] {
				return f
			}
			return nil
		}
	}
	f := m.inheritedPrivate
	if f != nil && f.private[k] {
		return f
	}
	return nil
}

func (m *machine) privateWithoutOuter(k string) bool {
	return m.hiddenPrivate(k) != nil && !hasOuter(m.varState(k))
}

// Replacing a global parameter removes its hidden binding as well.
// A local binding can change value but cannot be retyped across private.
func (m *machine) replacePrivateOuter(k string, unset bool) error {
	f := m.hiddenPrivate(k)
	if f == nil {
		return nil
	}
	if m.localParameter(k) {
		if unset {
			return nil
		}
		return declarationError{"", k + ": can't change parameter attribute"}
	}
	delete(f.private, k)
	delete(f.locals, k)
	delete(f.hidden, k)
	if f == m.inheritedPrivate {
		delete(m.inheritedLocals, k)
	}
	return nil
}

func hasOuter(st varState) bool {
	return st.set || st.indexed || st.assoc != nil || st.pending
}

// A callee sees the binding below each private parameter. Save changes to
// that binding for the eventual return of the declaring function.
func (m *machine) hidePrivate(f *callFrame) func() {
	inner, outer := make(map[string]savedLocal), make(map[string]savedLocal)
	for k := range f.private {
		inner[k], outer[k] = m.captureLocal(k), f.locals[k]
	}
	f.hidden = inner
	m.restoreLocals(outer)
	return func() {
		f.hidden = nil
		for k := range inner {
			f.locals[k] = m.captureLocal(k)
		}
		m.restoreLocals(inner)
	}
}

// Save both sides of tied parameters before a temporary assignment.
func (m *machine) rememberVariable(saved map[string]savedLocal, name string) {
	names := append([]string{name, m.tiedPeer(name)}, sharedScalarNames(name)...)
	if m.watchParameter(name) {
		m.activateWatch()
		names = append(names, "WATCH", "watch")
	}
	for _, k := range names {
		if _, ok := saved[k]; k != "" && !ok {
			old := m.captureLocal(k)
			old.peerOnly = k != name
			saved[k] = old
		}
	}
}

// Zsh restores a scoped tied parameter via the side that was bound.
// Restoring an empty scalar re-splits it into one empty array element,
// whereas restoring a zero-element array keeps it empty.
func (m *machine) saveBinding(saved map[string]savedLocal, name string) {
	old, exists := saved[name]
	if exists {
		old.peerOnly = false
		saved[name] = old
		return
	}
	m.rememberVariable(saved, name)
	if peer := pathPeer(name); peer != "" && pathScalar(name) == "" && saved[name].state.set {
		array := saved[peer]
		array.state = varState{}
		saved[peer] = array
	}
}

// Prefixes preserve scalar attributes. Functions export their temporary
// values through the EXIT trap. Builtins retain the previous export state.
func (m *machine) withCommandPrefix(prefix []string, bases map[string]int, writes []arrayWrite, export bool, call func()) {
	if len(prefix) == 0 && len(writes) == 0 {
		call()
		return
	}
	saved := make(map[string]savedLocal)
	defer m.restoreLocals(saved)
	for i := 0; ; i++ {
		for len(writes) > 0 && writes[0].before == i {
			w := writes[0]
			writes = writes[1:]
			m.saveBinding(saved, w.name)
			if err := m.commitArray(w); err != nil {
				m.fail(err)
				return
			}
		}
		if i == len(prefix) {
			break
		}
		k, v, _ := strings.Cut(prefix[i], "=")
		m.saveBinding(saved, k)
		if pathScalar(k) == "" {
			if _, indexed := m.arrays[k]; indexed || m.assoc[k] != nil {
				m.markUnique(k, false)
				// Start a fresh binding before marking the function prefix
				// for export. storeScalar drops an old array's export flag.
				if _, tied := m.ties[k]; export && !tied && !m.readonly[k] {
					delete(m.arrays, k)
					delete(m.assoc, k)
					delete(m.assocOrders, k)
				}
			}
			if export {
				m.markPending(k)
			}
		}
		if base := bases[k]; base != 0 && isIntegerKind(m.types[k]) {
			m.types[k] = integerKind(base)
		}
		if err := m.setVar(k, v); err != nil {
			m.fail(err)
			return
		}
	}
	call()
}

func (m *machine) saveLocal(k string) {
	if _, saved := m.frameLocal(k); saved {
		return
	}
	if _, ok := m.ties[k]; ok {
		// A local hides only its own name, unlike a temporary prefix.
		peer := m.tiedPeer(k)
		_, saved := m.frame.locals[peer]
		m.rememberVariable(m.frame.locals, k)
		if !saved {
			delete(m.frame.locals, peer)
		}
		delete(m.ties, k)
	} else {
		m.saveSharedValue(k)
		m.saveBinding(m.frame.locals, k)
	}
	delete(m.readonly, k)
	delete(m.justifications, k)
	delete(m.caseFlags, k)
	delete(m.hideValue, k)
	delete(m.attributes, k)
	delete(m.unique, k)
	delete(m.types, k)
}

// Shell functions and EXIT traps see a signed int. Only the process
// boundary truncates a status to its low eight bits.
func (m *machine) completionStatus(argv []string, previous int) (int, error) {
	args := argv[1:]
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	switch len(args) {
	case 0:
		return previous, nil
	case 1:
		env := wordEnv{machine: m, status: previous, shell: m.vars, arrays: m.arrays, assoc: m.assoc, opts: m.options()}
		n, err := letValue(m, env, strings.TrimSpace(args[0]))
		if err != nil {
			m.reportCommandError("", err)
			if argv[0] == "return" && m.returnTarget() != nil {
				m.interrupted = true
			}
			return 0, nil
		}
		return int(int32(n)), nil
	default:
		return 0, fmt.Errorf("too many arguments")
	}
}

func (m *machine) returnFrom(argv []string, status int) error {
	target := m.returnTarget()
	if target == nil && !m.tty {
		target = &m.done
	}
	if target == nil {
		return fmt.Errorf("use return [status] inside a function or sourced file")
	}
	status, err := m.completionStatus(argv, status)
	if err != nil {
		return err
	}
	m.status = status
	*target = true
	if m.done {
		m.finishExitTrap()
	}
	return nil
}
