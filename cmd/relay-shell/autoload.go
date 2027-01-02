package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mvdan.cc/sh/v3/syntax"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

// These names may also be printed in a child shell's declaration prelude.
// Never admit arbitrary argument text or path components as program text.
// A leading dot is valid in a name, but neither "." nor ".." may
// become a lookup key. Keep flags and shell operators out of the prelude.
var functionName = regexp.MustCompile(`^(?:[A-Za-z0-9_@]|\.[A-Za-z0-9_])[A-Za-z0-9_.:@+%,-]*$`)

// Additional literal names, including non-ASCII letters, travel only as
// keys in the child function table. Never interpolate them in the prelude.
const literalNameChars = `\p{L}\p{M}\p{N}_.:@+%,!^~#=-`

// Quoted operators are data in a declaration. Autoload still uses
// the narrower filename grammar, independently of declaration quoting.
const quotedNameChars = "$\"`\\\\\\r" + doubleNameChars
const doubleNameChars = ` \t'\p{So};&|()<>*?\[\]{}` + literalNameChars

var copyFunctionName = regexp.MustCompile(`^[` + literalNameChars + `]+$`)
var literalFunctionName = regexp.MustCompile(`^[\r\n` + quotedNameChars + `]+$`)
var autoloadName = regexp.MustCompile(`^[ \t` + literalNameChars + `]+$`)

func validFunctionName(name string) bool {
	return name != "." && name != ".." && literalFunctionName.MatchString(name)
}

// A relative path is an fpath lookup key, including any leading ./.
// A final slash leaves an unresolved entry even for an absolute operand.
// These keys travel as data only, never as identifiers in child source.
var pathFunction = regexp.MustCompile(`^(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_][A-Za-z0-9_.-]*$|^/?(?:[A-Za-z0-9_.-]+/)+$`)

func validAutoloadKey(name string) bool {
	if pathFunction.MatchString(name) {
		return !strings.Contains("/"+name, "/../")
	}
	return name != "." && name != ".." && autoloadName.MatchString(name)
}

type autoloadSpec struct {
	unalias    bool
	mode       string // "k", "z" or follow KSH_AUTOLOAD at load time
	dir        string // absolute lookup directory, never part of a function name
	loading    bool   // first invocation through a lazy stub
	init       bool   // run lazy ksh setup in the first call frame
	eager      *bool  // +X copies share one pending call after setup
	copyFailed bool   // undefined placeholder after failed eager load or copy
}

func (s autoloadSpec) pendingCall() bool { return s.eager != nil && *s.eager }

// Child shells recreate parsed bodies from their prelude. Pass paths and
// first-call state separately, grouping copies of the same eager body.
type childAutoload struct {
	Dir, Mode           string
	Group               int
	Unalias, CopyFailed bool
}

func (m *machine) childAutoloads() map[string]childAutoload {
	var out map[string]childAutoload
	groups := map[*bool]int{}
	for name, spec := range m.lazy {
		var entry childAutoload
		if spec.pendingCall() && m.procedures[name] != nil {
			if groups[spec.eager] == 0 {
				groups[spec.eager] = len(groups) + 1
			}
			entry.Group, entry.Unalias = groups[spec.eager], spec.unalias
		} else if !functionName.MatchString(name) || m.procedures[name] == nil && (spec.copyFailed || spec.dir != "") {
			entry.Unalias, entry.Mode = spec.unalias, spec.mode
			entry.Dir, entry.CopyFailed = spec.dir, spec.copyFailed
		} else {
			continue
		}
		if out == nil {
			out = map[string]childAutoload{}
		}
		out[name] = entry
	}
	return out
}

func (m *machine) restoreAutoloads(in map[string]childAutoload) {
	if len(in) == 0 || len(in) > maxArraySize {
		return
	}
	groups := map[int]*bool{}
	if m.lazy == nil {
		m.lazy = map[string]autoloadSpec{}
	}
	for name, entry := range in {
		if !validAutoloadKey(name) || entry.Mode != "" && entry.Mode != "k" && entry.Mode != "z" {
			continue
		}
		if entry.Group > 0 {
			if groups[entry.Group] == nil {
				pending := true
				groups[entry.Group] = &pending
			}
			m.lazy[name] = autoloadSpec{mode: "k", unalias: entry.Unalias, eager: groups[entry.Group]}
		} else if entry.Dir == "" || (filepath.IsAbs(entry.Dir) && !strings.ContainsRune(entry.Dir, 0)) {
			m.lazy[name] = autoloadSpec{dir: entry.Dir, copyFailed: entry.CopyFailed, unalias: entry.Unalias, mode: entry.Mode}
		}
	}
}

// Keep a function with an opaque name across cd, file changes and
// subshells. Only a fixed placeholder is ever parsed as the declaration.
func (m *machine) childPathBodies(buf *bytes.Buffer) error {
	var bodies map[string][]byte
	for name, stmt := range m.procedures {
		if functionName.MatchString(name) {
			continue
		}
		var body bytes.Buffer
		if err := printChild(&body, stmt); err != nil {
			return err
		}
		if bodies == nil {
			bodies = map[string][]byte{}
		}
		bodies[name] = body.Bytes()
	}
	if len(bodies) > 0 {
		raw, err := json.Marshal(bodies)
		if err != nil {
			return err
		}
		buf.WriteString("@pathfunc:" + string(raw) + "\n")
	}
	return nil
}

func (m *machine) restorePathBodies(raw string) error {
	var bodies map[string][]byte
	if json.Unmarshal([]byte(raw), &bodies) != nil || len(bodies) > maxArraySize {
		return errors.New("invalid child function table")
	}
	for name, data := range bodies {
		// The literal ]] is a valid declaration, never an autoload path.
		if functionName.MatchString(name) || name != "]]" && !validFunctionName(name) && !validAutoloadKey(name) {
			return errors.New("invalid child function path")
		}
		body, err := m.functionFile("__body", "__body() "+string(data), false, &functionOrigin{})
		if err != nil {
			return err
		}
		if m.procedures == nil {
			m.procedures = map[string]*syntax.Stmt{}
		}
		m.procedures[name] = body
	}
	return nil
}

// An absolute operand pins the lookup directory. Only its validated
// basename can appear in the procedure table or a child declaration.
// Keep the original directory spelling for symlink/.. path resolution.
func autoloadOperand(arg string) (name, dir string) {
	if !filepath.IsAbs(arg) || strings.HasSuffix(arg, "/") {
		return arg, ""
	}
	prefix, name := filepath.Split(arg)
	if prefix != "/" {
		prefix = strings.TrimSuffix(prefix, "/")
	}
	return name, prefix
}

func (m *machine) autoload(argv []string) error {
	var eager, unalias, resolve, require, self bool
	var mode string
	for len(argv) > 0 && (strings.HasPrefix(argv[0], "-") || argv[0] == "+X") {
		flag := argv[0]
		argv = argv[1:]
		if flag == "--" {
			break
		}
		if flag == "+X" {
			eager = true
			continue
		}
		for _, f := range flag[1:] {
			switch f {
			case 'X':
				self = true
			case 'u':
			// Explicitly request an undefined function, the default here.
			case 'U':
				unalias = true
			case 'k', 'z':
				if mode != "" && mode != string(f) {
					return fmt.Errorf("autoload: invalid option(s)")
				}
				mode = string(f)
			case 'r', 'R':
				resolve = true
				require = require || f == 'R'
			default:
				return fmt.Errorf("autoload: unsupported flag %c", f)
			}
		}
	}
	if self {
		if len(argv) > 1 {
			return fmt.Errorf("autoload: -X: too many arguments")
		}
		if eager {
			return nil
		}
		if m.frame == nil || len(m.trace.Frames) == 0 || !validAutoloadKey(m.trace.Frames[len(m.trace.Frames)-1].Name) {
			m.interrupted = true
			return fmt.Errorf("autoload: bad autoload")
		}
		spec := autoloadSpec{unalias: unalias, mode: mode}
		if len(argv) == 1 {
			dir, err := filepath.Abs(argv[0])
			if err != nil {
				return err
			}
			spec.dir = dir
		}
		return m.reloadFunction(m.trace.Frames[len(m.trace.Frames)-1].Name, spec)
	}
	if len(argv) == 0 {
		m.listAutoloads(true, unalias, mode != "", false)
		return nil
	}
	for _, arg := range argv {
		name, _ := autoloadOperand(arg)
		if !validAutoloadKey(name) || strings.ContainsRune(arg, 0) {
			return fmt.Errorf("autoload: invalid function name %q", name)
		}
	}
	if m.lazy == nil {
		m.lazy = map[string]autoloadSpec{}
	}
	var first error
	for _, arg := range argv {
		name, dir := autoloadOperand(arg)
		if m.disabledFunctions[name] {
			m.removeFunction(name)
		}
		spec, registered := m.lazy[name]
		spec.unalias = spec.unalias || unalias
		if mode != "" {
			spec.mode = mode
		}
		if m.procedures[name] != nil {
			if eager {
				m.status = 1
			}
			if mode != "" || unalias {
				m.lazy[name] = spec
			}
			continue
		}
		if dir != "" && (!registered || resolve || spec.dir != "") {
			spec.dir = dir
		}
		if resolve && !eager && (spec.dir == "" || require) {
			dir, _, err := m.functionDir(name, spec.dir)
			if err == nil && spec.dir == "" {
				spec.dir, err = filepath.Abs(dir)
			}
			if err != nil && require {
				m.interrupted = true
				return err
			}
		}
		m.recordFunction(name)
		m.lazy[name] = spec
		if eager {
			if err := m.prepareFunction(name, true, false); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

// -X replaces the wrapper with an undefined function even when lookup
// fails. Invoke it with a private argv so the wrapper can resume after
// a shift or return. Never reinterpret arguments as shell source.
func (m *machine) reloadFunction(name string, spec autoloadSpec) error {
	if m.lazy == nil {
		m.lazy = map[string]autoloadSpec{}
	}
	delete(m.procedures, name)
	delete(m.functionFiles, name)
	m.lazy[name] = spec
	if err := m.loadFunction(name); err != nil {
		return err
	}
	defer m.pushContext("eval")()
	defer m.pushEvalTrace()()
	m.callFunction(m.procedures[name], append([]string{name}, m.args...), name, nil)
	return nil
}

// Parse the entire file before installing any definition. A file may
// contain a function body, or a single definition of the named function.
func (m *machine) functionFile(name, text string, ksh bool, origin *functionOrigin) (*syntax.Stmt, error) {
	var stmts []*syntax.Stmt
	lines := 0
	next := func() (string, error) {
		if text == "" {
			return "", io.EOF
		}
		lines++
		var line string
		line, text, _ = strings.Cut(text, "\n")
		return line, nil
	}
	for text != "" {
		base := lines
		first, _ := next()
		if line := strings.TrimLeft(first, " \t"); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		list, _, err := parseCommand(first, next)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, st := range list {
			origin.Lines = append(origin.Lines, base+int(st.Pos().Line()))
		}
		stmts = append(stmts, list...)
	}
	if !ksh && len(stmts) == 1 {
		s := stmts[0]
		if f, ok := s.Cmd.(*syntax.FuncDecl); ok && m.singleFunctionName(f.Name.Value) == name && !s.Background && len(s.Redirs) == 0 {
			m.recordLines(origin, f.Body, int(s.Pos().Line()))
			return f.Body, nil
		}
	}
	body := &syntax.Stmt{Cmd: &syntax.Block{Stmts: stmts}}
	m.recordNested(origin, body)
	return body, nil
}

func (m *machine) functionDir(name, dir string) (string, *zwcProgram, error) {
	dirs, ok := m.arrays["fpath"]
	if !ok {
		if v, set := m.lookupVar("FPATH"); set {
			dirs = strings.Split(v, ":")
		}
	}
	if dir != "" {
		dirs = []string{dir}
	}
	for _, dir := range dirs {
		if dir == "" {
			dir = "."
		}
		path := dir + "/" + name
		info, err := os.Stat(path)
		if err == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			if e := compiledEntry(dir, name, info); e != nil {
				return dir, e, nil
			}
			if err != nil {
				continue
			}
		}
		if err != nil {
			return "", nil, err
		}
		if info.Mode().IsRegular() {
			return dir, nil, nil
		}
	}
	return "", nil, fmt.Errorf("%s: function definition file not found", name)
}

// Zsh keeps the undefined entry after a failed +X or functions -c
// lookup, but calls become no-ops until the function is explicitly loaded.
func (m *machine) markFailedLoad(name string) {
	spec := m.lazy[name]
	spec.copyFailed = true
	m.lazy[name] = spec
}

func (m *machine) loadFunction(name string) error {
	if m.lazy[name].copyFailed {
		return nil
	}
	if err := m.prepareFunction(name, false, false); err != nil {
		if m.editing != nil && m.editing.completion != nil {
			m.editing.completion.loadFailed = true
		}
		return err
	}
	spec := m.lazy[name]
	spec.loading = true
	m.lazy[name] = spec
	return nil
}

func (m *machine) prepareFunction(name string, eager, copying bool) error {
	dir, compiled, err := m.functionDir(name, m.lazy[name].dir)
	if err != nil {
		if eager || copying {
			m.markFailedLoad(name)
		}
		return err
	}
	var data []byte
	if compiled == nil {
		data, err = os.ReadFile(dir + "/" + name)
	}
	if err != nil {
		return err
	}
	spec := m.lazy[name]
	ksh := spec.mode == "k" || spec.mode == "" && m.extra.kshAutoload
	if compiled != nil && compiled.mode != 0 {
		ksh = compiled.mode == 1
	}
	spec.init, spec.eager, spec.copyFailed = ksh && !eager, nil, false
	if ksh && eager {
		spec.eager = &eager
	}
	origin := functionOrigin{Autoload: true, IgnoreBraces: m.extra.ignoreBraces}
	var body *syntax.Stmt
	if compiled != nil {
		body, origin.Lines, err = compiled.body, compiled.lines, compiled.err
	} else {
		body, err = m.functionFile(name, string(data), ksh, &origin)
	}
	if err != nil {
		return err
	}
	if compiled == nil && !spec.unalias {
		if err := m.expandAliases([]*syntax.Stmt{body}); err != nil {
			return err
		}
	}
	if m.procedures == nil {
		m.procedures = map[string]*syntax.Stmt{}
	}
	// Resolve the directory once. Preserve any ./ prefix on the key.
	if !filepath.IsAbs(dir) {
		dir, err = filepath.Abs(dir)
		if err != nil {
			return err
		}
	}
	origin.File = dir + "/" + name
	m.setFunctionFile(name, origin)
	m.lazy[name] = spec
	m.procedures[name] = body
	return nil
}
