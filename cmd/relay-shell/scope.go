package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Scalars live in one of two places. Exported scalars stay in the process
// environment, which every child receives. Shell-only scalars stay in
// m.vars and reach only native child shells, ( ... ) and $( ... ), through
// shellVarsKey. A name is never in both places. m.pending records names
// with export metadata only (arrays and scalars awaiting a first value).
const shellVarsKey = "RLSH_SHELL_VARS"

type varState struct {
	hiddenFuncNest         int
	secondsStart           time.Time
	defaultPrompt          bool
	assoc                  map[string]string
	order                  assocOrder
	array                  []string
	indexed                bool
	value, environment     string
	set, exported, pending bool
}

func (m *machine) lookupVar(k string) (string, bool) {
	if k == "TTYIDLE" {
		return m.ttyIdle(), true
	}
	v, ok := m.vars[k]
	if !ok {
		v, ok = m.rawEnv(k)
	}
	if k == "SECONDS" && ok {
		v = m.secondsValue(v)
	}
	return v, ok
}

// Keep the assigned offset in normal scalar storage so exporting it
// takes a snapshot. Only shell reads add elapsed time. Changing the
// display type must preserve the fractional part of a running timer.
func (m *machine) secondsValue(offset string) string {
	if m.secondsStart.IsZero() {
		return offset
	}
	elapsed := time.Since(m.secondsStart)
	kind := m.types["SECONDS"]
	if n, err := integerNumber(offset); err == nil {
		if !isFloatKind(kind) {
			return formatInteger(n+int(elapsed/time.Second), integerBase(kind))
		}
		return rawFloat(float64(n) + elapsed.Seconds())
	}
	f, _ := strconv.ParseFloat(offset, 64)
	f += elapsed.Seconds()
	if isFloatKind(kind) {
		return rawFloat(f)
	}
	return formatInteger(int(math.Floor(f)), integerBase(kind))
}

func (m *machine) varState(k string) (state varState) {
	if k == "SECONDS" {
		defer func() { state.secondsStart = m.secondsStart }()
	}
	if a := m.assoc[k]; a != nil {
		return varState{assoc: a, order: m.assocOrders[k], pending: m.pending[k]}
	}
	if list, ok := m.arrays[k]; ok {
		return varState{indexed: true, array: list, pending: m.pending[k]}
	}
	if v, ok := m.vars[k]; ok {
		return varState{value: v, set: true, pending: m.pending[k], defaultPrompt: m.defaultPrompts[k]}
	}
	if v, ok := os.LookupEnv(k); ok {
		raw, _ := m.rawEnv(k)
		return varState{value: raw, environment: v, set: true, exported: true}
	}
	return varState{pending: m.pending[k], hiddenFuncNest: m.hiddenFuncNest}
}

func (m *machine) restoreVar(k string, st varState) {
	if k == "RANDOM" && st.set {
		n, _ := integerNumber(st.value)
		m.random.seed(uint32(n))
	}
	if k == "FUNCNEST" && !st.set {
		m.hiddenFuncNest = st.hiddenFuncNest
	}
	if m.defaultPrompts != nil && (k == "PS1" || k == "PS2") {
		m.defaultPrompts[k] = st.defaultPrompt
	}
	if k == "SECONDS" {
		m.secondsStart = st.secondsStart
	}
	m.unsetVar(k)
	if st.pending {
		m.markPending(k)
	}
	if st.assoc != nil {
		if m.assoc == nil {
			m.assoc = map[string]map[string]string{}
		}
		m.assoc[k] = st.assoc
		m.rememberOrder(k, st.order)
		return
	}
	if st.indexed {
		if m.arrays == nil {
			m.arrays = map[string][]string{}
		}
		m.arrays[k] = st.array
		return
	}
	if !st.set {
		return
	}
	if st.exported {
		// Restoring a shadowed startup integer exports the parsed
		// value, even if its original environment used another base.
		if importedInteger(k, st.value, st.environment) {
			st.environment = st.value
		}
		_ = m.storeEnv(k, st.value, st.environment)
		return
	}
	m.setShell(k, st.value)
}

func (m *machine) setShell(k, v string) {
	if m.vars == nil {
		m.vars = map[string]string{}
	}
	m.vars[k] = v
}

func (m *machine) markPending(k string) {
	if m.pending == nil {
		m.pending = map[string]bool{}
	}
	m.pending[k] = true
}

type readonlyError string

func (k readonlyError) Error() string { return "read-only variable: " + string(k) }
func processInteger(k string) bool    { return k == "ARGC" || k == "PPID" || k == "TTYIDLE" }

func (m *machine) checkWritable(k string) error {
	if m.privateWithoutOuter(k) {
		return declarationError{"", k + ": can't change parameter attribute"}
	}
	if processInteger(k) || m.readonly[k] || (k == "modules" || k == "parameters" || k == "history" || k == "HISTCMD" || m.widgetParameter(k) || k == "termcap" || k == "terminfo") && !m.localParameter(k) || m.readonlyTable(k) || m.dynamicArrayParameter(k) {
		return readonlyError(k)
	}
	return nil
}
func (m *machine) markReadonly(k string, on bool) {
	if !on {
		delete(m.readonly, k)
		return
	}
	if m.readonly == nil {
		m.readonly = make(map[string]bool)
	}
	m.readonly[k] = true
}

// Assign keeps the existing export state of a name.
func (m *machine) setVar(k, v string) error {
	if err := m.checkWritable(k); err != nil {
		return err
	}
	if m.editing != nil && !m.localParameter(k) {
		if ok, err := m.editing.assign(m, k, v); ok {
			return err
		}
	}
	if k == "argv" {
		m.args = []string{v}
		return nil
	}
	if t, ok := m.ties[k]; ok {
		if k == t.Array {
			return m.setArray(k, []string{v})
		}
		return m.storeTied(t, k, strings.Split(v, t.Sep))
	}
	if pathScalar(k) != "" || k == "watch" && m.watchParameter(k) {
		return m.setArray(k, []string{v})
	}
	if peer := pathPeer(k); peer != "" {
		delete(m.arrays, peer)
		if m.unique[k] {
			v = strings.Join(uniqueValues(strings.Split(v, ":")), ":")
		}
	}
	if _, indexed := m.arrays[k]; indexed || m.assoc[k] != nil {
		if err := m.replacePrivateOuter(k, false); err != nil {
			return err
		}
	}
	if k == "USERNAME" {
		v = processUsername()
	}
	if k == "HISTCHARS" || k == "histchars" || k == "KEYBOARD_HACK" {
		v = m.editorCharacters(k, v)
	}
	if err := m.storeScalar(k, v); err != nil {
		return err
	}
	return m.shareScalar(k, v)
}

// A write through the array side uses its own -U attribute, not the scalar's.
func (m *machine) storeScalar(k, v string) error {
	if k == "RANDOM" {
		n, _ := integerNumber(v)
		m.random.seed(uint32(n))
		if _, ok := os.LookupEnv(k); ok || m.pending[k] {
			v = m.randomValue()
		}
	}
	if k == "SECONDS" {
		m.secondsStart = time.Now()
	}
	if k == "WATCH" && m.watchParameter(k) {
		m.activateWatch()
		m.markLazyParameter(k, paramLoaded)
		if m.lazyParams["watch"] == paramLoaded {
			m.cacheWatch(strings.Split(v, ":"))
		}
	}
	if k == "HISTSIZE" || k == "SAVEHIST" {
		if n, err := strconv.Atoi(v); err == nil {
			if k == "HISTSIZE" {
				v = strconv.Itoa(max(1, n))
				defer m.trimEvents()
			} else {
				v = strconv.Itoa(max(0, n))
			}
		}
	}
	if j := m.justifications[k]; j.Mode != 0 && j.Width == 0 && v != "" {
		j.Width = inferredWidth(v)
		m.markJustify(k, j)
	}
	if k == "PATH" {
		m.cmdHash = commandHashes{}
	}
	// An array's export attribute does not transfer to a new scalar.
	if _, indexed := m.arrays[k]; indexed || m.assoc[k] != nil {
		delete(m.pending, k)
	}
	delete(m.arrays, k)
	delete(m.assoc, k)
	delete(m.assocOrders, k)
	if _, ok := os.LookupEnv(k); ok || m.pending[k] {
		delete(m.vars, k)
		delete(m.pending, k)
		return m.storeEnv(k, v, m.caseScalar(k, floatDisplay(m.types[k], v)))
	}
	m.setShell(k, v)
	return nil
}

// Preserve the unformatted scalar and its type when removing -x.
func (m *machine) clearExport(k string) error {
	delete(m.pending, k)
	if v, ok := m.rawEnv(k); ok {
		if err := os.Unsetenv(k); err != nil {
			return err
		}
		delete(m.rawExports, k)
		if _, shell := m.vars[k]; !shell {
			m.setShell(k, v)
		}
	}
	return nil
}

func (m *machine) exportVar(k string) error {
	if _, ok := m.arrays[k]; ok || m.assoc[k] != nil {
		// Zsh records the export attribute on arrays, but no
		// scalar environment entry exists for their contents.
		m.markPending(k)
		return nil
	}
	if v, ok := m.vars[k]; ok {
		snapshot := v
		if k == "RANDOM" {
			snapshot = m.randomValue()
		}
		if k == "SECONDS" {
			snapshot = m.secondsValue(v)
		}
		delete(m.vars, k)
		delete(m.pending, k)
		return m.storeEnv(k, v, m.caseScalar(k, floatDisplay(m.types[k], snapshot)))
	}
	if _, ok := os.LookupEnv(k); !ok {
		// zsh: an exported name without a value is set but empty and
		// stays out of the environment until it is assigned.
		m.setShell(k, "")
		m.markPending(k)
	}
	return nil
}

const defaultHistChars = "!^#"

// Zsh checks only the retained bytes. Invalid input warns and leaves
// the previous value in place without failing the assignment.
func (m *machine) editorCharacters(k, v string) string {
	name := "HISTCHARS"
	limit := 3
	if k == "KEYBOARD_HACK" {
		name, limit = k, 1
		if len(v) > limit {
			m.reportCommandError("", errors.New("Only one KEYBOARD_HACK character can be defined"))
		}
	}
	v = v[:min(len(v), limit)]
	for i := 0; i < len(v); i++ {
		if v[i] >= 128 {
			m.reportCommandError("", errors.New(name+" can only contain ASCII characters"))
			for _, key := range append([]string{k}, sharedScalarNames(k)...) {
				if old, ok := m.lookupVar(key); ok {
					return old
				}
			}
			if name == "HISTCHARS" {
				return defaultHistChars
			}
			return ""
		}
	}
	return v
}

const defaultWordChars = "*?_-.[]~=/&;!#$%^(){}<>"

// Zsh reserves these locale categories even when they are unset.
// Other LC_* names (including LC_MONETARY) are ordinary variables.
func localeParameter(k string) bool {
	switch k {
	case "LANG", "LC_ALL", "LC_COLLATE", "LC_CTYPE", "LC_MESSAGES", "LC_NUMERIC", "LC_TIME":
		return true
	}
	return false
}

func specialString(k string) bool {
	if localeParameter(k) {
		return true
	}
	switch k {
	case "_", "USERNAME", "KEYBOARD_HACK", "WORDCHARS", "SPROMPT", "NULLCMD", "READNULLCMD":
		return true
	}
	return len(sharedScalarNames(k)) != 0
}

// A whole-array assignment replaces ordinary Zsh numeric parameters,
// including local capture variables declared with integer. Native bind
// contracts and the shell's own numeric parameters keep their types.
func (m *machine) canAssignArray(k string) bool {
	if specialString(k) && !m.attributes[k].Plain {
		return false
	}
	switch k {
	case "pipestatus", "PIPESTATUS", "SECONDS", "SHLVL", "OPTIND", "FUNCNEST", "RANDOM", "COLUMNS", "LINES", "HISTSIZE", "SAVEHIST":
		return false
	case "CURSOR", "CURRENT":
		if m.editing != nil && !m.localParameter(k) {
			return false
		}
	}
	kind := m.types[k]
	return kind == "" || isIntegerKind(kind) || isFloatKind(kind)
}

// Arrays retain their export attribute across updates, but never enter
// the process environment. Replacing a scalar starts a new array.
func (m *machine) prepareArray(k string) error {
	_, indexed := m.arrays[k]
	exported := m.pending[k]
	if !indexed && m.assoc[k] == nil {
		exported = m.extra.allExport && pathScalar(k) == ""
	}
	if err := m.unsetVar(k); err != nil {
		return err
	}
	delete(m.types, k)
	if exported {
		m.markPending(k)
	}
	return nil
}

func (m *machine) unsetVar(k string) error {
	if k == "KEYBOARD_HACK" {
		m.hiddenKeyboardHack = false
	}
	if k == "PATH" {
		m.cmdHash = commandHashes{}
	}
	delete(m.arrays, k)
	delete(m.assoc, k)
	delete(m.assocOrders, k)
	delete(m.vars, k)
	delete(m.pending, k)
	delete(m.rawExports, k)
	return os.Unsetenv(k)
}

// These declaration errors abort the current script even without ERR_EXIT.
type declarationError struct {
	variant, message string
}

func (e declarationError) Error() string { return e.message }

type declarationOptionError declarationError

func (e declarationOptionError) Error() string { return e.message }

func invalidDeclaration(variant, name string) error {
	problem := "not valid in this context: "
	if startsWithDigit(name) {
		problem = "not an identifier: "
	}
	return declarationError{variant, problem + name}
}

type declItem struct {
	literal     bool
	element     *elementDecl
	assoc       map[string]string
	order       assocOrder
	indexed     bool
	list        []string
	name, value string
	naked       bool
}

// declare runs export, local, typeset, declare and readonly. In a function, local,
// typeset and declare create a dynamic local that hides any outer value,
// including an exported one, until the function returns.
func (m *machine) scopedDeclaration(variant string, opts declOptions) bool {
	return !opts.global && m.frame != nil && (variant == "local" || variant == "private" || (variant != "export" && !opts.export && !opts.clearExport))
}

func (m *machine) declare(variant string, opts declOptions, items []declItem) error {
	export := opts.export
	// zsh GLOBAL_EXPORT: typeset -x in a function affects the global
	// unless the name is already local there; local -x stays local.
	scoped := m.scopedDeclaration(variant, opts)
	if opts.tied {
		return m.declareTie(variant, opts, items, scoped)
	}
	// A successful element assignment clears an earlier type error's
	// interrupt, but the builtin still returns failure.
	var failed, mathFailed bool
	lastElement := -1
	for i, it := range items {
		if it.element != nil {
			lastElement = i
		}
	}
	for i, it := range items {
		k := it.name
		if it.element != nil {
			if err := m.declareElement(variant, opts, scoped, it.element); err != nil {
				// Invalid ranges and list writes to scalar slices interrupt
				// evaluation while preserving the declaration's exit status.
				_, badRange := err.(invalidScalarIndex)
				decl, isDecl := err.(declarationError)
				if badRange || isDecl && decl.variant == "" && decl.message == k+": attempt to assign array value to non-array" {
					m.reportCommandError("", err)
					m.interrupted = true
					return nil
				}
				return err
			}
			continue
		}
		if !scoped && ((k == "modules" || k == "parameters" || k == "history" || k == "HISTCMD" || m.widgetParameter(k) || k == "termcap" || k == "terminfo") && !m.localParameter(k) || m.readonlyTable(k) || m.dynamicArrayParameter(k)) {
			if k == "historywords" {
				if !it.naked {
					return readonlyError(k)
				}
				pending := m.lazyParams[k] == paramUnloaded && !m.loadedModules["zsh/parameter"]["p:"+k]
				if pending && (it.indexed || it.assoc != nil || opts.integer || opts.floatMode != 0) {
					return declarationError{variant, k + ": can't change type of autoloaded parameter"}
				}
				if opts.readonly < 0 || it.assoc != nil || opts.integer || opts.floatMode != 0 {
					return declarationError{variant, k + ": can't change type of a special parameter"}
				}
				if opts == (declOptions{}) {
					if pending {
						fmt.Println(k)
					} else {
						_, value := m.declarationParts(k, varState{indexed: true, array: m.historyWords()})
						fmt.Println(k + "=" + value)
					}
				}
				continue
			}
			if m.readonlyModuleParameter(k) {
				if err := m.declareReadonlyModuleTable(variant, k, opts, it); err != nil {
					return err
				}
				continue
			}
			if m.tablePlaceholder(k) && it.naked && it.assoc != nil {
				return declarationError{variant, k + ": can't change type of autoloaded parameter"}
			}
			if opts.readonly < 0 {
				return declarationError{variant, k + ": can't change type of a special parameter"}
			}
			if !it.naked {
				return readonlyError(k)
			}
			continue
		}
		if processInteger(k) || k == contextScalar || k == contextArray || k == subshellLevel {
			if opts.readonly < 0 || processInteger(k) && (opts.clearInteger || opts.floatMode != 0 || opts.indexed || opts.associative) {
				return declarationError{variant, k + ": can't change type of a special parameter"}
			}
			if !it.naked {
				return m.contextAssignmentError(k, scoped)
			}
			if scoped {
				m.localContext(k, export)
			} else if (variant == "export" || export) && k != contextArray && !contextExported(k) {
				if err := os.Setenv(k, m.contextValue(k)); err != nil {
					return err
				}
			} else if !scoped && variant == "typeset" && opts == (declOptions{}) {
				fmt.Println(m.declarationValue(k, m.declarationState(k)))
			}
			continue
		}
		_, isLocal := m.frameLocal(k)
		if variant == "private" && isLocal {
			return declarationOptionError{variant, "can't change scope of existing param: " + k}
		}
		fresh := scoped && !isLocal
		// A new local shadows all outer attributes. Install -r only after
		// initialization succeeds, before processing another item of this command.
		if !fresh {
			// A scalar initializer alone cannot change an array's type.
			// Explicit numeric conversions and fresh locals are different.
			if !it.naked && !it.indexed && it.assoc == nil && !opts.integer && opts.floatMode == 0 {
				if _, indexed := m.arrays[k]; indexed || m.assoc[k] != nil || pathScalar(k) != "" {
					err := declarationError{variant, k + ": inconsistent type for assignment"}
					if i >= lastElement {
						return err
					}
					m.reportCommandError("", err)
					failed = true
					continue
				}
			}
			if opts.readonly < 0 {
				m.markReadonly(k, false)
			}
			if !it.naked && m.readonly[k] {
				return readonlyError(k)
			}
		}

		attrs := m.attributes[k]
		if fresh {
			attrs = parameterAttributes{Plain: (dimension(k) || localeParameter(k)) && (attrs.Plain || attrs.Hide || opts.hide > 0)}
		}
		if opts.hide != 0 {
			attrs.Hide = opts.hide > 0
		}
		// Reject conversions before evaluating an arithmetic initializer.
		if specialString(k) && !attrs.Plain {
			if !it.naked && (it.indexed || it.assoc != nil) {
				return declarationError{variant, k + ": can't assign array value to non-array special"}
			}
			if opts.integer || opts.floatMode != 0 || opts.indexed || opts.associative {
				return declarationError{variant, k + ": can't change type of a special parameter"}
			}
			if it.naked && !fresh {
				if _, set := m.lookupVar(k); !set {
					if export {
						m.markPending(k)
					} else if opts.clearExport {
						delete(m.pending, k)
					}
					m.setAttributes(k, attrs)
					continue
				}
			}
		}
		if fresh && attrs.Plain && it.indexed {
			m.saveLocal(k)
			m.setAttributes(k, attrs)
		}
		itemOpts := opts
		if (opts.integer || opts.floatMode != 0) && !it.indexed && it.assoc == nil {
			if mathFailed {
				// Later items are still declared but their initializers don't run.
				it.value, it.naked = "0", false
			} else if expr := parseCallExpression(strings.TrimSpace(it.value), it.literal); expr != nil || it.literal && strings.TrimSpace(it.value) != "" {
				var err error
				if expr == nil {
					expr, err = parseLet(strings.TrimSpace(it.value))
				}
				if errors.Is(err, errInteger) {
					return err
				}
				// Install the new type before reading a self-reference.
				// An existing numeric parameter retains its old value.
				same := !fresh && (opts.integer && isIntegerKind(m.types[k]) || opts.floatMode != 0 && isFloatKind(m.types[k]))
				if !same {
					zero := declItem{name: k, value: "0"}
					if err := m.declareItem(variant, opts, zero, scoped, isLocal); err != nil {
						return err
					}
					isLocal = scoped
				}
				var n formatValue
				var base int
				if !it.literal {
					// Expanded initializers are data. Preserve declaration error
					// status without granting access to the writable evaluator.
					n, err = (numericEvaluator{machine: m}).formatNode(expr, 0)
				} else if err == nil {
					n, base, err = m.numericInitializer(expr)
				} else {
					err = m.initializerSyntaxError(it.value, err)
				}
				if err != nil {
					if errors.Is(err, errInteger) {
						return err
					}
					m.reportCommandError("", err)
					mathFailed = true
					failed = failed || same
					n = formatValue{}
				}
				if opts.integer {
					it.value = strconv.Itoa(n.integer())
					if opts.base == 0 && integerBase(m.types[k]) == 0 {
						itemOpts.base = base
					}
				} else {
					it.value = rawFloat(n.number())
				}
			}
		}
		if err := m.declareItem(variant, itemOpts, it, scoped, isLocal); err != nil {
			return err
		}
		if opts.clearExport {
			if err := m.clearExport(k); err != nil {
				return err
			}
		}
		if variant == "private" && scoped {
			if m.frame.private == nil {
				m.frame.private = map[string]bool{}
			}
			m.frame.private[k] = true
		}
		if (it.indexed || it.assoc != nil) && (export || variant == "export") {
			m.markPending(k)
		}
		m.setAttributes(k, attrs)
		if opts.hideValue != 0 {
			m.markHideValue(k, opts.hideValue > 0)
		}
		if opts.readonly > 0 {
			m.markReadonly(k, true)
		}
	}
	if mathFailed {
		m.interrupted = true
		m.status = 0
		if failed {
			m.status = 1
		}
		return nil
	}
	if failed {
		return errDeclarationReported
	}
	return nil
}

var errDeclarationReported = errors.New("declaration failed")

func (m *machine) declareItem(variant string, opts declOptions, it declItem, scoped, isLocal bool) error {
	k, export := it.name, opts.export
	if k == "SECONDS" {
		if opts.indexed || opts.associative || opts.clearInteger || opts.clearFloat != 0 {
			return declarationError{variant, k + ": can't change type of a special parameter"}
		}
		kind := m.types[k]
		fresh := scoped && !isLocal
		if it.naked && !fresh && opts.floatMode == 0 {
			if _, ok := m.lookupVar(k); !ok {
				if export {
					m.markPending(k)
				}
				return nil
			}
		}
		if fresh && !opts.integer && opts.floatMode == 0 && isFloatKind(kind) {
			opts.floatMode, opts.precision = kind[len(floatPrefix)], floatDigits(kind)
		}
		if opts.floatMode == 0 && (fresh || opts.integer) {
			opts.integer = true
			if opts.base == 0 {
				opts.base = integerBase(kind)
				if opts.base == 0 {
					opts.base = 10
				}
			}
		}
		if it.naked && !fresh && (opts.integer || opts.floatMode != 0) {
			if _, ok := m.lookupVar(k); ok {
				if opts.integer {
					m.types[k] = integerKind(opts.base)
				} else {
					n := opts.precision
					if n == 0 {
						n = floatDigits(kind)
					}
					if n == 0 {
						n = 10
					}
					m.types[k] = floatPrefix + string(opts.floatMode) + strconv.Itoa(n)
				}
				if export {
					return m.exportVar(k)
				}
				return nil
			}
		}
	}
	attr := m.attributes[k]
	plain := attr.Plain || dimension(k) && scoped && !isLocal && (opts.hide > 0 || attr.Hide)
	specialInt := specialInteger(k) && !plain
	if specialInt && dimension(k) && it.naked && (!scoped || isLocal) {
		if _, set := m.lookupVar(k); !set {
			if export {
				m.markPending(k)
			}
			return nil
		}
	}
	if specialInt && (opts.clearInteger || opts.floatMode != 0 || opts.indexed || opts.associative) {
		return declarationError{variant, k + ": can't change type of a special parameter"}
	}
	if (k == "SHLVL" || k == "OPTIND" || specialInt) && (scoped && !isLocal || !it.naked || opts.integer) {
		opts.integer = true
		if specialInt && opts.base == 0 {
			opts.base = integerBase(m.types[k])
		}
		if !specialInt || opts.base == 0 {
			opts.base = 10
		}
	}
	// Declarations without a value have the export attribute but no
	// environment entry until their first assignment.
	autoPending := false
	if it.naked && (m.extra.allExport || export) && !it.indexed && it.assoc == nil {
		st := m.varState(k)
		autoPending = scoped && !isLocal || !st.set && !st.indexed && st.assoc == nil
		export = export || autoPending
	}
	// A change of underlying scalar type discards prior justification.
	if (!scoped || isLocal) && (opts.integer && !isIntegerKind(m.types[k]) || opts.clearInteger && isIntegerKind(m.types[k])) {
		delete(m.justifications, k)
	}
	widthChange := opts.justify.Mode != 0 || opts.clearJustify != 0
	if widthChange {
		if scoped && !isLocal {
			m.saveLocal(k)
		}
		m.changeJustify(k, opts)
	}
	caseChange := opts.lower != 0 || opts.upper != 0
	if caseChange {
		if scoped && !isLocal {
			m.saveLocal(k)
		}
		flag := m.caseFlags[k]
		if opts.lower < 0 && flag == "l" || opts.upper < 0 && flag == "u" {
			flag = ""
		}
		if opts.lower > 0 {
			flag = "l"
		}
		if opts.upper > 0 {
			flag = "u"
		}
		m.markCase(k, flag)
	}
	if widthChange || caseChange || opts.readonly != 0 || opts.hideValue != 0 {
		if it.naked && !export && variant != "export" && (!scoped || isLocal) && !opts.integer && !opts.clearInteger && opts.floatMode == 0 && opts.clearFloat == 0 && !opts.unique && !opts.clearUnique && !it.indexed && it.assoc == nil {
			st := m.declarationState(k)
			if st.set || st.indexed || st.assoc != nil {
				return nil
			}
		}
	}
	if variant == "export" && !it.indexed && it.assoc == nil && !opts.integer && opts.floatMode == 0 && !opts.unique {
		if !it.naked {
			if err := m.assign(k, it.value, m.types[k]); err != nil {
				return err
			}
		}
		if err := m.exportVar(k); err != nil {
			return err
		}
		return nil
	}
	if opts.unique || opts.clearUnique {
		fresh := scoped && !isLocal
		if fresh {
			m.saveLocal(k)
		}
		m.markUnique(k, opts.unique)
		if it.naked && !export && !opts.associative {
			if scalar := pathScalar(k); scalar != "" {
				list, exists := m.arrays[k]
				if !exists {
					if v, ok := m.lookupVar(scalar); ok {
						list = strings.Split(v, ":")
					}
				}
				if fresh {
					list = nil
				}
				if err := m.setArray(k, list); err != nil {
					return err
				}
				return nil
			}
			if !fresh {
				if list, ok := m.arrays[k]; ok {
					if err := m.setArray(k, list); err != nil {
						return err
					}
					return nil
				}
				if v, ok := m.lookupVar(k); ok && !it.indexed {
					if err := m.setVar(k, v); err != nil {
						return err
					}
					return nil
				}
			}
		}
	}
	if it.assoc != nil {
		if scoped && !isLocal {
			m.saveLocal(k)
			delete(m.pending, k)
		} else if m.assoc[k] != nil && it.naked {
			return nil
		}
		if m.aliasParameter(k) {
			if m.lazyParams[k] == paramUnloaded {
				return declarationError{variant, k + ": can't change type of autoloaded parameter"}
			}
			if !it.naked {
				m.writeAliasParameter(k, it.assoc, it.order, false, false)
			}
			return nil
		}
		if err := m.setOrderedAssoc(k, it.assoc, it.order); err != nil {
			return err
		}
		return nil
	}
	if it.indexed || (it.naked && scoped && !isLocal && pathScalar(k) != "") {
		if scoped && !isLocal {
			m.saveLocal(k)
			delete(m.pending, k)
		} else if _, exists := m.arrays[k]; (exists || pathScalar(k) != "") && it.naked {
			return nil
		}
		if err := m.setArray(k, it.list); err != nil {
			return err
		}
		return nil
	}
	if opts.floatMode != 0 && k != "SHLVL" && k != "OPTIND" {
		return m.declareFloat(k, it, opts, scoped && !isLocal)
	}
	if (!scoped || isLocal) && isFloatKind(m.types[k]) && (opts.clearFloat == m.types[k][len(floatPrefix)] || opts.integer) {
		v, _ := m.lookupVar(k)
		if opts.integer && it.naked {
			f, err := m.floatValue(v)
			if err != nil {
				return err
			}
			it.value = strconv.Itoa(int(f))
			it.naked = false
		} else if !opts.integer {
			v = floatDisplay(m.types[k], v)
			delete(m.types, k)
			if err := m.setVar(k, v); err != nil {
				return err
			}
			if it.naked && !export {
				return nil
			}
		}
	}
	if opts.clearFloat != 0 && it.naked && !export && !scoped {
		return nil
	}
	if opts.clearInteger && !opts.integer && (!scoped || isLocal) && isIntegerKind(m.types[k]) {
		delete(m.types, k)
		if it.naked && !export {
			return nil
		}
	}
	if opts.integer {
		_, existed := m.lookupVar(k)
		fresh := scoped && !isLocal
		if m.tiedPeer(k) != "" {
			return errInteger
		}
		if scoped && !isLocal {
			m.saveLocal(k)
			if err := m.unsetVar(k); err != nil {
				return err
			}
		} else if it.naked {
			it.value, _ = m.lookupVar(k)
		}
		if export && it.naked && (fresh || !existed) {
			if err := m.assignValue(k, "0", arithmeticKind, opts.base, false); err != nil {
				return err
			}
			m.markPending(k)
			return nil
		}
		if err := m.assignBase(k, it.value, arithmeticKind, opts.base); err != nil {
			return err
		}
		if export {
			if err := m.exportVar(k); err != nil {
				return err
			}
		}
		return nil
	}
	if it.naked && (isLocal || !scoped) {
		if export && k == "RANDOM" {
			return m.exportVar(k)
		}
		st := m.declarationState(k)
		if st.indexed || st.assoc != nil {
			if export {
				m.markPending(k)
			} else if opts == (declOptions{}) {
				_, value := m.declarationParts(k, st)
				fmt.Println(k + "=" + value)
			}
			return nil
		}
		if !export && st.set {
			if !opts.global && !opts.clearExport && opts.hide == 0 {
				fmt.Println(k + "=" + declarationQuote(st.value))
			}
			return nil
		}
	}
	if scoped && !isLocal {
		m.saveLocal(k)
		// A fresh local scalar also replaces the tied array view.
		if peer := pathPeer(k); peer != "" && pathScalar(k) == "" {
			delete(m.arrays, peer)
		}
		// The local hides the outer value and its export.
		if err := m.unsetVar(k); err != nil {
			return err
		}
		if k == "USERNAME" {
			m.setShell(k, processUsername())
		} else {
			m.setShell(k, "")
		}
		if it.naked {
			if err := m.shareScalar(k, ""); err != nil {
				return err
			}
		}
	} else if it.naked {
		if _, set := m.lookupVar(k); !set {
			m.setShell(k, "")
		}
	}
	if autoPending {
		m.markPending(k)
		return nil
	}
	if !it.naked {
		if err := m.assign(k, it.value, m.types[k]); err != nil {
			return err
		}
	}
	if export {
		if err := m.exportVar(k); err != nil {
			return err
		}
	}
	return nil
}

// Zsh's built-in colon-separated scalar/array pairs share the same
// assignment and scope rules, even for values unrelated to directories.
var tiedScalars = map[string]string{
	"PATH": "path", "FPATH": "fpath", "CDPATH": "cdpath",
	"MANPATH": "manpath", "MAILPATH": "mailpath", "FIGNORE": "fignore",
	contextScalar: contextArray, "PSVAR": "psvar", "MODULE_PATH": "module_path",
}

var tiedArrays = func() map[string]string {
	names := make(map[string]string, len(tiedScalars))
	for scalar, array := range tiedScalars {
		names[array] = scalar
	}
	return names
}()

func pathScalar(name string) string { return tiedArrays[name] }

func pathPeer(name string) string {
	if array := tiedScalars[name]; array != "" {
		return array
	}
	return pathScalar(name)
}

func (m *machine) markHideValue(k string, on bool) {
	if !on {
		delete(m.hideValue, k)
		return
	}
	if m.hideValue == nil {
		m.hideValue = make(map[string]bool)
	}
	m.hideValue[k] = true
}

func (m *machine) markUnique(name string, enabled bool) {
	if !enabled {
		delete(m.unique, name)
		return
	}
	if m.unique == nil {
		m.unique = make(map[string]bool)
	}
	m.unique[name] = true
}

// Keep the assigned spelling for declarations, appends and removal of
// the case attribute. Exported values are rendered at assignment time.
func (m *machine) rawEnv(k string) (string, bool) {
	v, ok := os.LookupEnv(k)
	if raw, exists := m.rawExports[k]; exists && ok {
		return raw, true
	}
	return v, ok
}
func (m *machine) storeEnv(k, raw, v string) error {
	if err := os.Setenv(k, v); err != nil {
		return err
	}
	delete(m.rawExports, k)
	if raw != v {
		if m.rawExports == nil {
			m.rawExports = make(map[string]string)
		}
		m.rawExports[k] = raw
	}
	return nil
}
func (m *machine) displayScalar(k, v string) string {
	v = floatDisplay(m.types[k], v)
	if j := m.justifications[k]; j.Mode != 0 {
		v = j.format(v, byteLocale(wordEnv{machine: m, shell: m.vars}))
	}
	return m.caseScalar(k, v)
}
func (m *machine) caseScalar(k, v string) string {
	switch m.caseFlags[k] {
	case "l":
		return parameterCase(v, 'L', byteLocale(wordEnv{machine: m, shell: m.vars}))
	case "u":
		return parameterCase(v, 'U', byteLocale(wordEnv{machine: m, shell: m.vars}))
	}
	return v
}
func (m *machine) markCase(k, flag string) {
	if flag == "" {
		delete(m.caseFlags, k)
		return
	}
	if m.caseFlags == nil {
		m.caseFlags = make(map[string]string)
	}
	m.caseFlags[k] = flag
}

type declOptions struct {
	clearExport                                                                      bool
	floatMode, clearFloat                                                            byte
	precision                                                                        int
	justify                                                                          justification
	clearJustify                                                                     justifyMode
	tied                                                                             bool
	lower, upper, readonly, hideValue, hide                                          int
	base                                                                             int
	global, unique, clearUnique, export, indexed, associative, integer, clearInteger bool
}

// Recognize the first unknown option within a cluster. Known but
// unsupported combinations still go through attribute validation.
func invalidDeclOption(variant, flag string) error {
	if len(flag) < 2 || flag[0] != '-' && flag[0] != '+' {
		return nil
	}
	allowed := "afghiklmprtuxzAEFHLRTUZ"
	switch variant {
	case "private":
		allowed = "ahilprtuxAEFHLRUZ"
	case "local":
		allowed = "ahilprtuxAEFHLRTUZ"
	case "readonly":
		allowed = "afghilptuxAEFHLRTUZ"
	case "export":
		allowed = "afhilprtuEFHLRTUZ"
	case "integer":
		allowed = "ghilprtuxHLRZ"
	case "float":
		allowed = "ghlprtuxEFHLRZ"
	}
	for _, c := range flag[1:] {
		if !strings.ContainsRune(allowed, c) {
			return declarationOptionError{variant, "bad option: " + flag[:1] + string(c)}
		}
	}
	return nil
}

func declFlags(variant string, flags []string) (declOptions, error) {
	var opts declOptions
	if variant == "readonly" {
		opts.readonly = 1
	}
	for i := 0; i < len(flags); i++ {
		f := flags[i]
		if (widthFlag(f) || floatFlag(f)) && i+1 < len(flags) && startsWithDigit(flags[i+1]) {
			i++
			f += flags[i]
		}
		if len(f) > 1 && (f[0] == '-' || f[0] == '+') && strings.ContainsAny(f, "FE") {
			var err error
			f, err = opts.floatFlags(variant, f)
			if err != nil {
				return opts, err
			}
			if len(f) == 1 {
				continue
			}
		}
		if len(f) > 1 && (f[0] == '-' || f[0] == '+') && strings.ContainsAny(f, "LRZ") {
			var err error
			f, err = opts.parseJustify(variant, f)
			if err != nil {
				return opts, err
			}
			if len(f) == 1 {
				continue
			}
		}
		if integerBaseFlag(f) && i+1 < len(flags) && startsWithDigit(flags[i+1]) {
			i++
			f = f[:strings.IndexByte(f, 'i')+1] + flags[i]
		}
		if j := strings.IndexByte(f, 'i'); j > 0 && startsWithDigit(f[j+1:]) {
			if !decimalBaseArg(f[j+1:]) {
				return opts, declarationOptionError{variant, "bad base value: " + f[j+1:]}
			}
			base, err := strconv.Atoi(f[j+1:])
			if err != nil || base < 2 || base > 36 {
				return opts, declarationOptionError{variant, "invalid base (must be 2 to 36 inclusive): " + f[j+1:]}
			}
			opts.base = base
			f = f[:j+1]
		}
		if f == "+i" && variant != "export" {
			opts.clearInteger = true
			opts.integer = false
			continue
		}
		// +h keeps the special behavior of a localized parameter (e.g.
		// fpath remains tied to FPATH). This is already our default.
		if variant != "export" && strings.HasPrefix(f, "+") && strings.Contains(f, "h") {
			f = strings.ReplaceAll(f, "h", "")
			if f == "+" {
				continue
			}
		}
		if f == "+U" && variant != "export" {
			opts.unique = false
			opts.clearUnique = true
			continue
		}
		if len(f) > 1 && (f[0] == '-' || f[0] == '+') {
			on := 1
			if f[0] == '+' {
				on = -1
			}
			// export implies -x but rejects an explicit -x or +x. Leave
			// it for invalidDeclOption to diagnose in the original order.
			if variant != "export" && strings.Contains(f, "x") {
				opts.export, opts.clearExport = on > 0, on < 0
				f = f[:1] + strings.ReplaceAll(f[1:], "x", "")
			}
			if strings.Contains(f, "h") {
				opts.hide = on
			}
			if strings.Contains(f, "H") {
				opts.hideValue = on
			}
			if strings.Contains(f, "r") {
				opts.readonly = on
			}
			if strings.Contains(f, "l") {
				opts.lower = on
			}
			if strings.Contains(f, "u") {
				opts.upper = on
			}
			f = f[:1] + strings.NewReplacer("l", "", "u", "", "r", "", "H", "", "h", "").Replace(f[1:])
			if len(f) == 1 {
				continue
			}
		}
		if err := invalidDeclOption(variant, f); err != nil {
			return opts, err
		}
		if len(f) < 2 || f[0] != '-' || strings.Trim(f[1:], "aAxgUiT") != "" {
			return opts, errors.New("use " + variant + " [-aAgHilruUx] NAME[=value]")
		}
		opts.tied = opts.tied || strings.Contains(f, "T")
		opts.global = opts.global || strings.Contains(f, "g")
		opts.indexed = opts.indexed || strings.Contains(f, "a")
		opts.associative = opts.associative || strings.Contains(f, "A")
		opts.integer = opts.integer || strings.Contains(f, "i")
		if opts.integer && (opts.indexed || opts.associative || opts.unique || opts.clearUnique || strings.Contains(f, "U")) {
			return opts, errors.New("incompatible integer attributes")
		}
		if opts.indexed && opts.associative {
			return opts, errors.New("conflicting array types")
		}
		if strings.Contains(f, "U") {
			opts.unique = true
			opts.clearUnique = false
		}

	}
	if variant == "export" && !opts.tied && !opts.clearExport {
		opts.export = true
	}
	if opts.lower > 0 && opts.upper > 0 {
		opts.lower, opts.upper = 0, 0
	}
	if opts.integer && opts.upper > 0 {
		opts.upper = 0
	}
	if opts.tied {
		if opts.integer || opts.associative {
			return opts, declarationOptionError{variant, "incompatible tied attributes"}
		}
		opts.indexed = false
	}
	if opts.floatMode != 0 && (opts.integer || opts.indexed || opts.associative || opts.tied) {
		return opts, errors.New("incompatible float attributes")
	}
	return opts, nil
}

// Only the next visible binding is needed by functions in a subshell.
// No return frame, trap or executable state is passed to the child.
type privateOuter struct {
	Attributes                                                   parameterAttributes
	Value, Environment, Kind, Case                               string
	Array                                                        []string
	Assoc                                                        map[string]string
	Order                                                        assocOrder
	Set, Exported, Pending, Indexed, Readonly, Unique, HideValue bool
	Justify                                                      justification
}

func (m *machine) stagePrivate() map[string]privateOuter {
	f := m.privateOwner()
	if f == nil {
		return nil
	}
	out := map[string]privateOuter{}
	for name := range f.private {
		old := f.locals[name]
		st := old.state
		out[name] = privateOuter{old.attributes, st.value, st.environment, old.kind, old.caseFlag, st.array, st.assoc, st.order, st.set, st.exported, st.pending, st.indexed, old.readonly, old.unique, old.hideValue, old.justify}
	}
	return out
}

// Pass shell-only scalars to a native child shell.
func (m *machine) shellVarsEnv() []string {
	return m.stageVarsEnv(true)
}

func (m *machine) stageVarsEnv(increment bool) []string {
	return m.stageVarsWith(increment, nil)
}

func (m *machine) stageVarsWith(increment bool, staged map[string]declItem) []string {
	if increment && m.vars[subshellLevel] != "" {
		defer m.enterStage()()
	}
	// Child stages inherit the active local attributes. The saved outer
	// values and return frames belong to the parent process alone.
	locals := make(map[string]bool)
	for name := range m.inheritedLocals {
		locals[name] = true
	}
	for frame := m.frame; frame != nil; frame = frame.parent {
		for name, old := range frame.locals {
			if !old.peerOnly && (frame == m.frame || !frame.private[name]) {
				locals[name] = true
			}
		}
	}
	floats := make(map[string]string)
	var integers []string
	bases := map[string]int{}
	for k, t := range m.types {
		if isFloatKind(t) {
			floats[k] = t
		}
		if isIntegerKind(t) {
			if base := integerBase(t); base != 0 {
				bases[k] = base
			}
			integers = append(integers, k)
		}
	}
	sort.Strings(integers)
	if len(staged) == 0 && len(locals) == 0 && len(m.readonly) == 0 && len(m.justifications) == 0 && len(m.caseFlags) == 0 && len(m.rawExports) == 0 && len(floats) == 0 && len(integers) == 0 && len(m.hideValue) == 0 && len(m.unique) == 0 && len(m.assoc) == 0 && len(m.arrays) == 0 && len(m.vars) == 0 && len(m.pending) == 0 && m.functionOrder.Buckets == 0 && m.definitionFile == "" {
		return nil
	}
	var ties []parameterTie
	for name, t := range m.ties {
		if name == t.Scalar && m.ties[t.Array] == t {
			ties = append(ties, t)
		}
	}
	// Keep partially expanded lists private to the substitution.
	arrays, assoc, orders, vars := m.arrays, m.assoc, m.assocOrders, m.vars
	if len(staged) > 0 {
		arrays = make(map[string][]string)
		maps.Copy(arrays, m.arrays)
		assoc = make(map[string]map[string]string)
		maps.Copy(assoc, m.assoc)
		orders = make(map[string]assocOrder)
		maps.Copy(orders, m.assocOrders)
		vars = make(map[string]string)
		maps.Copy(vars, m.vars)
		for k, w := range staged {
			delete(arrays, k)
			delete(assoc, k)
			delete(orders, k)
			delete(vars, k)
			switch {
			case w.assoc != nil:
				assoc[k], orders[k] = w.assoc, w.order
			case w.indexed:
				arrays[k] = w.list
			default:
				vars[k] = w.value
			}
		}
	}
	start := m.secondsStart
	if _, ok := staged["SECONDS"]; ok {
		start = time.Now()
	}
	b, err := json.Marshal(struct {
		SecondsStart   time.Time
		Random         shellRandom
		Trace          shellTrace
		DefinitionFile string                       `json:"definitionFile,omitempty"`
		FunctionOrder  assocOrder                   `json:"functionOrder"`
		FunctionFiles  map[string]functionOrigin    `json:"functionFiles,omitempty"`
		Autoloads      map[string]childAutoload     `json:"autoloads,omitempty"`
		OptPosition    int                          `json:"optPosition,omitempty"`
		OptOffset      int                          `json:"optOffset,omitempty"`
		Private        map[string]privateOuter      `json:"private,omitempty"`
		Locals         []string                     `json:"locals,omitempty"`
		ContextLocals  map[string]bool              `json:"contextLocals,omitempty"`
		Ties           []parameterTie               `json:"ties,omitempty"`
		Readonly       []string                     `json:"readonly,omitempty"`
		Widths         map[string]justification     `json:"widths,omitempty"`
		Cases          map[string]string            `json:"cases,omitempty"`
		Raw            map[string]string            `json:"raw,omitempty"`
		Bases          map[string]int               `json:"bases,omitempty"`
		Floats         map[string]string            `json:"floats,omitempty"`
		Integers       []string                     `json:"integers,omitempty"`
		Assoc          map[string]map[string]string `json:"assoc,omitempty"`
		Orders         map[string]assocOrder        `json:"orders,omitempty"`
		CmdHash        commandHashes
		DetachedDirs   map[string]string   `json:"detachedDirs,omitempty"`
		Arrays         map[string][]string `json:"arrays,omitempty"`
		Vars           map[string]string   `json:"vars,omitempty"`
		Pending        []string            `json:"pending,omitempty"`
		HideValue      []string            `json:"hideValue,omitempty"`
		Unique         []string            `json:"unique,omitempty"`

		Attributes      map[string]parameterAttributes
		TTYDevice       string `json:"ttyDevice,omitempty"`
		HiddenFuncNest  int    `json:"hiddenFuncNest,omitempty"`
		SunKeyboardHack bool   `json:"sunKeyboardHack,omitempty"`
	}{start, m.random, m.trace, m.definitionFile, m.functionOrder, m.functionFiles, m.childAutoloads(), m.optPosition, m.optOffset, m.stagePrivate(), sortedKeys(locals), m.contextLocals, ties, sortedKeys(m.readonly), m.justifications, m.caseFlags, m.rawExports, bases, floats, integers, assoc, orders, m.cmdHash.snapshot(), m.detachedDirs, arrays, vars, sortedKeys(m.pending), sortedKeys(m.hideValue), sortedKeys(m.unique), m.attributes, m.ttyDevice, m.hiddenFuncNest, m.extra.sunKeyboardHack})
	if err != nil {
		return nil
	}
	return []string{shellVarsKey + "=" + string(b)}
}

func (m *machine) loadShellVars(child bool) {
	raw, ok := os.LookupEnv(shellVarsKey)
	if !ok {
		return
	}
	_ = os.Unsetenv(shellVarsKey)
	var in struct {
		SecondsStart           time.Time
		Random                 shellRandom
		TTYDevice              string
		Attributes             map[string]parameterAttributes
		HiddenFuncNest         int
		SunKeyboardHack        bool
		Trace                  shellTrace
		DefinitionFile         string
		FunctionOrder          assocOrder
		FunctionFiles          map[string]functionOrigin
		Autoloads              map[string]childAutoload
		OptPosition, OptOffset int
		Private                map[string]privateOuter
		Locals                 []string
		ContextLocals          map[string]bool
		Ties                   []parameterTie
		Readonly               []string
		Widths                 map[string]justification
		Cases, Raw             map[string]string
		Bases                  map[string]int `json:"bases,omitempty"`
		Floats                 map[string]string
		Integers               []string
		HideValue, Unique      []string
		Assoc                  map[string]map[string]string `json:"assoc,omitempty"`
		Orders                 map[string]assocOrder        `json:"orders,omitempty"`
		CmdHash                commandHashes
		DetachedDirs           map[string]string   `json:"detachedDirs,omitempty"`
		Arrays                 map[string][]string `json:"arrays,omitempty"`
		Vars                   map[string]string   `json:"vars"`
		Pending                []string            `json:"pending"`
	}
	if json.Unmarshal([]byte(raw), &in) != nil {
		return
	}
	if child {
		m.secondsStart = in.SecondsStart
		m.random = in.Random
		m.ttyDevice = in.TTYDevice
		m.attributes = in.Attributes
		m.hiddenFuncNest = in.HiddenFuncNest
		m.extra.sunKeyboardHack = in.SunKeyboardHack
		m.restoreAutoloads(in.Autoloads)
		m.functionOrder = in.FunctionOrder
		m.trace = in.Trace
		m.definitionFile, m.functionFiles = in.DefinitionFile, in.FunctionFiles
	}
	// Grouped options can straddle the native child boundary.
	if child && in.OptPosition > 0 && in.OptOffset >= 0 {
		m.optPosition, m.optOffset = in.OptPosition, in.OptOffset
	}
	if child && len(in.Locals) > 0 {
		m.inheritedLocals = make(map[string]bool)
		for _, name := range in.Locals {
			if namePattern.MatchString(name) && name != shellVarsKey {
				m.inheritedLocals[name] = true
				if p, ok := in.Private[name]; ok {
					if m.inheritedPrivate == nil {
						m.inheritedPrivate = &callFrame{locals: map[string]savedLocal{}, private: map[string]bool{}}
					}
					st := varState{value: p.Value, environment: p.Environment, set: p.Set, exported: p.Exported, pending: p.Pending, array: p.Array, indexed: p.Indexed, assoc: p.Assoc, order: p.Order}
					m.inheritedPrivate.private[name] = true
					m.inheritedPrivate.locals[name] = savedLocal{attributes: p.Attributes, state: st, kind: p.Kind, typed: p.Kind != "", caseFlag: p.Case, readonly: p.Readonly, unique: p.Unique, hideValue: p.HideValue, justify: p.Justify}
				}
			}
		}
	}
	for _, k := range []string{contextScalar, contextArray, subshellLevel, "ARGC", "PPID", "TTYIDLE"} {
		if flag, ok := in.ContextLocals[k]; ok {
			if m.contextLocals == nil {
				m.contextLocals = map[string]bool{}
			}
			m.contextLocals[k] = flag
		}
	}
	// Only internal children inherit command aliases. Ignore injected
	// RLSH_SHELL_VARS command tables on normal shell startup.
	if child && len(in.CmdHash.Removed) <= maxArraySize && len(in.CmdHash.Entries) <= maxArraySize && in.CmdHash.Explicit != nil && len(in.CmdHash.Explicit) <= maxArraySize {
		m.cmdHash = in.CmdHash
	}
	if len(in.DetachedDirs) <= maxArraySize {
		m.detachedDirs = in.DetachedDirs
	}
	for k, a := range in.Assoc {
		if _, exported := os.LookupEnv(k); !exported && namePattern.MatchString(k) && a != nil && len(a) <= maxArraySize {
			var order assocOrder
			if child {
				if o, ok := in.Orders[k]; ok && o.valid(a) {
					order = o
				}
			}
			_ = m.setOrderedAssoc(k, a, order)
		}
	}
	for k, list := range in.Arrays {
		if k == contextArray {
			// Restoring the stack through setArray would also overwrite
			// the environment snapshot taken by export.
			if len(list) > 0 && len(list) <= maxArraySize {
				m.setContext(list)
			}
			continue
		}
		if namePattern.MatchString(k) && len(list) <= maxArraySize {
			if _, exported := os.LookupEnv(k); !exported {
				// Module state arrives later in the child prelude. Restore each
				// side verbatim so an unset peer is not recreated by assignment.
				if child && watchName(k) {
					if m.arrays == nil {
						m.arrays = map[string][]string{}
					}
					m.arrays[k] = list
					continue
				}
				if scalar := pathScalar(k); scalar != "" {
					if v, ok := os.LookupEnv(scalar); ok && v != strings.Join(list, ":") {
						continue
					}
				}
				_ = m.setArray(k, list)
			}
		}
	}
	for k, v := range in.Vars {
		if k == subshellLevel {
			if n, err := strconv.ParseUint(v, 10, 32); err == nil {
				m.setShell(k, strconv.FormatUint(n, 10))
			}
			continue
		}
		if k != contextScalar && k != contextArray && namePattern.MatchString(k) {
			if _, exported := os.LookupEnv(k); !exported {
				m.setShell(k, v)
			}
		}
	}
	for k, j := range in.Widths {
		if namePattern.MatchString(k) && j.Width >= 0 && j.Width <= maxJustifyWidth {
			switch j.Mode {
			case 0, justifyLeft, justifyRight, justifyZeros, justifyLeft | justifyZeros:
				m.markJustify(k, j)
			}
		}
	}
	for k, flag := range in.Cases {
		if namePattern.MatchString(k) && (flag == "u" || flag == "l") {
			m.markCase(k, flag)
		}
	}
	for k, raw := range in.Raw {
		// An exported timer snapshot can differ from its numeric offset.
		timer := false
		if child && k == "SECONDS" && !in.SecondsStart.IsZero() {
			_, ierr := integerNumber(raw)
			_, ferr := strconv.ParseFloat(raw, 64)
			timer = ierr == nil || ferr == nil
		}
		// Shared scalars, like timers, can diverge from their exported
		// snapshot. Only internal stages inherit these live values.
		shared := child && (len(sharedScalarNames(k)) != 0 || k == "KEYBOARD_HACK")
		// A numeric prefix must match the inherited text.
		imported := child && importedInteger(k, raw, os.Getenv(k))
		if v, ok := os.LookupEnv(k); ok && namePattern.MatchString(k) && (timer || shared || imported || v == strings.ToLower(raw) || v == strings.ToUpper(raw) || v == byteCase(raw, 'L') || v == byteCase(raw, 'U')) {
			if m.rawExports == nil {
				m.rawExports = make(map[string]string)
			}
			m.rawExports[k] = raw
		}
	}
	for k, kind := range in.Floats {
		if v, ok := m.lookupVar(k); ok && namePattern.MatchString(k) && pathPeer(k) == "" && floatDigits(kind) > 0 && strings.ContainsAny(kind[len(floatPrefix):len(floatPrefix)+1], "EF") {
			if _, err := strconv.ParseFloat(v, 64); err == nil {
				if m.types == nil {
					m.types = make(map[string]string)
				}
				m.types[k] = kind
			}
		}
	}
	for _, k := range in.Integers {
		if v, ok := m.lookupVar(k); ok && namePattern.MatchString(k) && pathPeer(k) == "" {
			base := in.Bases[k]
			if base != 0 && (base < 2 || base > 36) {
				continue
			}
			if n, err := integerNumber(v); err == nil && formatInteger(n, base) == v {
				if m.types == nil {
					m.types = make(map[string]string)
				}
				m.types[k] = integerKind(base)
			}
		}
	}
	m.loadTies(in.Ties)
	for _, k := range in.Readonly {
		if namePattern.MatchString(k) {
			if st := m.varState(k); st.set || st.indexed || st.assoc != nil {
				m.markReadonly(k, true)
			}
		}
	}
	for _, k := range in.HideValue {
		if namePattern.MatchString(k) {
			m.markHideValue(k, true)
		}
	}
	for _, k := range in.Unique {
		if namePattern.MatchString(k) {
			m.markUnique(k, true)
		}
	}
	for _, k := range in.Pending {
		if namePattern.MatchString(k) {
			m.markPending(k)
		}
	}
}

func sortedKeys(set map[string]bool) []string {
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (m *machine) frameLocal(k string) (savedLocal, bool) {
	if m.frame == nil {
		return savedLocal{}, false
	}
	v, ok := m.frame.locals[k]
	return v, ok && !v.peerOnly
}

// zshQuote quotes a value for alias listings.
func zshQuote(v string) string {
	if v != "" && strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_./:,+-@%=") == "" {
		return v
	}
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}
