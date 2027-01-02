package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/genomewalker/rlsh/internal/housekeeping"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chzyer/readline"
	"golang.org/x/sys/unix"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The native evaluator owns process creation, terminal control and the journal.
// Only word expansion and parsing of ordinary command lists use shell libraries.
type machine struct {
	statementSource                  string // original bytes for source-positioned expansions
	hiddenFuncNest                   int
	attributes                       map[string]parameterAttributes
	secondsStart                     time.Time
	random                           shellRandom
	events                           eventHistory
	eventInteractive                 bool
	defaultPrompts                   map[string]bool
	hiddenKeyboardHack               bool
	replayingEvent                   bool
	explicitNofile                   bool
	pendingLimits                    map[int]syscall.Rlimit
	fileMask                         int
	inheritedPrivate                 *callFrame
	inheritedLocals                  map[string]bool // names local to an enclosing native stage
	contextLocals                    map[string]bool // local dynamic parameter -> export attribute
	replaced                         bool
	exitAfterError                   bool
	tryDepth                         int
	exitTrap                         *string
	errorTrap                        *errorTrap
	tstpTrap                         *string
	tstpSignals                      chan os.Signal
	inTSTP                           bool
	inErrorTrap, errorHandled        bool
	shellTrapRan                     bool
	deferredExit                     *int
	functionPipes                    []*processPipe
	stateHome                        string
	optPosition, optOffset           int
	lastSub                          [2]string
	sourceName                       string
	definitionFile                   string // file currently defining functions, independent of $0 and diagnostic frames
	functionFiles                    map[string]functionOrigin
	childLines                       map[*syntax.Stmt]int
	pendingLines                     []int
	childWrapper                     bool
	functionOrder                    assocOrder
	sourceBase, sourceLine           int
	commandEnd                       int
	finalSub                         *syntax.Subshell
	styles                           []styleRule
	aliasText                        map[string]string
	preparsed                        bool
	commandAliases                   aliasSnapshot
	lazyParams                       map[string]lazyParamState
	groupOrder                       []string
	scheduled                        []scheduledEvent
	watchState                       loginWatch
	loadedModules                    moduleState
	terminalDB                       *terminalData
	globalAliases, suffixAliases     map[string]string
	disabledAliases                  map[string]bool
	disabledSuffixes                 map[string]bool
	aliasOrder, suffixOrder          assocOrder
	commandText, stdinScript         bool
	commandRestore                   *strings.Replacer
	lazy                             map[string]autoloadSpec
	suppressAliases                  bool
	extra                            optionState
	trace                            shellTrace
	bufferStack                      [][]byte
	cmdHash                          commandHashes
	detachedDirs                     map[string]string
	assoc                            map[string]map[string]string
	assocOrders                      map[string]assocOrder
	descriptors                      [descriptorLimit]*os.File
	stdoutFailed                     bool
	streamCopies                     []<-chan error
	ttyDevice                        string
	shellPID, parentPID, lastBG      int
	background                       scriptJobs
	allowUnmatched, nullGlob, noGlob bool
	arrays                           map[string][]string
	source                           *sourceFrame
	textDepth                        int
	procedures                       map[string]*syntax.Stmt
	frame                            *callFrame
	aliases                          map[string][]string
	functions                        map[string]function
	types                            map[string]string
	vars                             map[string]string
	pending                          map[string]bool
	ties                             map[string]parameterTie
	unique, hideValue                map[string]bool
	readonly                         map[string]bool
	justifications                   map[string]justification
	caseFlags, rawExports            map[string]string
	exe, goal, draft, runRef         string
	status                           int
	interrupted                      bool
	textFailure                      textFailureKind
	signals                          <-chan os.Signal
	loopDepth, testDepth             int
	errexit, nounset                 bool
	jump                             loopJump
	zero                             string
	args                             []string
	done, tty, pipefail              bool
	freezeTTY                        bool
	widgets                          widgetChanges
	compctls                         *compctlTable
	editing                          *lineEdit
	idleWidget                       func([]string) error
	editor                           *widgetBridge
	keys                             *keyMaps
	disabledBuiltins                 map[string]bool
	disabledFunctions                map[string]bool
	disabledReserved                 map[string]bool
	fixedGrammar                     bool
	grammar                          parseGrammar
	jobs                             map[int]*job
	next                             int
	pipe                             []string // nil implies a single status equal to $?, empty means no pipeline yet
}

// platformScalars follows the platform names used by the system shell.
// CPUTYPE describes the current CPU, while MACHTYPE is a configure-time
// value. Apple's universal Zsh retains its x86_64 build target on arm64.
func platformScalars() map[string]string {
	cpu := runtime.GOARCH
	var u unix.Utsname
	if unix.Uname(&u) == nil {
		cpu = unix.ByteSliceToString(u.Machine[:])
	}
	machine, vendor, system := cpu, "unknown", runtime.GOOS
	switch runtime.GOOS {
	case "darwin":
		machine, vendor = "x86_64", "apple"
		if major, _, ok := strings.Cut(unix.ByteSliceToString(u.Release[:]), "."); ok {
			system += major + ".0"
		}
	case "linux":
		system = "linux-gnu"
		if cpu == "x86_64" || cpu == "i686" || cpu == "i386" {
			vendor = "pc"
		}
	}
	return map[string]string{"CPUTYPE": cpu, "MACHTYPE": machine, "OSTYPE": system, "VENDOR": vendor}
}

type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit %d", e) }

func (m *machine) runPrintStage(args []string) error {
	var context *promptContext
	if args[0] == binaryPrintStage {
		if err := decodePrintArgs(args); err != nil {
			return err
		}
	}
	if args[0] == promptStage {
		if len(args) < 3 || json.Unmarshal([]byte(args[2]), &context) != nil {
			return exitStatus(2)
		}
		args = append(args[:2], args[3:]...)
	}
	if context != nil {
		m.sourceName, m.sourceLine = context.Source, context.Line
		if context.Unnamed {
			m.stdinScript, m.sourceName = true, ""
		}
		for _, pair := range context.Operands {
			k, v, _ := strings.Cut(pair, "=")
			m.setShell(k, v)
		}
	}
	status := m.runPrint(args[1:], context)
	if m.stdoutFailed && os.Stdout == nil {
		m.reportCommandError("", errors.New("write error: bad file descriptor"))
	}
	if status != 0 {
		return exitStatus(status)
	}
	return nil
}

func native(home string, args []string) error {
	m := &machine{fileMask: inheritedUmask(), stateHome: home, zero: "rlsh", args: []string{}, jobs: make(map[int]*job)}
	in, out, errOut := os.Stdin, os.Stdout, os.Stderr
	defer func() { os.Stdin, os.Stdout, os.Stderr = in, out, errOut }()
	m.inheritDescriptors()
	defer m.closeDescriptors()
	defer func() {
		if m.tstpSignals != nil {
			signal.Stop(m.tstpSignals)
		}
	}()
	if isPrintStage(args) {
		return m.runPrintStage(args)
	}
	// Launchers can change directory without updating the inherited PWD.
	// The expander uses PWD as its base for relative glob patterns.
	dir, e := os.Getwd()
	if e != nil {
		return e
	}
	if e := os.Setenv("PWD", dir); e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	exe, e = filepath.EvalSymlinks(exe)
	if e != nil {
		return e
	}
	m.exe = exe
	// The exported value is a snapshot, independent of the live stack.
	if err := os.Unsetenv(contextArray); err != nil {
		return err
	}
	child := len(args) > 0 && args[0] == "--child"
	if !child && contextExported(contextScalar) {
		if err := os.Setenv(contextScalar, ""); err != nil {
			return err
		}
	}
	m.loadShellVars(child)
	if !child {
		// Inherited _ describes the invoking executable, not an argument.
		if err := os.Unsetenv("_"); err != nil {
			return err
		}
		m.setShell("_", "")
		m.ttyDevice = initialTTY()
		if err := m.storeScalar("TTY", m.ttyDevice); err != nil {
			return err
		}
	}
	idle := m.ttyIdle()
	if !child && contextExported("TTYIDLE") {
		if err := os.Setenv("TTYIDLE", idle); err != nil {
			return err
		}
	}
	m.setShell("TTYIDLE", idle)
	// SHLVL remains a decimal integer even while unset or local.
	if m.types == nil {
		m.types = make(map[string]string)
	}
	if !child {
		m.types["SECONDS"] = integerKind(10)
		// Import a numeric prefix only. Never evaluate inherited text.
		if err := m.storeScalar("SECONDS", strconv.Itoa(inheritedInteger(os.Getenv("SECONDS")))); err != nil {
			return err
		}
	}
	m.types["SHLVL"] = integerKind(10)
	m.types["OPTIND"] = integerKind(10)
	m.types["RANDOM"] = integerKind(10)
	if !child {
		seed := int(time.Now().UnixNano()) ^ os.Getpid()
		if raw, ok := os.LookupEnv("RANDOM"); ok {
			seed = inheritedInteger(raw)
		}
		if err := m.storeScalar("RANDOM", strconv.Itoa(seed)); err != nil {
			return err
		}
	}
	var sizes map[string]int
	if !child {
		sizes = terminalDimensions()
	}
	for _, name := range []string{"FUNCNEST", "COLUMNS", "LINES"} {
		if child && (m.attributes[name].Plain || isIntegerKind(m.types[name])) {
			continue
		}
		m.types[name] = integerKind(10)
		if child {
			continue
		}
		if raw, ok := os.LookupEnv(name); ok {
			n := inheritedInteger(raw)
			if sizes[name] > 0 {
				n = sizes[name]
			}
			if err := os.Setenv(name, strconv.Itoa(n)); err != nil {
				return err
			}
		} else if name == "FUNCNEST" {
			m.setShell(name, strconv.Itoa(defaultFuncNest))
		} else {
			m.setShell(name, strconv.Itoa(sizes[name]))
		}
	}
	for k, v := range map[string]string{"HISTSIZE": "30", "SAVEHIST": "0"} {
		m.types[k] = integerKind(10)
		if _, ok := m.lookupVar(k); !ok && !child {
			m.setShell(k, v)
		}
	}
	// Native children inherit the parent's shell variables, including
	// deliberately unset redirection defaults.
	if !child {
		for _, name := range identityNames {
			if err := os.Unsetenv(name); err != nil {
				return err
			}
		}
		// Only a fresh shell supplies an absent HOME. A subshell
		// must preserve an explicit unset, even with a state directory.
		if _, present := os.LookupEnv("HOME"); !present {
			if err := os.Setenv("HOME", home); err != nil {
				return err
			}
		}
		// Zsh starts its option cursor at one regardless of an inherited
		// OPTIND. OPTARG, in contrast, may come from the environment.
		if err := m.unsetVar("OPTIND"); err != nil {
			return err
		}
		m.setShell("OPTIND", "1")
		if _, ok := m.lookupVar("OPTARG"); !ok {
			m.setShell("OPTARG", "")
		}
		// Only a new shell increments SHLVL. Native child processes
		// implement subshells, which retain the parent's level.
		level := inheritedInteger(os.Getenv("SHLVL"))
		if err := os.Setenv("SHLVL", strconv.Itoa(level+1)); err != nil {
			return err
		}
		// A fresh Zsh initializes both directory parameters from cwd.
		// Subshells retain the parent's previous directory.
		if err := os.Setenv("OLDPWD", dir); err != nil {
			return err
		}
		// USERNAME follows the real UID. LOGNAME, in contrast, keeps
		// an inherited value, including an explicit empty string.
		if err := os.Unsetenv("USERNAME"); err != nil {
			return err
		}
		name := processUsername()
		m.setShell("USERNAME", name)
		if _, ok := os.LookupEnv("LOGNAME"); !ok && name != "" {
			if err := os.Setenv("LOGNAME", name); err != nil {
				return err
			}
		}
		// Replace inherited platform values, retaining their export flags.
		for name, value := range platformScalars() {
			if err := m.setVar(name, value); err != nil {
				return err
			}
		}
		// The system Zsh 5.9 on macOS resets MODULE_PATH even if it
		// was exported by the caller. This is parameter compatibility
		// only. Native mode never loads binaries from this path.
		if runtime.GOOS == "darwin" {
			// An absent PATH gets a shell-only default. An inherited
			// empty PATH and an explicit unset in a child stay intact.
			if _, ok := m.lookupVar("PATH"); !ok {
				m.setShell("PATH", "/bin:/usr/bin:/usr/ucb:/usr/local/bin")
			}
			if _, ok := m.lookupVar("FPATH"); !ok {
				if err := m.setArray("fpath", []string{"/usr/local/share/zsh/site-functions", "/usr/share/zsh/site-functions", "/usr/share/zsh/5.9/functions"}); err != nil {
					return err
				}
			}
			if err := m.unsetVar("MODULE_PATH"); err != nil {
				return err
			}
			if err := m.setArray("module_path", []string{"/usr/lib/zsh/5.9"}); err != nil {
				return err
			}
		}
		// This is an ordinary, mutable snapshot. Changes must not affect
		// kill -l or signal dispatch.
		names := append([]string{"EXIT"}, signalNames()...)
		if err := m.setArray("signals", append(names, "ZERR", "DEBUG")); err != nil {
			return err
		}
		// Empty defaults have zero entries. An inherited empty scalar
		// represents one empty entry instead.
		for _, name := range []string{"CDPATH", "FIGNORE", "MAILPATH", "MANPATH", "PSVAR"} {
			if _, ok := m.lookupVar(name); !ok {
				if err := m.setArray(pathPeer(name), []string{}); err != nil {
					return err
				}
			}
		}
		host, _ := os.Hostname()
		for name, value := range map[string]string{
			"WORDCHARS": defaultWordChars, "SPROMPT": "zsh: correct '%R' to '%r' [nyae]? ",
			"NULLCMD": "cat", "READNULLCMD": "more", "HOST": host,
			"TMPPREFIX": "/tmp/zsh", "TIMEFMT": "%J  %U user %S system %P cpu %*E total",
		} {
			if _, ok := m.lookupVar(name); !ok {
				m.setShell(name, value)
			}
		}
		// These are ordinary integers. An explicit unset also removes
		// the type. Preserve the inherited environment until a write.
		for name, value := range startupIntegers {
			m.types[name] = integerKind(0)
			if inherited, ok := os.LookupEnv(name); ok {
				if err := m.storeEnv(name, strconv.Itoa(inheritedInteger(inherited)), inherited); err != nil {
					return err
				}
			} else {
				m.setShell(name, value)
			}
		}
	}
	if !child && m.assoc["nameddirs"] == nil {
		if m.assoc == nil {
			m.assoc = make(map[string]map[string]string)
		}
		m.assoc["nameddirs"] = map[string]string{}
	}
	if _, ok := m.arrays["dirstack"]; !ok {
		if m.arrays == nil {
			m.arrays = make(map[string][]string)
		}
		m.arrays["dirstack"] = []string{}
	}
	if !child || len(m.arrays[contextArray]) == 0 {
		m.setContext([]string{"toplevel"})
	}
	m.markReadonly(contextArray, true)
	m.markReadonly(contextScalar, true)
	if !child || m.vars[subshellLevel] == "" {
		m.setShell(subshellLevel, "0")
		if contextExported(subshellLevel) {
			if err := os.Setenv(subshellLevel, "0"); err != nil {
				return err
			}
		}
	}
	m.markReadonly(subshellLevel, true)
	var stageBuiltin []string
	stageLine := -1
	var stageLines []int
	m.shellPID = os.Getpid()
	m.parentPID = os.Getppid()
	if len(args) >= 6 && args[0] == "--child" && args[4] == "-c" {
		pid, err := strconv.Atoi(args[1])
		if err != nil || pid <= 0 {
			return errors.New("invalid parent pid")
		}
		status, err := strconv.Atoi(args[2])
		if err != nil {
			return err
		}
		m.shellPID = pid
		if header, ok := strings.CutPrefix(args[3], "@historyfd:"); ok {
			args[3], err = m.readChildHistory(header)
			if err != nil {
				return err
			}
		}
		// PPID, like $$, refers to the original shell across internal stages.
		if header, ok := strings.CutPrefix(args[3], "@ppid:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			parent, err := strconv.Atoi(raw)
			if !found || err != nil || parent < 0 {
				return errors.New("invalid shell parent pid")
			}
			m.parentPID = parent
			args[3] = prelude
		}
		m.preparsed = true
		// The first n arguments after $0 are the already-expanded builtin
		// words. Leave the caller's positional parameters for eval/source.
		if header, ok := strings.CutPrefix(args[3], "@builtin:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			n, err := strconv.Atoi(raw)
			if !found || err != nil || n <= 0 || n > len(args)-7 {
				return errors.New("invalid child builtin")
			}
			stageBuiltin = args[7 : 7+n : 7+n]
			args = append(args[:7:7], args[7+n:]...)
			args[3] = prelude
		}
		if header, ok := strings.CutPrefix(args[3], "@line:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			number, positions, mapped := strings.Cut(raw, ":")
			line, err := strconv.Atoi(number)
			if !found || err != nil || line < 0 || mapped && json.Unmarshal([]byte(positions), &stageLines) != nil {
				return errors.New("invalid pipeline line")
			}
			stageLine = line
			args[3] = prelude
		}
		if header, ok := strings.CutPrefix(args[3], "@job:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			if !found || json.Unmarshal([]byte(raw), &m.background.subshell) != nil || m.background.subshell == nil {
				return errors.New("invalid subshell job")
			}
			args[3] = prelude
		}
		if prelude, ok := strings.CutPrefix(args[3], "@literal-braces\n"); ok {
			m.grammar.ignoreBraces = true
			args[3] = prelude
		}
		if len(args) >= 7 && args[4] == "-c" && strings.HasPrefix(args[3], "@aliases:") {
			raw, prelude, ok := strings.Cut(args[3][9:], "\n")
			if !ok || m.loadAliases(raw) != nil {
				return errors.New("invalid child aliases")
			}
			args[3] = prelude
		}
		if header, ok := strings.CutPrefix(args[3], "@styles:"); ok {
			raw, prelude, ok := strings.Cut(header, "\n")
			if !ok || m.loadStyles(raw) != nil {
				return errors.New("invalid child styles")
			}
			args[3] = prelude
		}
		if header, ok := strings.CutPrefix(args[3], "@buffers:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			if !found || json.Unmarshal([]byte(raw), &m.bufferStack) != nil {
				return errors.New("invalid child buffer stack")
			}
			args[3] = prelude
		}
		if header, ok := strings.CutPrefix(args[3], "@sub:"); ok {
			raw, prelude, ok := strings.Cut(header, "\n")
			if !ok || json.Unmarshal([]byte(raw), &m.lastSub) != nil || m.lastSub[0] == "" {
				return errors.New("invalid child substitution")
			}
			args[3] = prelude
		}
		if header, ok := strings.CutPrefix(args[3], "@pathfunc:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			if !found {
				return errors.New("invalid child function header")
			}
			if err := m.restorePathBodies(raw); err != nil {
				return err
			}
			args[3] = prelude
		}
		var disabled []string
		if header, ok := strings.CutPrefix(args[3], "@disabled:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			if !found || json.Unmarshal([]byte(raw), &disabled) != nil {
				return errors.New("invalid disabled builtins")
			}
			args[3] = prelude
		}
		var childSource string
		var childStdin bool
		if header, ok := strings.CutPrefix(args[3], "@source-name:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			if !found || json.Unmarshal([]byte(raw), &childSource) != nil {
				return errors.New("invalid child source name")
			}
			childStdin = childSource == ""
			args[3] = prelude
		}
		var disabledPatterns patternMask
		if header, ok := strings.CutPrefix(args[3], "@disabled-patterns:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			if !found || json.Unmarshal([]byte(raw), &disabledPatterns) != nil || disabledPatterns >= 1<<len(patternOperators) {
				return errors.New("invalid child patterns")
			}
			args[3] = prelude
		}
		var disabledReserved []string
		if header, ok := strings.CutPrefix(args[3], "@disabled-reserved:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			if !found || json.Unmarshal([]byte(raw), &disabledReserved) != nil {
				return errors.New("invalid disabled reserved words")
			}
			args[3] = prelude
		}
		var disabledFunctions []string
		if header, ok := strings.CutPrefix(args[3], "@disabled-functions:"); ok {
			raw, prelude, found := strings.Cut(header, "\n")
			if !found || json.Unmarshal([]byte(raw), &disabledFunctions) != nil {
				return errors.New("invalid disabled functions")
			}
			args[3] = prelude
		}
		// Replaying declarations recreates bodies, not their source locations.
		files, order := m.functionFiles, m.functionOrder
		m.functionOrder = assocOrder{}
		m.functionFiles = nil
		// Generated option setup and function declarations are invisible to $_.
		incoming, _ := m.lookupVar("_")
		if err := m.program(args[3], false); err != nil {
			return err
		}
		m.rememberArgument(incoming)
		m.sourceName, m.stdinScript = childSource, childStdin
		m.extra.disabledPatterns = disabledPatterns
		// Child setup uses builtins such as setopt even when disabled by the caller.
		if len(disabled) > 0 {
			m.disabledBuiltins = map[string]bool{}
			for _, name := range disabled {
				if !listed(nativeBuiltins, name) {
					return errors.New("invalid disabled builtin")
				}
				m.disabledBuiltins[name] = true
			}
		}
		for _, name := range disabledReserved {
			if !listed(reservedWords, name) {
				return errors.New("invalid disabled reserved word")
			}
			setDisabled(&m.disabledReserved, name, true)
		}
		// Definitions enable their names. Apply the mask only after replay.
		for _, name := range disabledFunctions {
			if m.hasFunction(name) {
				setDisabled(&m.disabledFunctions, name, true)
			}
		}
		m.functionFiles = files
		for name, origin := range files {
			m.restoreNested(m.procedures[name], origin.Nested)
		}
		// The prelude may replay declarations in a different order. Accept
		// inherited ordering only if it describes the actual child table.
		if order.Buckets != 0 {
			names := map[string]string{}
			for _, name := range m.allFunctionNames() {
				names[name] = ""
			}
			if order.validFor(names, functionBuckets) {
				m.functionOrder = order
			}
		}
		m.status, m.pipe = status, nil
		if job := m.background.subshell; job != nil {
			m.pipe = job.Pipeline
		}
		args = args[4:]
	} else {
		m.pipe = []string{}
		// Children inherit the caller's actual aliases, including an
		// empty set after unalias -a. Seed only a new shell.
		m.defineAlias("run-help", "man", false, false)
		m.defineAlias("which-command", "whence", false, false)
	}
	args, e = m.invocation(args)
	if e != nil {
		return e
	}
	if !child && len(args) > 0 {
		// After -c only recognize informational exits. Shifting past
		// other flags could turn caller-supplied $0 data into code.
		if showInfo(args[0]) || (args[0] == "-c" || args[0] == "-lc") && len(args) > 1 && showInfo(args[1]) {
			return nil
		}
	}
	if len(args) > 0 && args[0] == "-lc" {
		m.extra.login = true
		args = append([]string{"--profile", "-c"}, args[1:]...)
	}
	if !child {
		// ZSH_ARGZERO starts as the invocation name and is then an ordinary
		// scalar. Internal children inherit changes, including an explicit unset.
		initial := m.zero
		invocation := args
		if len(invocation) > 0 && invocation[0] == "--profile" {
			invocation = invocation[1:]
		}
		if err := m.initEditorScalars(len(invocation) == 0 && readline.IsTerminal(int(os.Stdin.Fd()))); err != nil {
			return err
		}
		// Keep the original argument before parsing or quote protection.
		// Like ZSH_ARGZERO this is an ordinary scalar. Child stages
		// inherit the caller's value, including any explicit unset.
		if len(invocation) > 1 && invocation[0] == "-c" {
			if err := m.setVar("ZSH_EXECUTION_STRING", invocation[1]); err != nil {
				return err
			}
		}
		if len(invocation) > 2 && invocation[0] == "-c" {
			initial = invocation[2]
		} else if len(invocation) > 1 && invocation[0] == "run" {
			initial = invocation[1]
		}
		m.trace.Root = initial
		if err := m.setVar("ZSH_ARGZERO", initial); err != nil {
			return err
		}
	}
	if len(args) > 0 && args[0] == "--profile" {
		if len(args) < 3 || (args[1] != "-c" && args[1] != "run") {
			return errors.New("use --profile -c PROGRAM or --profile run FILE")
		}
		if err := m.profile(); err != nil {
			return err
		}
		args = args[1:]
	}
	switch {
	case len(args) >= 2 && args[0] == "-c":
		if !m.preparsed {
			m.setContext([]string{"cmdarg"})
		}
		m.commandText = true
		m.fixedGrammar = true
		if !m.preparsed {
			m.grammar = m.currentGrammar()
		}
		m.commandAliases = m.snapshotAliases()
		if len(args) > 2 {
			m.zero, m.args = args[2], args[3:]
		}
		if stageBuiltin != nil {
			m.sourceLine = 1
			if stageLine >= 0 {
				m.sourceLine = stageLine
			}
			if err := m.builtin(stageBuiltin, m.pipe); err != nil {
				m.failCommand(stageBuiltin[0], err)
			}
			break
		}
		text, restore, err := protectCommandText(args[1])
		if err != nil {
			return err
		}
		m.commandRestore = restore
		command, err := prepareCommandString(text, m.grammar)
		if err != nil {
			return m.commandParseError(command, err)
		}
		m.commandEnd = 1 + strings.Count(strings.TrimRight(command, " \t\r\n"), "\n")
		if job := m.background.subshell; job != nil {
			m.errorTrap = job.ErrorTrap
			m.sourceBase = job.LineOffset
			m.pendingLines = job.Lines
			// subshellCommand wraps the user's statements in one synthetic block.
			m.childWrapper = true
			m.commandEnd += job.LineOffset
		}
		if stageLine >= 0 {
			// A stage is one parsed statement, possibly a compound command.
			m.pendingLines = stageLines
			m.sourceBase = stageLine - 1
			m.commandEnd += stageLine - 1
		}
		if err := m.program(command, false); err != nil {
			if errors.Is(err, errBareBackground) {
				m.sourceLine = m.sourceBase + 1
				m.reportCommandError("", errBareBackground)
				return exitStatus(1)
			}
			return m.commandParseError(command, err)
		}
	case len(args) >= 2 && args[0] == "run":
		b, err := os.ReadFile(args[1])
		if err != nil {
			return err
		}
		m.zero, m.args = args[1], args[2:]
		m.sourceName = args[1]
		m.definitionFile = args[1]
		if err := m.program(string(b), false); err != nil {
			return m.scriptParseError(err, string(b), false)
		}
	case len(args) == 0 && readline.IsTerminal(int(os.Stdin.Fd())):
		if err := m.interactive(stateDir(home)); err != nil {
			return err
		}
	case len(args) == 0 || args[0] == "-s":
		m.stdinScript = true
		newline := false
		if err := m.runLines(func() (string, error) {
			return stdinCommandLine(os.Stdin, &newline)
		}, false, &newline, true); err != nil {
			return m.scriptParseError(err, "", newline)
		}
	default:
		return errors.New("use rlsh native, rlsh -c 'program' or rlsh run FILE")
	}
	// Internal pipeline, substitution and subshell helpers share the
	// parent's definitions but must not run its exit callbacks.
	// A builtin in an isolated stage returns directly to the pipeline.
	// Only explicit shell termination fires its newly installed EXIT trap.
	if stageBuiltin == nil || m.done {
		m.finishExitTrap()
	}
	if !m.replaced && !m.preparsed && (m.done || !m.interrupted) {
		m.done, m.interrupted = false, false
		m.runHooks("zshexit")
	}
	if m.status != 0 {
		return exitStatus(m.status)
	}
	return nil
}

func trailingQuery(s string) string {
	rest := strings.TrimLeft(s, " \t")
	if !strings.HasPrefix(rest, ",") || (len(rest) > 1 && rest[1] != ' ' && rest[1] != '\t') {
		return ""
	}
	return rest
}

// Commands and the parser share stdin. Reading past LF can steal data
// from a command and later execute it as source. Keep CR significant for
// here-document delimiters and preserve the scanner's physical line limit.
func stdinCommandLine(in io.Reader, newline *bool) (string, error) {
	limited := &io.LimitedReader{R: in, N: 1 << 20}
	line, status, err := readRecord(limited, readOptions{raw: true, delimiter: "\n"})
	if err != nil {
		return "", err
	}
	if status != 0 {
		if limited.N == 0 {
			return "", bufio.ErrTooLong
		}
		if line == "" {
			return "", io.EOF
		}
	}
	*newline = status == 0
	return line, nil
}

// The lexer in mvdan v3.12 reserves U+0080 for EOF and U+0081 for
// escaped newlines. A literal can truncate a here-document or disappear
// from a command name. Hide these two runes behind unused two-byte
// controls so offsets, word boundaries and delimiter equality survive.
// Keep the mapping local to one parse, including nested eval and aliases.
type lexerControls struct{ ascii, c1 [32]bool }

func (used *lexerControls) observe(s string) {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 32 {
			used.ascii[c] = true
		} else if c == 0xc2 && i+1 < len(s) && s[i+1] >= 0x80 && s[i+1] < 0xa0 {
			used.c1[s[i+1]-0x80] = true
		}
	}
}

func (used lexerControls) mapping() (encode, decode *strings.Replacer, markers string, err error) {
	var mask, unmask []string
	var cr string
	if used.ascii['\r'] {
		for c := byte(1); c < ' '; c++ {
			if (c < '\t' || c > '\r') && !used.ascii[c] {
				cr = string(c)
				break
			}
		}
		if cr == "" {
			return nil, nil, "", errors.New("cannot preserve carriage returns in command string")
		}
	}
	if cr != "" {
		markers = cr
		mask = append(mask, "\r", cr)
		unmask = append(unmask, cr, "\r")
	}
	marker := 2
	for i, present := range used.c1[:2] {
		if !present {
			continue
		}
		for marker < len(used.c1) && (used.c1[marker] || marker == 5) { // U+0085 is whitespace
			marker++
		}
		if marker == len(used.c1) {
			return nil, nil, "", errors.New("cannot preserve lexer controls in command")
		}
		from, to := string(rune(i+0x80)), string(rune(marker+0x80))
		mask = append(mask, from, to)
		unmask = append(unmask, to, from)
		markers += to
		marker++
	}
	if len(mask) == 0 {
		return nil, nil, "", nil
	}
	return strings.NewReplacer(mask...), strings.NewReplacer(unmask...), markers, nil
}

type inputMode uint8

const (
	// Profiles, interactive input and parser probes must fail closed.
	requireDelimiter inputMode = iota
	scriptInput
	stdinInput
	evalString
	commandString
)

func parseSource(first string, next func() (string, error), grammar parseGrammar, mode inputMode, queries bool, newline *bool) ([]*syntax.Stmt, string, string, error) {
	var used lexerControls
	used.observe(first)
	var lines []string
	var doc streamHeredoc
	var stop string
	var tabs, failed bool
	if mode == stdinInput {
		stop, tabs = simpleDocStop(first)
	}
	if mode != commandString {
		doc.observe(first)
	}
	for {
		encode, decode, markers, err := used.mapping()
		if err != nil {
			return nil, "", "", err
		}
		line := first
		if encode != nil {
			line = encode.Replace(first)
		}
		at, retry, probe := 0, false, false
		var readErr error
		read := next
		if next != nil {
			read = func() (string, error) {
				if retry {
					return "", io.EOF
				}
				if at == len(lines) {
					if failed {
						return "", io.EOF
					}
					if doc.candidate {
						probe = true
						return "", io.EOF
					}
					s, err := next()
					if err != nil {
						readErr = err
						return "", err
					}
					lines = append(lines, s)
					if stop != "" {
						value := s
						if tabs {
							value = strings.TrimLeft(value, "\t")
						}
						if value == stop {
							failed = failedDocument(first, stop, tabs, lines, grammar)
							stop = ""
						}
					}
					if mode != commandString {
						doc.observe(s)
					}
					before := used
					used.observe(s)
					// A continuation may introduce a reserved rune or
					// contain a marker. Replay only the lines already read,
					// with a new mapping, before requesting further input.
					if before != used && (before.ascii['\r'] != used.ascii['\r'] || before.c1[0] != used.c1[0] || before.c1[1] != used.c1[1] || strings.ContainsAny(s, markers)) {
						retry = true
						return "", io.EOF
					}
				}
				s := lines[at]
				at++
				if encode != nil {
					s = encode.Replace(s)
				}
				return s, nil
			}
		}
		list, full, query, err := parseMaskedLine(line, read, grammar, queries, newline)
		if failed {
			src := first + "\n" + strings.Join(lines, "\n")
			pe := syntax.ParseError{Pos: conditionPos(src, strings.LastIndexByte(src, '\n')+1), Text: crossedHeredoc}
			return nil, src, "", inputParseError{error: pe, src: src, closedDocument: true}
		}
		if readErr != nil && readErr != io.EOF {
			return nil, "", "", readErr
		}
		if retry {
			continue
		}
		if probe {
			first, lines = doc.close(first, lines, err, encode, decode)
			continue
		}
		// Only the underlying reader can complete the last document.
		// Marker replays and Unicode stop probes also signal EOF.
		if e, ok := err.(inputParseError); ok && mode != requireDelimiter && readErr == io.EOF && strings.Contains(full, "<<") {
			list, full, err = finishInputHeredoc(e, grammar, mode, newline)
		}
		if encode != nil {
			restore := decode.Replace
			full, query = restore(full), restore(query)
			if e, ok := err.(inputParseError); ok {
				e.src = restore(e.src)
				if pe, ok := e.error.(syntax.ParseError); ok {
					pe.Text = restore(pe.Text)
					e.error = pe
				}
				err = e
			}
			if err == nil {
				restoreLiterals(list, restore)
			}
		}
		return list, full, query, err
	}
}

func restoreLiterals(list []*syntax.Stmt, restore func(string) string) {
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.Lit:
			x.Value = restore(x.Value)
		case *syntax.SglQuoted:
			x.Value = restore(x.Value)
		}
		return true
	})
}

func parseInputLine(line string, next func() (string, error), grammar parseGrammar, mode inputMode, newline *bool) ([]*syntax.Stmt, string, string, error) {
	return parseSource(line, next, grammar, mode, true, newline)
}

// A standalone comma after a top-level semicolon consumes the remainder
// of this physical line as data. Probe only the shell prefix, without
// reading continuations: even unmatched quotes in a query are literal.
// Require the parser to confirm the exact separator, so comments, escaped
// semicolons and nested lists do not introduce a query.
func parseMaskedLine(line string, next func() (string, error), grammar parseGrammar, queries bool, newline *bool) ([]*syntax.Stmt, string, string, error) {
	if queries && strings.Contains(line, ",") {
		budget := 64 * len(line)
		for start := 0; start < len(line); {
			n := strings.IndexByte(line[start:], ';')
			if n < 0 {
				break
			}
			start += n + 1
			rest := trailingQuery(line[start:])
			if rest == "" {
				continue
			}
			// Bound repeated probes on long strings with many lookalikes.
			budget -= start
			if budget < 0 {
				// Skip dense lookalikes in quoted text in one pass. Stop
				// at the separator without parsing the query or reading
				// the next physical line. Recheck with the native grammar.
				start = 0
				err := syntax.NewParser().Stmts(strings.NewReader(line), func(stmt *syntax.Stmt) bool {
					if stmt.Semicolon.IsValid() {
						at := int(stmt.Semicolon.Offset())
						if at < len(line) && line[at] == ';' && trailingQuery(line[at+1:]) != "" {
							start = at + 1
							return false
						}
					}
					return true
				})
				if start == 0 {
					if err != nil {
						return nil, "", "", err
					}
					break
				}
				rest = trailingQuery(line[start:])
			}
			list, full, err := parseInput(line[:start], func() (string, error) { return "", io.EOF }, true, grammar, nil)
			if err == nil && len(list) > 0 && strings.HasSuffix(full, ";") {
				semi := list[len(list)-1].Semicolon
				if semi.IsValid() && int(semi.Offset()) == len(full)-1 {
					return list, full + line[start:], rest, nil
				}
			}
			if budget < 0 {
				return nil, "", "", errors.New("ambiguous query separator")
			}
		}
	}
	list, full, err := parseInput(line, next, true, grammar, newline)
	switch err.(type) {
	case syntax.ParseError, syntax.LangError:
		err = inputParseError{error: err, src: full}
	}
	return list, full, "", err
}

func (m *machine) runQuery(src string) {
	m.pipe = nil
	q := strings.TrimSpace(src[1:])
	if q == "" {
		q = "help"
	}
	m.status = m.spawn([]command{{argv: []string{filepath.Join(filepath.Dir(m.exe), "relay-sh"), q}}}, false, false, src, nil)
	m.checkFailure()
}

// Protect literal data before both preflight and execution of -c. The
// lexer normalizes CRLF and uses U+0080 and U+0081 internally as EOF
// and escaped newline. An apparent delimiter or a dropped command prefix
// can change what runs. Use absent, equal-width markers to retain offsets.
func protectCommandText(src string) (string, *strings.Replacer, error) {
	var used lexerControls
	used.observe(src)
	encode, decode, _, err := used.mapping()
	if err != nil {
		return "", nil, err
	}
	if encode == nil {
		return src, nil, nil
	}
	return encode.Replace(src), decode, nil
}

func (m *machine) restoreCommandText(s string) string {
	if m.commandRestore == nil || m.textDepth != 0 {
		return s
	}
	return m.commandRestore.Replace(s)
}

// A final newline terminates a word list even when the last line
// is empty. Preserve that distinction for continuation reads in both
// the preflight parser and execution.
func commandLines(src string, n *int, newline *bool) func() (string, error) {
	more := src != ""
	return func() (string, error) {
		if !more {
			return "", io.EOF
		}
		var line string
		line, src, more = strings.Cut(src, "\n")
		*newline = more
		(*n)++
		return line, nil
	}
}

// Command strings and eval freeze grammar before executing any part of
// the list. In files the next complete command sees the current options.
type parseGrammar struct {
	braceBudget                 *int // shared across nested short forms within a brace conditional
	disabled                    map[string]bool
	noShortLoops, noShortRepeat bool
	ignoreBraces                bool
}

func (m *machine) currentGrammar() parseGrammar {
	return parseGrammar{disabled: maps.Clone(m.disabledReserved),
		ignoreBraces:  m.extra.ignoreBraces,
		noShortLoops:  m.extra.noShortLoops,
		noShortRepeat: m.extra.noShortLoops && !m.extra.shortRepeat}
}

func prepareCommandString(src string, grammar parseGrammar) (string, error) {
	if !strings.Contains(strings.TrimSuffix(src, "\n"), "\n") &&
		!(strings.Contains(src, "<<") && strings.IndexFunc(src, func(r rune) bool { return r > 127 }) >= 0) {
		return src, nil
	}
	for tries := 0; ; tries++ {
		err := checkCommandString(src, grammar, commandString)
		if err == nil || tries == 64 {
			return src, err
		}
		revised, ok := repairQuotedHeredoc(src, err, nil)
		if !ok {
			return src, err
		}
		src = revised
	}
}

// Zsh parses -c and eval as units. Check the string before running any
// command, including an early exit. Files, stdin and interactive input
// still execute incrementally. Never expand or execute during this pass.
func checkCommandString(src string, grammar parseGrammar, mode inputMode) error {
	n := 0
	var newline bool
	next := commandLines(src, &n, &newline)
	for {
		line, err := next()
		if err != nil {
			break
		}
		line = strings.TrimLeft(line, " \t")
		if line == "" || line[0] == '#' || strings.HasPrefix(line, "fn ") {
			continue
		}
		// Journal labels prefix a shell command. Comma commands are
		// literal arguments to relay-sh, outside the shell grammar.
		if line[0] == ':' && len(line) > 1 && valid.MatchString(line[1:2]) {
			if i := strings.IndexAny(line, " \t"); i > 1 {
				line = strings.TrimLeft(line[i:], " \t")
			}
		}
		if strings.HasPrefix(line, ",") {
			continue
		}
		base := n - 1
		if _, _, _, err := parseInputLine(line, next, grammar, mode, &newline); err != nil {
			if e, ok := err.(inputParseError); ok {
				e.base = base
				err = e
			}
			return fmt.Errorf("line %d: %w", n, err)
		}
	}
	return nil
}

func (m *machine) program(src string, profile bool) error {
	n := 0
	var newline bool
	err := m.runLines(commandLines(src, &n, &newline), profile, &newline, false)
	if err != nil {
		return fmt.Errorf("line %d: %w", n, err)
	}
	return nil
}
func (m *machine) interactive(root string) error {
	m.eventInteractive = true
	if err := m.profile(); err != nil {
		m.fail(err)
		m.done = false
	}
	m.tty = true
	// Catch, rather than ignore, so exec restores the default in each child.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTSTP, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(sig)
	m.signals = sig
	cfg := &readline.Config{HistoryLimit: editorHistoryLimit, DisableAutoSaveHistory: true, AutoComplete: m, InterruptPrompt: "^C"}
	keys := newEditorInput()
	cfg.Stdin = keys
	bridge := keys.attach(cfg)
	// A newly allocated PTY may have no window size yet. Readline's
	// backspace loop needs positive width to advance across lines.
	cfg.FuncGetWidth = func() int {
		if w := readline.GetScreenWidth(); w > 0 {
			return w
		}
		return 80
	}
	events := configureEvents(cfg)
	ed, e := readline.NewEx(cfg)
	if e != nil {
		return e
	}
	defer ed.Close()
	// Start with an in-memory history for parameter editing. Both
	// configurations must be initialized before the first command.
	// Creating one later would close and reload the command history.
	// Keep the terminal and vi parser on their original shared config.
	bridge.editor = ed
	bridge.scratch = cfg
	commands := cfg.Clone()
	commands.HistoryFile = filepath.Join(root, "native-history")
	if _, err := ed.Operation.SetConfig(commands); err != nil {
		return err
	}
	bridge.history.load(commands.HistoryFile)
	m.editor = bridge
	defer func() { m.editor = nil }()
	for !m.done {
		events.finish(m.status)
		m.reap()
		m.interrupted, m.textFailure = false, 0
		m.runHooks("precmd")
		m.runScheduled(nil)
		if !m.done {
			m.checkLogins(time.Now())
		}
		if m.done {
			break
		}
		cwd, _ := os.Getwd()
		badge := ""
		if env := os.Getenv("CONDA_DEFAULT_ENV"); env != "" {
			badge = " (" + clean(env) + ")"
		}
		if m.goal != "" {
			badge += " [" + m.goal + "]"
		}
		if m.status != 0 {
			badge += fmt.Sprintf(" !%d", m.status)
		}
		ed.SetPrompt(m.editorPrompt("PS1", "rlsh "+clean(filepath.Base(cwd))+badge+" > "))
		draft := m.draft
		m.draft = ""
		if events != nil {
			host, _ := os.Hostname()
			fmt.Print(directoryEvent(host, cwd), "\x1b]133;A;cl=line\a")
		}
		line, err := m.editLine(bridge, draft, "start", "zle-line-init", "zle-line-finish")
		if m.done {
			break
		}
		if err == readline.ErrInterrupt {
			m.status = 130
			continue
		}
		if err == io.EOF {
			if len(m.jobs) > 0 {
				fmt.Fprintln(os.Stderr, "Jobs remain. See jobs or use exit explicitly.")
				continue
			}
			break
		}
		if err != nil {
			return err
		}
		line = m.keyboardHack(line)
		// A frozen terminal is restored between input lines. Commands on
		// the same line still see changes made by earlier commands.
		before, attrErr := unix.IoctlGetTermios(0, getTTYAttrs)
		multi := false
		bridge.current = line
		err = m.inputLine(events, requireDelimiter, line, nil, func() (string, error) {
			multi = true
			bridge.current = ""
			ed.SetPrompt(m.editorPrompt("PS2", "... > "))
			if events != nil {
				fmt.Print("\x1b]133;P;k=s\a")
			}
			next, err := m.editLine(bridge, "", "cont", "zle-line-init", "zle-line-finish")
			return m.keyboardHack(next), err
		})
		if m.freezeTTY {
			if attrErr == nil {
				group, e := unix.IoctlGetInt(0, unix.TIOCGPGRP)
				switch {
				case e != nil:
					attrErr = e
				case group != syscall.Getpgrp():
					attrErr = errors.New("shell is not in the foreground")
				default:
					attrErr = unix.IoctlSetTermios(0, setTTYAttrs, before)
				}
			}
			if attrErr != nil {
				m.freezeTTY = false
				m.fail(fmt.Errorf("ttyctl: could not restore terminal, disabling freeze: %w", attrErr))
			}
		}
		if errors.Is(err, readline.ErrInterrupt) {
			m.status, m.pipe = 130, nil
			continue
		}
		if err != nil {
			m.fail(err)
			continue
		}
		if !multi && line != "" && !strings.HasPrefix(line, " ") {
			bridge.recall(line)
			m.addEvent(line)
		}
	}
	events.finish(m.status)
	return nil
}

// Completion is lexical only. Never expand command substitutions on Tab.
func (m *machine) Do(line []rune, pos int) ([][]rune, int) {
	return m.complete(line, pos)
}
func (m *machine) self(in string, args ...string) (string, error) {
	c := exec.Command(m.exe, args...)
	c.Stdin = strings.NewReader(in)
	c.Stderr = os.Stderr
	b, e := c.Output()
	return strings.TrimSuffix(string(b), "\n"), e
}

// These errors interrupt evaluation of the shell that expanded the word.
// A failed producer or background command occupies just its own status slot.
func expansionFailure(e error) bool {
	var unset expand.UnsetParameterError
	var missing missingCommand
	var unknown unknownDirectory
	var invalidQualifier qualifierError
	var unmatched noMatch
	var decl declarationError
	var ro readonlyError
	var direct badDirectIndex
	var sub invalidScalarIndex
	var quote unquoteError
	return errors.Is(e, errProcessSubstitution) || e == errDocSubstitution || errors.As(e, &quote) || e == errBadFloatConstant || arithmeticDiagnostic(e) || errors.Is(e, errExpansionDivision) || errors.As(e, &ro) ||
		errors.As(e, &decl) || errors.As(e, &direct) || errors.As(e, &sub) || errors.As(e, &unset) || errors.As(e, &invalidQualifier) || errors.As(e, &unmatched) ||
		errors.As(e, &unknown) || errors.As(e, &missing) || errors.Is(e, errNoSub) || errors.Is(e, errMissingPair) || errors.Is(e, errInteger) ||
		errors.Is(e, errStackIndex) || errors.Is(e, errCharacterRange) || errors.Is(e, errSplitLimit)
}

// Only an explicit error expansion requests shell exit. An implicit
// nounset failure aborts evaluation without running EXIT.
func expansionDiagnostic(e error) (error, bool) {
	var unset expand.UnsetParameterError
	if errors.As(e, &unset) && unset.Node != nil {
		if exp := unset.Node.Exp; exp != nil && (exp.Op == syntax.ErrorUnset || exp.Op == syntax.ErrorUnsetOrNull) {
			return e, true
		}
		if unset.Message == "unbound variable" {
			unset.Message = "parameter not set"
			return unset, false
		}
	}
	return e, false
}

func (m *machine) fail(e error) { m.failCommand("", e) }
func (m *machine) failCommand(cmd string, e error) {
	m.failWithStatus(cmd, e, 1)
}

func (m *machine) failWithStatus(cmd string, e error, status int) {
	if expansionFailure(e) || (m.tryDepth > 0 && e.Error() == "division by zero") {
		m.interrupted = true
	}
	e, exit := expansionDiagnostic(e)
	if exit {
		m.exitAfterError = true
	}
	m.pipe = nil
	m.reportCommandError(cmd, e)
	m.status = status
	m.checkFailure()
}

func (m *machine) reportCommandError(cmd string, e error) {
	m.writeCommandError(os.Stderr, cmd, e)
}

func (m *machine) writeCommandError(out *os.File, cmd string, e error) {
	name := m.sourceName
	if name == "" {
		name = "rlsh"
	}
	m.writeCommandErrorAt(out, clean(name), cmd, e)
}

func (m *machine) writeCommandErrorAt(out *os.File, name, cmd string, e error) {
	builtin := ""
	message := e.Error()
	var decl declarationError
	var ro readonlyError
	var option declarationOptionError
	if errors.As(e, &ro) {
		message = ro.Error()
	} else if errors.As(e, &option) {
		builtin = option.variant
	} else if errors.As(e, &decl) {
		builtin = decl.variant
	} else {
		switch cmd {
		case "source", ".", "read", "break", "continue", "exit", "bye", "logout", "times", "enable", "disable", "suspend", "ttyctl", "zmodload", "log", "sched", "fc", "history", "r", "echoti", "echotc", "bindkey", "zle", "vared", "compctl", "compcall", "compadd", "compset", "comptags", "comptry", "compfiles", "compquote", "comparguments", "compvalues", "compgroups", "compdescribe", "zformat", "zregexparse", "zcompile", "getln", "return", "alias", "unalias", "[", "test", "whence", "type", "which", "where", "umask", "shift", "trap", "unset", "functions", "unfunction", "hash", "unhash", "rehash", "dirs", "cd", "pushd", "popd", "chdir", "print", "printf", "let", "wait", "jobs", "disown", "kill", "ulimit", "limit", "unlimit", "setopt", "unsetopt":
			builtin = cmd
			message = strings.TrimPrefix(message, cmd+": ")
		}
	}
	// Unnamed stdin has no source or line prefix for builtin errors.
	// Shell errors (such as command lookup) still name the shell.
	unnamed := m.stdinScript && m.sourceName == ""
	prefix := name + ":"
	if builtin != "" {
		if unnamed {
			prefix = ""
		}
		prefix += builtin + ":"
	}
	if m.sourceLine > 0 && !m.tty && !unnamed {
		prefix += strconv.Itoa(m.sourceLine) + ":"
	}
	if diagnostic, ok := e.(executionDiagnostic); ok {
		message = visibleParameter(message, diagnostic.byteMode)
	} else {
		message = clean(message)
	}
	var quote unquoteError
	if errors.As(e, &quote) {
		for _, detail := range quote[:len(quote)-1] {
			fmt.Fprintln(out, prefix, detail)
		}
	}
	fmt.Fprintln(out, prefix, message)
}
func (m *machine) inputLine(events *terminalEvents, mode inputMode, src string, newline *bool, next func() (string, error)) error {
	m.exitAfterError = false
	m.interrupted, m.textFailure = false, 0
	src = strings.TrimLeft(src, " \t")
	if src == "" || src[0] == '#' {
		return nil
	}
	if strings.HasPrefix(src, "fn ") {
		events.start()
		m.pipe = nil
		if e := m.define(m.restoreCommandText(src)); e != nil {
			return e
		} else {
			m.status = 0
		}
		return nil
	}
	label := ""
	if src[0] == ':' && len(src) > 1 && valid.MatchString(src[1:2]) {
		i := strings.IndexAny(src, " \t")
		if i < 2 || !valid.MatchString(src[1:i]) || m.goal == "" {
			return errors.New("select a goal and use :label command")
		}
		ref, e := m.self("", "begin", m.goal)
		if e != nil {
			return e
		}
		old := m.runRef
		m.runRef = ref
		defer func() { m.runRef = old }()
		label = src[1:i]
		src = strings.TrimLeft(src[i:], " \t")
	}
	dir, _ := os.Getwd()
	g := m.goal
	start := time.Now()
	if strings.HasPrefix(src, ",") {
		events.start()
		m.runQuery(m.restoreCommandText(src))
	} else {
		if !m.fixedGrammar {
			saved := m.grammar
			defer func() { m.grammar = saved }()
			m.grammar = m.currentGrammar()
		}
		stmts, full, query, err := parseInputLine(src, next, m.grammar, mode, newline)
		if err != nil {
			return err
		}
		src = m.restoreCommandText(full)
		if m.commandRestore != nil && m.textDepth == 0 {
			query = m.restoreCommandText(query)
			restoreLiterals(stmts, m.restoreCommandText)
		}
		if len(m.pendingLines) > 0 {
			if len(stmts) == 1 {
				m.restoreNested(stmts[0], m.pendingLines)
			}
			m.pendingLines = nil
		}
		if !m.preparsed || m.textDepth > 0 {
			reader := m
			if m.commandText && m.textDepth == 0 {
				reader = &machine{aliasText: m.commandAliases.Regular, globalAliases: m.commandAliases.Global, suffixAliases: m.commandAliases.Suffix, extra: m.extra}
			}
			if err := reader.expandAliases(stmts); err != nil {
				return err
			}
		}
		if label != "" && (query != "" || len(stmts) != 1 || stmts[0].Background || strings.Contains(src, "\n")) {
			return errors.New("record one single-line foreground command or pipeline")
		}
		if m.tty && m.textDepth == 0 && m.frame == nil && len(stmts) > 0 {
			events.start()
			m.runHooks("preexec", src, src, src)
			if m.done || m.interrupted {
				return nil
			}
		}
		// Zsh can run a trailing subshell in the -c process itself.
		// Mark that exact node so only its jobs update the current selector.
		if query == "" && m.commandEnd != 0 && m.textDepth == 0 && len(stmts) > 0 {
			tail := stmts[len(stmts)-1]
			for {
				bin, ok := tail.Cmd.(*syntax.BinaryCmd)
				if !ok || (bin.Op != syntax.AndStmt && bin.Op != syntax.OrStmt) {
					break
				}
				tail = bin.Y
			}
			if m.sourceBase+int(tail.End().Line()) == m.commandEnd {
				m.finalSub, _ = tail.Cmd.(*syntax.Subshell)
				defer func() { m.finalSub = nil }()
			}
		}
		m.statements(stmts, src)
		if query != "" && !m.stopList() {
			m.runQuery(query)
		}
	}
	if label != "" {
		if len(m.pipe) == 0 {
			m.pipe = []string{strconv.Itoa(m.status)}
		}
		msg, e := m.self(src, "record", g, label, dir, strconv.Itoa(m.status), strings.Join(m.pipe, ","), strconv.FormatInt(time.Since(start).Milliseconds(), 10), m.runRef)
		if e != nil {
			return errors.New("journal write failed")
		}
		fmt.Println(msg)
	}
	return nil
}

// Standalone arrays are expanded in source order but committed only after
// redirections succeed. before counts intervening scalar assignments.
type arrayWrite struct {
	declItem
	before                    int
	element                   bool
	aliasIndexed, aliasAppend bool
}

// Prepare a write without modifying the parameter. Declarations prepare
// each element against the result of earlier items in the same builtin.
func (m *machine) prepareArrayWrite(cfg *expand.Config, a *syntax.Assign, src string) (arrayWrite, error) {
	w := arrayWrite{declItem: declItem{name: a.Name.Value}, element: a.Index != nil}
	if cfg.Env.Get(a.Name.Value).Kind == expand.Associative || m.aliasParameter(a.Name.Value) {
		var err error
		if m.optionParameter(w.name) {
			// Only apply the requested keys, never a copy of the live option table.
			if a.Index != nil && a.Array == nil {
				v, e := arrayLiteral(cfg, a.Value)
				if e != nil {
					return w, e
				}
				key, e := assocWriteKey(cfg, a)
				if e != nil {
					return w, e
				}
				if a.Append {
					if env, ok := cfg.Env.(wordEnv); ok {
						old, _ := env.optionSubscript(key)
						v = old + v
					}
				}
				w.assoc = map[string]string{key: v}
				w.order.insert(key)
			} else {
				assignment := *a
				assignment.Append = false
				w.assoc, err = assocAssignment(cfg, &assignment, src, &w.order)
			}
		} else if m.aliasParameter(a.Name.Value) {
			w.aliasIndexed, w.aliasAppend = a.Index != nil, a.Append
			w.assoc, err = aliasAssignment(cfg, a, src, &w.order)
		} else {
			w.assoc, err = assocAssignment(cfg, a, src, &w.order)
		}
		if err != nil {
			return w, err
		}
		if a.Name.Value == "commands" && a.Index != nil && m.assoc["commands"] == nil {
			h := m.hashes()
			for k := range w.assoc {
				if _, ok := h.Entries[k]; !ok {
					h.fill()
					break
				}
			}
		}
	} else {
		list, err := arrayAssignment(cfg, a, src)
		if err != nil {
			return w, err
		}
		w.indexed, w.list = true, list
	}

	return w, nil
}

func (m *machine) commitArray(w arrayWrite) error {
	if w.assoc == nil {
		if !w.indexed {
			return m.setVar(w.name, w.value)
		}
		return m.setArray(w.name, w.list)
	}
	if m.optionParameter(w.name) {
		if err := m.checkWritable(w.name); err != nil {
			return err
		}
		for _, k := range w.order.Keys {
			if err := m.writeOption(k, w.assoc[k]); err != nil {
				return err
			}
		}
		return nil
	}
	if m.aliasParameter(w.name) {
		if err := m.checkWritable(w.name); err != nil {
			return err
		}
		m.writeAliasParameter(w.name, w.assoc, w.order, w.aliasIndexed, w.aliasAppend)
		return nil
	}
	if w.name == "commands" && m.assoc[w.name] == nil {
		if err := m.checkWritable(w.name); err != nil {
			return err
		}
		h := m.hashes()
		for k, v := range w.assoc {
			h.Entries[k] = v
			h.Explicit[k] = true
		}
		return nil
	}
	return m.setOrderedAssoc(w.name, w.assoc, w.order)
}

func (m *machine) commitAssignments(c *command) error {
	writes := c.arrayWrites
	for i := 0; ; i++ {
		for len(writes) > 0 && writes[0].before == i {
			if err := m.commitArray(writes[0]); err != nil {
				return err
			}
			writes = writes[1:]
		}
		if i == len(c.env) {
			return nil
		}
		k, val, _ := strings.Cut(c.env[i], "=")
		// Integer assignments were evaluated before formatting c.env.
		// Pass the computed result through, including MinInt.
		if isIntegerKind(m.types[k]) {
			n, err := integerNumber(val)
			if err != nil {
				return err
			}
			val = strconv.Itoa(n)
		}
		if err := m.assignBase(k, val, m.types[k], c.integerBases[k]); err != nil {
			return err
		}
	}
}

type command struct {
	internalChild bool
	finishFiles   []func()
	numericWords  []*syntax.Word
	arrayWrites   []arrayWrite
	elements      []arrayWrite
	unexport      []string
	anonymous     *syntax.Stmt
	replace       bool
	execOpts      *execOptions
	execName      string
	defaultPath   bool
	processPipes  []*processPipe
	jobText       string
	printBuiltin  bool
	printStdout   bool
	persist       bool
	bindFD        bool
	inline        func()
	readFiles     *[descriptorLimit]*os.File
	argv, env     []string
	positions     *positionals
	declaration   bool
	redirects     []redir

	// Assignment-only pipeline tails have distinct status rules.
	bareAssignment, hasSubstitution bool

	// Native declaration builtins: export, local, typeset and declare.
	variant string
	declOptions
	decls        []declItem
	integerBases map[string]int
}
type redir struct {
	fd    int
	name  string
	op    syntax.RedirOperator
	value string
}

// Consult the live environment on demand. Only expansions that enumerate
// variable names need to build and sort a complete environment.
type wordEnv struct {
	staged         map[string]declItem
	pendingScalars []string
	stageWrites    map[string]savedLocal
	isolateJobs    bool
	machine        *machine
	opts           optionState
	assignDefault  func(string, string) error
	assoc          map[string]map[string]string
	pid            int
	allowUnmatched bool
	arrays         map[string][]string
	status         int
	pipeline       []string
	assigned       []string
	zero           string
	args           []string
	liveArgs       *[]string // argv defaults are visible to later words
	shell          map[string]string
}

func (e wordEnv) Get(name string) expand.Variable {
	v := e.rawVariable(name)
	if name == "RANDOM" && e.machine != nil && v.IsSet() {
		v.Str = e.machine.randomValue()
	}
	if e.machine != nil && v.Kind == expand.String {
		v.Str = e.machine.displayScalar(name, v.Str)
	}
	return v
}

// Native mode never changes credentials on parameter assignment.
func processUsername() string {
	if account, err := user.LookupId(strconv.Itoa(os.Getuid())); err == nil {
		return account.Username
	}
	return ""
}

// These values describe the running process, even when an inherited
// environment or a shell variable contains a different number.
var identityNames = [...]string{"UID", "EUID", "GID", "EGID"}

func processIdentity(name string) (string, bool) {
	switch name {
	case "UID":
		return strconv.Itoa(os.Getuid()), true
	case "EUID":
		return strconv.Itoa(os.Geteuid()), true
	case "GID":
		return strconv.Itoa(os.Getgid()), true
	case "EGID":
		return strconv.Itoa(os.Getegid()), true
	}
	return "", false
}

func (e wordEnv) rawVariable(name string) expand.Variable {
	if e.machine != nil && e.machine.watchParameter(name) {
		e.machine.activateWatch()
	}
	if e.liveArgs != nil {
		e.args = *e.liveArgs
	}
	if w, ok := e.staged[name]; ok {
		if w.assoc != nil {
			return expand.Variable{Set: true, Kind: expand.Associative, Map: w.assoc}
		}
		if w.indexed {
			return expand.Variable{Set: true, Kind: expand.Indexed, List: w.list}
		}
		return shellString(w.value)
	}
	if value, ok := processIdentity(name); ok {
		return shellString(value)
	}
	var value string
	if e.machine != nil && e.machine.loadedModules.removed("zsh/parameter", "p:"+name) && !e.machine.localParameter(name) {
		return expand.Variable{}
	}
	if e.machine != nil && (name == "TRY_BLOCK_ERROR" || name == "TRY_BLOCK_INTERRUPT") {
		value = "-1"
		if v, ok := e.machine.vars[name]; ok {
			value = v
		}
		return expand.Variable{Set: true, Kind: expand.String, Str: value}
	}
	if name == "HISTCMD" && e.machine != nil {
		return expand.Variable{Set: true, Kind: expand.String, Str: strconv.Itoa(e.machine.events.last)}
	}
	if name == "LINENO" && e.machine != nil {
		return expand.Variable{Set: true, Kind: expand.String, Str: strconv.Itoa(e.machine.sourceLine)}
	}
	if scalar := pathScalar(name); scalar != "" {
		if _, ok := e.arrays[name]; !ok {
			if v := e.Get(scalar); v.Set {
				return expand.Variable{Set: true, Kind: expand.Indexed, List: strings.Split(v.Str, ":")}
			}
		}
	}
	if e.machine != nil && (name == "options" || name == "dirstack" || name == "nameddirs") {
		e.machine.loadParameter(name)
	}
	if e.machine != nil && e.machine.dynamicArrayParameter(name) {
		if name != "keymaps" {
			e.machine.loadParameter(name)
		}
		return expand.Variable{Set: true, Kind: expand.Indexed, List: e.machine.dynamicArrayValues(name)}
	}
	switch name {
	case "-":
		value = e.optionFlags()
	case "0":
		value = e.zero
	case "#", "ARGC":
		value = strconv.Itoa(len(e.args))
	case "TTYIDLE":
		if e.machine == nil {
			return shellString("-1")
		}
		value = e.machine.ttyIdle()
	case "PPID":
		if e.machine == nil {
			return shellString(strconv.Itoa(os.Getppid()))
		}
		value = strconv.Itoa(e.machine.parentPID)
	case "@", "*", "argv":
		return expand.Variable{Set: true, Kind: expand.Indexed, List: e.args}
	case "?", "status":
		value = strconv.Itoa(e.status)
	case "!":
		value = "0"
		if e.machine != nil {
			value = strconv.Itoa(e.machine.lastBG)
		}
	case "$":
		value = strconv.Itoa(e.pid)
	case "pipestatus", "PIPESTATUS":
		list := e.pipelineStatus()
		return expand.Variable{Set: true, Kind: expand.Indexed, List: list, Str: strings.Join(list, " ")}
	default:
		if startsWithDigit(name) {
			if n, err := strconv.Atoi(name); err == nil && n <= len(e.args) {
				if n == 0 {
					return shellString(e.zero)
				}
				return shellString(e.args[n-1])
			}
			return expand.Variable{}
		}
		for i := len(e.assigned) - 1; i >= 0; i-- {
			k, v, _ := strings.Cut(e.assigned[i], "=")
			if k == name {
				return shellString(v)
			}
		}
		if a, ok := e.assoc[name]; ok {
			return expand.Variable{Set: true, Kind: expand.Associative, Map: a}
		}
		if list, ok := e.arrays[name]; ok {
			return expand.Variable{Set: true, Kind: expand.Indexed, List: list}
		}
		if name == "options" && (e.machine == nil || !e.machine.localParameter(name)) {
			return expand.Variable{Set: true, Kind: expand.Associative, Map: e.optionParameters()}
		}
		if table, ok := e.specialMap(name); ok {
			return expand.Variable{Set: true, Kind: expand.Associative, Map: table}
		}
		v, ok := e.shell[name]
		if !ok {
			if e.machine != nil {
				v, ok = e.machine.rawEnv(name)
			} else {
				v, ok = os.LookupEnv(name)
			}
		}
		if !ok {
			return expand.Variable{}
		}
		value = v
		if name == "SECONDS" && e.machine != nil {
			value = e.machine.secondsValue(v)
		}
	}
	return shellString(value)
}

func shellString(value string) expand.Variable {
	return expand.Variable{Set: true, Exported: true, Kind: expand.String, Str: value}
}

func (e wordEnv) Each(f func(string, expand.Variable) bool) {
	pairs := os.Environ()
	for k, v := range e.shell {
		pairs = append(pairs, k+"="+v)
	}
	pairs = append(pairs, e.assigned...)
	for _, k := range []string{"?", "$", "PIPESTATUS"} {
		pairs = append(pairs, k+"="+e.Get(k).Str)
	}
	expand.ListEnviron(pairs...).Each(f)
}

func onlyScalarAssignments(s *syntax.Stmt) bool {
	call, ok := s.Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) != 0 || len(call.Assigns) == 0 {
		return false
	}
	for _, a := range call.Assigns {
		if a.Array != nil {
			return false
		}
	}
	return true
}

func (e wordEnv) pipelineStatus() []string {
	if e.pipeline != nil {
		return e.pipeline
	}
	return []string{strconv.Itoa(e.status)}
}

// Negation changes $? without changing the last pipeline's exit codes.
func (m *machine) negateStatus(bare bool) {
	if m.pipe == nil {
		m.pipe = []string{strconv.Itoa(m.status)}
	}
	if bare || m.status == 0 {
		m.status = 1
	} else {
		m.status = 0
	}
}

func configureExpansionOptions(cfg *expand.Config, opts optionState) {
	cfg.NullGlob, cfg.NoUnset = opts.nullGlob, opts.nounset
	cfg.ReadDir2 = os.ReadDir
	if opts.noGlob {
		cfg.ReadDir2 = nil
	}
}

// The command's preceding assignments and status change as its words
// expand. Keep that state local to each expansion, including completion.
func (m *machine) expansionConfig(preceding *wordEnv, subStatus *int, hasSubstitution *bool) *expand.Config {
	env := wordEnv{machine: m, opts: m.options(), assignDefault: func(name, value string) error {
		return m.assign(name, value, m.types[name])
	}, pid: m.shellPID, allowUnmatched: m.allowUnmatched, arrays: m.arrays, assoc: m.assoc, status: m.status, pipeline: m.pipe, zero: m.zero, args: m.args, liveArgs: &m.args, shell: m.vars}
	cfg := &expand.Config{ProcSubst: unsupportedProcessSubstitution, Env: env, GlobStar: true}
	configureExpansionOptions(cfg, env.opts)
	*preceding = env
	cfg.CmdSubst = func(w io.Writer, sub *syntax.CmdSubst) error {
		*hasSubstitution = true
		// A single input redirect in command substitution reads the file
		// directly, without running a pager or looking anything up on PATH.
		if word := substitutionFile(sub); word != nil {
			input := *cfg
			input.Env = *preceding
			configureExpansionOptions(&input, preceding.opts)
			name, err := arrayLiteral(&input, word)
			if err != nil {
				return err
			}
			*subStatus = 0
			if err := readSubstitution(w, name); err != nil {
				*subStatus = 1
				m.reportCommandError("", err)
			}
			return nil
		}
		argv, err := m.subshellCommand(sub.Stmts, false, *preceding, preceding.opts.ignoreBraces)
		if err != nil {
			return err
		}
		files, history, err := m.childHistory(argv, withProcessPipes(m.descriptors[:], m.functionPipes))
		if err != nil {
			return err
		}
		if history != nil {
			defer history.Close()
		}
		_, argv = m.limitStage(m.exe, argv, nil)
		c := exec.Command(m.exe, argv[1:]...)
		c.ExtraFiles = files[3:]
		c.Env = append(os.Environ(), m.substitutionEnv("cmdsubst", *preceding)...)
		c.Env = append(c.Env, preceding.assigned...)
		c.Stdin = os.Stdin
		c.Stdout = w
		c.Stderr = os.Stderr
		err = c.Run()
		if c.ProcessState != nil {
			*subStatus = c.ProcessState.ExitCode()
			if *subStatus >= 0 {
				return nil
			}
		}
		return err
	}
	return cfg
}

// Updating _ is internal to execution. It follows the last argument
// even when readonly, but an explicit unset keeps it hidden.
func (m *machine) rememberArgument(value string) {
	if _, ok := m.lookupVar("_"); ok {
		_ = m.storeScalar("_", value)
	}
}

func (m *machine) eval(s *syntax.Stmt, src string) {
	oldSource := m.statementSource
	m.statementSource = src
	defer func() { m.statementSource = oldSource }()

	// Nested eval, source and function calls propagate a handled failure
	// through their callers until the next statement starts.
	m.errorHandled = false
	previous := m.sourceLine
	m.sourceLine = m.sourceBase + m.stmtLine(s)
	defer func() { m.sourceLine = previous }()
	if s.Negated {
		// A bare ! fails without executing a pipeline or triggering errexit.
		if s.Cmd == nil && len(s.Redirs) == 0 {
			m.negateStatus(true)
			return
		}
		positive := *s
		if line, ok := m.childLines[s]; ok {
			m.childLines[&positive] = line
			defer delete(m.childLines, &positive)
		}
		positive.Negated = false
		m.testList([]*syntax.Stmt{&positive}, src)
		if !m.stopList() {
			// Only a real pipeline contributes multiple statuses. A negated
			// assignment or function definition also counts as a command.
			if b, ok := s.Cmd.(*syntax.BinaryCmd); !ok || (b.Op != syntax.Pipe && b.Op != syntax.PipeAll) {
				m.pipe = nil
			}
			m.negateStatus(false)
		}
		return
	}
	if s.Coprocess && !s.Background {
		m.fail(errors.New("unsupported statement"))
		return
	}
	var count *syntax.Word
	var body *syntax.Stmt
	if _, compound := s.Cmd.(*syntax.WhileClause); !compound || len(s.Redirs) == 0 && !s.Background {
		count, body = repeatBody(s)
	}
	if m.childWrapper {
		m.childWrapper = false
	} else if !s.Background {
		switch s.Cmd.(type) {
		case *syntax.Block, *syntax.Subshell, *syntax.IfClause, *syntax.WhileClause, *syntax.ForClause, *syntax.CaseClause, *syntax.FuncDecl:
			m.rememberArgument("")
		default:
			if count != nil {
				m.rememberArgument("")
			}
		}
	}
	if b, ok := s.Cmd.(*syntax.BinaryCmd); count == nil && ok && (b.Op == syntax.AndStmt || b.Op == syntax.OrStmt) {
		m.testList([]*syntax.Stmt{b.X}, src)
		// An invalid -v subscript interrupts the selected right-hand
		// command of && before it can run.
		if m.interrupted && m.textFailure == subscriptFailure && b.Op == syntax.AndStmt {
			m.status = 1
		}
		// With an unknown condition pending, Zsh still assigns the
		// failure status of a selected expression on the right of ||.
		// Never evaluate that expression or its substitutions.
		if m.interrupted && m.textFailure == conditionFailure && b.Op == syntax.OrStmt && bareExpression(b.Y) {
			m.status = 1
		}
		if !m.stopList() && (m.status == 0) == (b.Op == syntax.AndStmt) {
			tail := *b.Y
			if line, ok := m.childLines[b.Y]; ok {
				m.childLines[&tail] = line
				defer delete(m.childLines, &tail)
			}
			tail.Background, tail.Coprocess = s.Background, s.Coprocess
			m.eval(&tail, src)
		}
		return
	}
	if count == nil && len(s.Redirs) == 0 && !s.Background {
		if b, ok := s.Cmd.(*syntax.BinaryCmd); ok && isAlways(b) {
			m.tryAlways(b, src)
			return
		}
		switch x := s.Cmd.(type) {
		case *syntax.IfClause, *syntax.ForClause, *syntax.WhileClause, *syntax.CaseClause, *syntax.Block, *syntax.Subshell:
			switch block := x.(type) {
			case *syntax.Block:
				m.statements(block.Stmts, src)
				m.pipe = nil
				return
			case *syntax.Subshell:
				m.subshell(block, src)
				m.checkFailure()
				return
			case *syntax.IfClause:
				m.conditional(block, src)
				m.pipe = nil
				return
			case *syntax.WhileClause:
				m.whileLoop(block, src)
				m.pipe = nil
				return
			}
		}
	}
	if m.vars == nil {
		m.vars = map[string]string{}
	}
	var preceding wordEnv
	var subStatus, argumentStatus int
	var hasSubstitution bool
	cfg := m.expansionConfig(&preceding, &subStatus, &hasSubstitution)
	env := preceding
	m.pipe = nil
	if count != nil {
		m.pipe = env.pipeline
		m.repeatLoop(count, body, cfg, src)
		m.pipe = nil
		return
	}
	// Compound commands expand the iterator or subject before
	// creating a command stage. Keep the files until the body returns.
	switch s.Cmd.(type) {
	case *syntax.ForClause, *syntax.CaseClause:
		var files *housekeeping.Scratch
		defer func() { files.Finish() }()
		cfg.ProcSubst = func(sub *syntax.ProcSubst) (string, error) {
			if !isFileSubstitution(sub) {
				return unsupportedProcessSubstitution(sub)
			}
			if files == nil {
				var err error
				files, err = newScratch(m.stateHome, "rlsh", m.goal, m.runRef)
				if err != nil {
					return "", err
				}
			}
			return m.expandFileSubstitution(sub, preceding, files, nil)
		}
	}
	if loop, ok := s.Cmd.(*syntax.ForClause); ok && len(s.Redirs) == 0 && !s.Background {
		m.pipe = env.pipeline
		m.forWords(loop, cfg, src)
		m.pipe = nil
		return
	}
	if c, ok := s.Cmd.(*syntax.CaseClause); ok && len(s.Redirs) == 0 && !s.Background {
		m.pipe = env.pipeline
		m.caseClause(c, cfg, src)
		m.pipe = nil
		return
	}
	defer m.checkFailure()
	switch s.Cmd.(type) {
	case *syntax.FuncDecl:
		m.declareFunction(s.Cmd.(*syntax.FuncDecl), s)
		if m.status == 0 {
			m.pipe = env.pipelineStatus()
		}
		return
	case *syntax.TestClause, *syntax.ArithmCmd:
		if !s.Background && len(s.Redirs) == 0 {
			m.expression(s, cfg)
			return
		}
	}
	scratch, err := newScratch(m.stateHome, "rlsh", m.goal, m.runRef)
	if err != nil {
		m.fail(err)
		return
	}
	defer func() { scratch.Finish() }()
	env.assigned = scratch.Env(nil)
	cfg.Env = env
	var cmds []command
	last := s
	for {
		b, ok := last.Cmd.(*syntax.BinaryCmd)
		if !ok || isAlways(b) || (b.Op != syntax.Pipe && b.Op != syntax.PipeAll) {
			break
		}
		last = b.Y
	}
	canInline := !s.Background && (last == s || !m.tty)
	var processPipes []*processPipe
	defer func() {
		for _, p := range processPipes {
			p.end.Close()
		}
		// Standalone builtins and expansion errors bypass spawn. Close every
		// writer first so an output consumer can finish reading before we join it.
		for _, p := range processPipes {
			if p.sink != nil {
				<-p.sink
			}
		}
	}()
	var lastArgument string
	var remember, nestedText bool
	var add func(*syntax.Stmt) error
	add = func(st *syntax.Stmt) (err error) {
		// Non-final pipeline stages and asynchronous lists expand in a subshell.
		if s.Background || (st != last && st != s) {
			saved := m.random
			defer func() { m.random = saved }()
		}

		if st.Negated || (st.Coprocess && !st.Background) {
			return errors.New("unsupported stage")
		}
		if b, ok := st.Cmd.(*syntax.BinaryCmd); ok && !isAlways(b) && (b.Op == syntax.Pipe || b.Op == syntax.PipeAll) {
			if e := add(b.X); e != nil {
				return e
			}
			if s.Background || m.tty {
				suffix := " | "
				if b.Op == syntax.PipeAll {
					suffix = " 2>&1 | "
				}
				cmds[len(cmds)-1].jobText += suffix
			}
			if b.Op == syntax.PipeAll {
				// Zsh applies |& as a trailing 2>&1 on this producer.
				producer := &cmds[len(cmds)-1]
				producer.redirects = append(producer.redirects, redir{fd: 2, op: syntax.DplOut, value: "1"})
			}
			return add(b.Y)
		}
		var c command
		subStatus, hasSubstitution, argumentStatus = 0, false, 0
		// Expand each stage in order, preserving multios in the parent.
		// Only the final foreground stage can change the caller's variables.
		env := env
		stageConfig := *cfg
		cfg := &stageConfig
		cfg.ProcSubst = func(sub *syntax.ProcSubst) (string, error) {
			if isFileSubstitution(sub) {
				return m.expandFileSubstitution(sub, preceding, scratch, &c)
			}
			p, err := m.processSubstitution(sub, preceding, nil)
			if err != nil {
				return "", err
			}
			processPipes = append(processPipes, p)
			c.processPipes = append(c.processPipes, p)
			return p.end.Name(), nil
		}
		var savedArgs []string
		isolate := func() {
			savedArgs = m.args
			env.stageWrites = make(map[string]savedLocal)
			cfg.Env = env
		}
		if st != last || s.Background {
			env.isolateJobs = true
			isolate()
		}
		// A final external command also isolates its redirections below.
		// Expansion failure belongs to that stage, including its status.
		defer func() {
			if err != nil && env.stageWrites != nil && expansionFailure(err) {
				diagnostic, _ := expansionDiagnostic(err)
				m.reportCommandError("", diagnostic)
				cmds = append(cmds, command{argv: []string{m.exe, "native", "-fc", "false"}})
				err = nil
			}
		}()
		defer func() {
			m.restoreLocals(env.stageWrites)
			// argv is stored separately from ordinary arrays.
			if _, changed := env.stageWrites["argv"]; changed {
				m.args = savedArgs
			}
		}()
		var args []*syntax.Word
		var assignments []*syntax.Assign
		var expanded map[*syntax.Assign]string

		childStage := func() error {
			bare := *st
			bare.Background, bare.Coprocess = false, false
			bare.Redirs = nil
			var body bytes.Buffer
			if err := m.childOptions(&body); err != nil {
				return err
			}
			start := body.Len()
			if err := printChild(&body, &bare); err != nil {
				return err
			}
			// Redirections are handled by the launcher and absent from the child AST.
			first := m.stmtLine(st)
			lines := m.statementLines(&bare)
			lines[0] = 1
			for i := 1; i < len(lines); i++ {
				lines[i] += 1 - first
			}
			raw, _ := json.Marshal(lines)
			header := "@line:" + strconv.Itoa(max(0, m.sourceBase+first)) + ":" + string(raw) + "\n"
			c.internalChild = true
			c.argv = m.childWithHeader(&body, start, m.zero, m.args, header)
			// Parentheses already start a subshell when the child evaluates them.
			_, parens := st.Cmd.(*syntax.Subshell)
			c.env = m.stageVarsEnv(!parens)
			return nil
		}
		switch x := st.Cmd.(type) {
		case nil:
			if len(st.Redirs) == 0 {
				return errors.New("empty command")
			}
			name, _ := m.lookupVar("NULLCMD")
			if name == "" {
				m.done = !m.tty
				return errors.New("redirection with no command")
			}
			if len(st.Redirs) == 1 && st.Redirs[0].Op == syntax.RdrIn {
				if read, _ := m.lookupVar("READNULLCMD"); read != "" {
					name = read
				}
			}
			c.argv = []string{name}
		case *syntax.TestClause, *syntax.ArithmCmd:
			// Evaluate the tail under its redirects with the incoming status
			// and pipeline. Earlier stages and background writes stay local.
			if st == last && canInline {
				c.inline = func() { m.expression(st, cfg) }
			} else if err := childStage(); err != nil {
				return err
			}
		case *syntax.BinaryCmd, *syntax.Block, *syntax.Subshell, *syntax.IfClause, *syntax.ForClause, *syntax.WhileClause, *syntax.CaseClause:
			bare := *st
			bare.Redirs = nil
			if st == last && canInline {
				c.inline = func() { m.eval(&bare, src) }
			} else {
				if err := childStage(); err != nil {
					return err
				}
			}
		case *syntax.CallExpr:
			if st != last || s.Background {
				defer m.enterStage()()
			}
			// Let the child expand its own assignments exactly once. This
			// preserves substitution status and isolates writes in a producer.
			if len(x.Args) == 0 && len(x.Assigns) > 0 && (st != last || s.Background) {
				if err := childStage(); err != nil {
					return err
				}
				break
			}
			if body := anonymousBody(x.Args); body != nil {
				if st != last || !canInline {
					if err := childStage(); err != nil {
						return err
					}
					break
				}
				c.anonymous = body
				args = append([]*syntax.Word{x.Args[0]}, x.Args[2:]...)
			} else {
				args = x.Args
			}
			assignments = x.Assigns
		case *syntax.DeclClause:
			switch x.Variant.Value {
			case "export", "local", "typeset", "declare", "readonly":
			default:
				return errors.New("use export, local or typeset")
			}
			if st != last || !canInline {
				if err := childStage(); err != nil {
					return err
				}
				break
			}
			c.variant = x.Variant.Value
			remember, lastArgument = true, c.variant
			// Assignments follow the argument vector in a declaration.
			// Only the words preceding the first assignment contribute to _.
			inAssignments := false
			var flags []string
			query := declQuery{variant: c.variant, readonly: c.variant == "readonly"}
			printing, endFlags, funcs := false, false, false
			for _, a := range x.Args {
				inAssignments = inAssignments || !a.Naked
				if !inAssignments && a.Name != nil {
					lastArgument = a.Name.Value
				}
				if !printing && a.Naked && a.Name != nil && a.Index != nil {
					key, err := elementName(a, src)
					if err != nil {
						return err
					}
					fields, err := nativeFields(cfg, &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: key}}})
					if err != nil {
						return err
					}
					for _, field := range fields {
						if field == key {
							assignments = append(assignments, a)
						} else {
							assignments = append(assignments, &syntax.Assign{Naked: true, Name: &syntax.Lit{Value: field}})
						}
					}
					endFlags = true
					continue
				}
				if a.Name == nil && a.Naked && a.Value != nil {
					f, err := arrayLiteral(cfg, a.Value)
					if err != nil {
						return err
					}
					if !inAssignments {
						lastArgument = f
					}
					if !endFlags && f == "--" {
						endFlags = true
						continue
					}
					if !endFlags && len(f) > 1 && (f[0] == '-' || f[0] == '+') {
						flags = append(flags, f)
						funcs = funcs || (c.variant == "typeset" || c.variant == "declare") && strings.ContainsRune(f, 'f')
						printing = funcs || printing || strings.ContainsRune(f, 'p')
						continue
					}
					if printing {
						query.names = append(query.names, f)
						endFlags = true
					} else if !endFlags && len(flags) > 0 && (integerBaseFlag(flags[len(flags)-1]) || floatFlag(flags[len(flags)-1]) || widthFlag(flags[len(flags)-1])) && startsWithDigit(f) {
						flags = append(flags, f)
					} else {
						// Split an expanded scalar once. Neither the name nor the
						// value goes back through the parser or word expansion.
						key, value, set := strings.Cut(f, "=")
						if set && key == "" {
							tieSep := false
							if len(assignments) == 2 {
								for _, flag := range flags {
									tieSep = tieSep || strings.Contains(flag, "T")
								}
							}
							if !tieSep {
								return declarationError{"", "bad assignment"}
							}
						}
						item := &syntax.Assign{Naked: !set, Name: &syntax.Lit{Value: key}}
						// Only simple literal subscripts are accepted as data. Never
						// parse a computed argument as arithmetic or shell source.
						if base, sub, ok := strings.Cut(key, "["); ok && namePattern.MatchString(base) && strings.HasSuffix(sub, "]") {
							sub = strings.TrimSuffix(sub, "]")
							if namePattern.MatchString(sub) || sub != "" && strings.Trim(sub, "0123456789") == "" {
								item.Name.Value = base
								item.Index = &syntax.Word{Parts: []syntax.WordPart{&syntax.Lit{Value: sub}}}
							}
						}
						if set {
							if expanded == nil {
								expanded = make(map[*syntax.Assign]string)
							}
							expanded[item] = value
						}
						assignments = append(assignments, item)
						endFlags = true
					}
					continue
				}
				if printing {
					if a.Name == nil || a.Index != nil || funcs && !a.Naked {
						return errors.New("expected a variable name")
					}
					query.names = append(query.names, a.Name.Value)
					endFlags = true
				} else {
					assignments = append(assignments, a)
				}
			}
			if printing {
				if len(assignments) > 0 {
					return errors.New("place -p before variable names")
				}
				if funcs {
					c.inline = func() { m.status = m.functionCommand(c.variant, append(flags, query.names...)) }
					break
				}
				for _, f := range flags {
					query.readonly = query.readonly || strings.Contains(f, "r")
					for i := 1; i < len(f); i++ {
						query.justify |= justifyBit(f[i])
						if f[i] == 'F' || f[i] == 'E' {
							query.floatMode = f[i]
						}
					}
					query.hideValue = query.hideValue || strings.Contains(f, "H")
					query.tied = query.tied || strings.Contains(f, "T")
					if strings.Trim(f[1:], "pmgaAixUlurTLRZFEH") != "" {
						return errors.New("unsupported declaration flag")
					}
					if strings.Contains(f, "l") {
						query.caseFlag = "l"
					}
					if strings.Contains(f, "u") {
						query.caseFlag = "u"
					}
					query.match = query.match || strings.ContainsRune(f, 'm')
				}
				c.inline = func() { m.status = m.printDeclarations(query) }
				break
			}
			if len(assignments) == 0 && (len(flags) == 1 && integerListFlag(flags[0]) || len(flags) == 2 && flags[0] == "-i" && startsWithDigit(flags[1])) {
				c.inline = func() { m.listIntegers(); m.status = 0 }
				break
			}
			if len(flags) == 1 && flags[0] == "+T" {
				if len(assignments) > 0 {
					return declarationError{c.variant, "use unset to remove tied variables"}
				}
				c.inline = func() { m.listTies(true); m.status = 0 }
				break
			}
			var e error
			if c.declOptions, e = declFlags(c.variant, flags); e != nil {
				// Option diagnostics belong to the builtin, after redirection
				// and before any declaration is applied.
				if option, ok := e.(declarationOptionError); ok {
					c.inline = func() { m.failCommand(c.variant, option) }
					break
				}
				return e
			}
			if len(assignments) == 0 && (c.declOptions.floatMode != 0 || c.declOptions.clearFloat != 0) {
				opts := c.declOptions
				c.inline = func() { m.listFloats(opts.floatMode|opts.clearFloat, opts.clearFloat != 0); m.status = 0 }
				break
			}
			if len(assignments) == 0 && len(flags) == 0 && c.variant == "readonly" {
				flags = []string{"-r"}
			}
			if len(assignments) == 0 && len(flags) > 0 && len(flags[0]) >= 2 && justifyBit(flags[0][1]) != 0 {
				c.inline = func() { m.listAttribute(flags[0][:2]); m.status = 0 }
				break
			}
			if len(assignments) == 0 && len(flags) == 1 && len(flags[0]) == 2 && strings.ContainsAny(flags[0], "lurH") {
				c.inline = func() { m.listAttribute(flags[0]); m.status = 0 }
				break
			}
			if c.tied && len(assignments) == 0 {
				c.inline = func() { m.listTies(false); m.status = 0 }
				break
			}
			c.declaration = len(assignments) > 0
		default:
			return errors.New("unsupported native statement, use rlsh zsh for compatibility")
		}
		// A numeric command prefix can itself change a variable. Expand
		// arguments before those writes and isolate them for external commands.
		expandedArgs := false
		expandArgs := func() error {
			expandedArgs = true
			// An arithmetic error in a command word inherits the last substitution
			// status from its arguments, excluding prefixes and previous stages.
			argConfig := *cfg
			argConfig.CmdSubst = func(w io.Writer, sub *syntax.CmdSubst) error {
				err := cfg.CmdSubst(w, sub)
				argumentStatus = subStatus
				return err
			}
			cfg := &argConfig
			var e error
			preceding = env
			if len(args) > 0 && (args[0].Lit() == "integer" || args[0].Lit() == "float" || listed("export local readonly typeset declare", args[0].Lit())) {
				numeric := args[0].Lit() == "integer" || args[0].Lit() == "float"
				// Declaration values do not undergo pathname expansion.
				for i, arg := range args {
					if numeric && i > 0 {
						// Remove source escapes before expansion and use the same
						// quoted parts to distinguish literal math from data.
						arg = literalEscapes(arg)
						c.numericWords = append(c.numericWords, arg)
					}
					value, err := arrayLiteral(cfg, arg)
					if err != nil {
						return err
					}
					c.argv = append(c.argv, value)
				}
			} else if args != nil {
				c.argv, e = m.commandFields(cfg, args, &c)
				if e == nil && len(c.argv) == 0 && len(assignments) == 0 {
					c.argv = []string{":"}
				}
			}
			if e != nil {
				return e
			}
			if len(args) > 0 && len(c.argv) == 0 && len(assignments) == 0 {
				return errors.New("empty command")
			}
			argumentStatus = 0
			return nil
		}
		isolateExternal := func() {
			if len(c.argv) > 0 && env.stageWrites == nil {
				name := c.argv[0]
				external := !m.hasBuiltin(name) && name != "exec" && !m.hasFunction(name)
				if name == "command" && !m.hasFunction(name) {
					args, mode, _ := commandOptions(c.argv[1:])
					external = mode == 0 && len(args) > 0
				}
				if c.anonymous == nil && external {
					isolate()
				}
			}

		}
		// Earlier assignments in the same list are visible to later ones,
		// but command arguments still expand against the original environment.
		values := *cfg
		local := env
		stage := func(w declItem) {
			if len(assignments) > 1 && c.variant == "" {
				if w.assoc != nil && m.optionParameter(w.name) {
					// The write holds only changed keys. Rebuild aliases, flags
					// and the full table from the private option snapshot.
					for _, k := range w.order.Keys {
						local.opts.setOptionValue(k, w.assoc[k])
					}
					local.allowUnmatched = local.opts.allowUnmatched
					configureExpansionOptions(&values, local.opts)
				} else {
					if local.staged == nil {
						local.staged = make(map[string]declItem)
					}
					local.staged[w.name] = w
				}
				values.Env = local
				preceding = local
			}
		}
		for pos, a := range assignments {
			posIndex := -1
			if c.variant == "" && a.Name != nil && startsWithDigit(a.Name.Value) {
				idx, err := positionIndex(a.Name.Value)
				if err != nil {
					return err
				}
				posIndex = idx
				if c.positions == nil {
					c.positions = new(positionals)
				}
				if a.Array != nil {
					if idx == 0 {
						return declarationError{"", "0: attempt to assign array value to non-array"}
					}
					rhs := *a
					rhs.Append = false
					items, err := arrayAssignment(&values, &rhs, src)
					if err != nil {
						return err
					}
					if err := c.positions.update(&local, idx, items, a.Append); err != nil {
						return err
					}
					values.Env = local
					preceding = local
					continue
				}
			}
			if c.tied && pos >= 2 && a.Name != nil {
				c.decls = append(c.decls, declItem{name: a.Name.Value, naked: a.Naked})
				continue
			}
			if a.Name != nil && c.variant != "" && a.Index != nil {
				it, err := prepareElement(&values, a, src, expanded[a])
				if err != nil {
					return err
				}
				c.decls = append(c.decls, it)
				continue
			}
			if a.Name != nil && c.variant != "" {
				key := a.Name.Value
				if a.Append {
					key += "+"
				}
				if specialInteger(a.Name.Value) && a.Array != nil && a.Index == nil {
					message := a.Name.Value + ": can't assign array value to non-array"
					if !c.integer && c.floatMode == 0 {
						message += " special"
					}
					return declarationError{c.variant, message}
				}
				if (c.integer && a.Array != nil) || ((c.indexed || c.associative) && !a.Naked && a.Array == nil) {
					return declarationError{c.variant, key + ": inconsistent type for assignment"}
				}
				if !namePattern.MatchString(key) {
					return invalidDeclaration(c.variant, key)
				}
			}
			if a.Name != nil && c.variant != "" && (c.indexed || c.associative || a.Array != nil) {
				if c.integer || a.Index != nil || a.Append || (!a.Naked && a.Array == nil) {
					return errors.New("use local or typeset with -a or -A and NAME or NAME=(values)")
				}
				// Without an explicit type, a list updates an existing map
				// unless a new local will shadow the outer parameter.
				_, isLocal := m.frameLocal(a.Name.Value)
				keepMap := !c.indexed && a.Array != nil && m.assoc[a.Name.Value] != nil && (isLocal || !m.scopedDeclaration(c.variant, c.declOptions))
				if c.associative || keepMap {
					var order assocOrder
					pairs, err := assocAssignment(&values, a, src, &order)
					if err == errMissingPair {
						return declarationError{"", "bad set of key/value pairs for associative array"}
					}
					if err != nil {
						return err
					}
					c.decls = append(c.decls, declItem{name: a.Name.Value, assoc: pairs, order: order, naked: a.Naked})
					continue
				}
				var list []string
				if a.Array != nil {
					var err error
					list, err = arrayAssignment(&values, a, src)
					if err != nil {
						return err
					}
				}
				c.decls = append(c.decls, declItem{name: a.Name.Value, indexed: true, list: list, naked: a.Naked})
				continue
			}
			if a.Name != nil && m.aliasParameter(a.Name.Value) && a.Index == nil && a.Array == nil && len(args) == 0 {
				return declarationError{"", a.Name.Value + ": attempt to set slice of associative array"}
			}
			// Numeric subscripts select the parameter itself. Keep the
			// usual arithmetic conversion, base, and display precision.
			numericIndex := a.Name != nil && a.Index != nil && m.numericParameter(a.Name.Value) && local.rawVariable(a.Name.Value).Kind == expand.String
			if numericIndex {
				if err := m.checkWritable(a.Name.Value); err != nil {
					return err
				}
				numericIndex = a.Array == nil
			}
			if !numericIndex && a.Name != nil && (a.Index != nil || a.Array != nil || a.Append && (local.rawVariable(a.Name.Value).Kind == expand.Indexed || local.rawVariable(a.Name.Value).Kind == expand.Associative)) {
				if _, ok := st.Cmd.(*syntax.CallExpr); !ok || len(args) != 0 && (m.aliasParameter(a.Name.Value) || m.optionParameter(a.Name.Value) || a.Name.Value == "commands" || a.Name.Value == "argv") {
					return errors.New("use a standalone array assignment")
				}
				if a.Index != nil && a.Array == nil && !isIntegerKind(m.types[a.Name.Value]) {
					if old := local.rawVariable(a.Name.Value); old.Kind == expand.String && old.IsSet() {
						target := *a
						index, indexErr := escapedWriteIndex(a, src)
						if indexErr != nil {
							return indexErr
						}
						target.Index = index
						v, err := scalarAssignment(&values, &target, old.Str)
						if err != nil {
							return err
						}
						if a.Name.Value == "USERNAME" {
							v = processUsername()
						}
						item := declItem{name: a.Name.Value, value: v}
						if len(args) == 0 {
							c.env = append(c.env, a.Name.Value+"="+v)
						} else {
							c.arrayWrites = append(c.arrayWrites, arrayWrite{declItem: item, before: len(c.env), element: true})
						}
						stage(item)
						continue
					}
				}
				w, err := m.prepareArrayWrite(&values, a, src)
				if err != nil {
					return err
				}
				w.before = len(c.env)
				c.arrayWrites = append(c.arrayWrites, w)
				stage(w.declItem)
				c.declaration = true
				continue
			}
			if a.Name == nil {
				return errors.New("use NAME=value")
			}
			v := expanded[a]
			if c.variant != "" && a.Naked {
				c.decls = append(c.decls, declItem{name: a.Name.Value, naked: true})
				continue
			}
			if a.Value != nil {
				val, e := assignmentLiteral(&values, a.Value)
				if e != nil {
					return e
				}
				v = val
			}
			if numericIndex {
				target := *a
				index, indexErr := escapedWriteIndex(a, src)
				if indexErr != nil {
					return indexErr
				}
				target.Index = index
				if err := checkNumericIndex(&values, &target); err != nil {
					return err
				}
			}
			var update syntax.ArithmExpr
			var number formatValue
			var base int
			if kind := m.types[a.Name.Value]; c.variant == "" && (isFloatKind(kind) || isIntegerKind(kind)) {
				update = assignmentUpdate(a.Value, v)
				if update != nil {
					var err error
					if len(args) > 0 && !expandedArgs {
						if err = expandArgs(); err != nil {
							return err
						}
						isolateExternal()
						local.stageWrites = env.stageWrites
					}
					arithmeticLocal := local
					arithmeticLocal.pendingScalars = c.env
					number, base, err = m.assignmentNumber(arithmeticLocal, update)
					if err != nil && err.Error() == errExpansionDivision.Error() {
						return errExpansionDivision
					}
					if err != nil {
						return err
					}
				}
			}
			if c.variant == "" && isFloatKind(m.types[a.Name.Value]) {
				f := number.number()
				if update == nil {
					var err error
					f, err = m.floatValue(v)
					if err != nil {
						return err
					}
				}
				if a.Append {
					prev, err := m.floatValue(local.rawVariable(a.Name.Value).Str)
					if err != nil {
						return err
					}
					f += prev
				}
				v = rawFloat(f)
			} else if c.variant == "" && isIntegerKind(m.types[a.Name.Value]) {
				n := number.integer()
				if update == nil {
					var err error
					n, base, err = parseIntegerValue(local, v, true)
					if err != nil {
						return err
					}
				}
				if a.Append {
					old := values.Env.Get(a.Name.Value)
					prev, err := integerNumber(old.Str)
					if !old.IsSet() && dimension(a.Name.Value) && !m.attributes[a.Name.Value].Plain {
						prev, err = m.attributes[a.Name.Value].LastDimension, nil
					}
					if err != nil {
						return err
					}
					n += prev
				}
				key := a.Name.Value
				if fixed := integerBase(m.types[key]); fixed != 0 {
					base = fixed
				} else if fixed := c.integerBases[key]; fixed != 0 {
					base = fixed
				} else if base != 0 {
					if c.integerBases == nil {
						c.integerBases = make(map[string]int)
					}
					c.integerBases[key] = base
				}
				v = formatInteger(n, base)
			} else if a.Append {
				old := local.rawVariable(a.Name.Value)
				if !old.IsSet() {
					// An unset spelling can still append to a live alias.
					for _, peer := range sharedScalarNames(a.Name.Value) {
						if other := local.rawVariable(peer); other.IsSet() {
							old = other
							break
						}
					}
				}
				v = old.Str + v
			}
			// A command prefix can go straight to exec, and subsequent
			// assignments can see this value before setVar runs.
			if c.variant == "" && a.Name.Value == "USERNAME" {
				v = processUsername()
			}
			if c.variant != "" {
				c.decls = append(c.decls, declItem{name: a.Name.Value, value: v, literal: !a.Append && declarationLiteral(literalEscapes(a.Value), v)})
			}
			if posIndex >= 0 {
				if err := c.positions.update(&local, posIndex, []string{v}, false); err != nil {
					return err
				}
			} else {
				item := declItem{name: a.Name.Value, value: v}
				if numericIndex && len(args) > 0 {
					c.arrayWrites = append(c.arrayWrites, arrayWrite{declItem: item, before: len(c.env), element: true})
				} else {
					c.env = append(c.env, a.Name.Value+"="+v)
				}
				stage(item)
			}
			if c.variant == "" {
				// Declaration arguments all expand before any is assigned.
				local.assigned = append(env.assigned, c.env...)
				values.Env = local
				preceding = local
			}
		}
		var e error
		if !expandedArgs {
			if e = expandArgs(); e != nil {
				return e
			}
			if len(st.Redirs) > 0 {
				isolateExternal()
			}
		}
		preceding = env
		if _, simple := st.Cmd.(*syntax.CallExpr); simple && st == last && !s.Background {
			remember = true
			if len(c.argv) > 0 {
				lastArgument = c.argv[len(c.argv)-1]
				nestedText = listed("eval source .", c.argv[0])
				if listed("integer float", c.argv[0]) {
					lastArgument = c.argv[0]
					for _, arg := range c.argv[1:] {
						if strings.Contains(arg, "=") {
							break
						}
						lastArgument = arg
					}
				}
			} else {
				for _, a := range assignments {
					if a.Array != nil {
						remember = false
					}
				}
			}
		}
		redirectCfg := *cfg
		redirectEnv := env
		for _, r := range st.Redirs {
			fd := 1
			switch r.Op {
			case syntax.RdrIn, syntax.RdrInOut, syntax.DplIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
				fd = 0
			case syntax.RdrOut, syntax.ClbOut, syntax.RdrAll, syntax.AppAll, syntax.AppOut, syntax.DplOut:
			default:
				return errors.New("unsupported redirection")
			}
			var name string
			if r.N != nil {
				raw := r.N.Value
				if len(raw) > 2 && raw[0] == '{' && raw[len(raw)-1] == '}' && namePattern.MatchString(raw[1:len(raw)-1]) {
					name = raw[1 : len(raw)-1]
				} else {
					fd, e = strconv.Atoi(raw)
					if e != nil || fd < 0 || fd > 9 {
						return errors.New("unsupported fd")
					}
				}
			}
			var value string
			if r.Op == syntax.Hdoc || r.Op == syntax.DashHdoc {
				value, e = heredocBody(&redirectCfg, r, src)
			} else {
				value, e = arrayLiteral(&redirectCfg, literalEscapes(r.Word))
				if r.Op == syntax.WordHdoc {
					value += "\n"
				}
			}
			if e != nil {
				return e
			}
			rdr := redir{fd: fd, name: name, op: r.Op, value: value}
			if name != "" {
				if e := m.planDescriptor(&rdr, c.redirects); e != nil {
					return e
				}
				if rdr.fd < 0 {
					continue
				}
				if !rdr.closing() {
					// Later redirections on the same command can reference this
					// number. Publish the binding only once its open succeeds.
					redirectEnv.assigned = append(redirectEnv.assigned, name+"="+strconv.Itoa(rdr.fd))
					redirectCfg.Env = redirectEnv
				}
			}
			c.redirects = append(c.redirects, rdr)
		}
		for name := range env.stageWrites {
			if v, ok := os.LookupEnv(name); ok {
				c.env = append(c.env, name+"="+v)
			}
		}
		if s.Background || m.tty {
			var desc bytes.Buffer
			bare := *st
			bare.Background, bare.Coprocess = false, false
			if syntax.NewPrinter(syntax.SpaceRedirects(true)).Print(&desc, &bare) == nil {
				c.jobText = clean(desc.String())
			}
		}
		cmds = append(cmds, c)
		return nil
	}
	if e := add(s); e != nil {
		if argumentStatus > 0 && (arithmeticDiagnostic(e) || e == errBadFloatConstant || errors.Is(e, errExpansionDivision)) {
			m.failWithStatus("", e, argumentStatus)
		} else {
			m.fail(e)
		}
		return
	}
	// All words and redirects expand against the preceding command.
	// A function sees its argument on entry and restores it on return.
	// Eval and source leave the last command of the nested text visible.
	if remember {
		m.rememberArgument(lastArgument)
		if !nestedText {
			defer m.rememberArgument(lastArgument)
		}
	}
	for i := range cmds {
		c := &cmds[i]
		if c.inline != nil {
			continue
		}
		a := c.argv
		single := len(cmds) == 1 && !s.Background && len(c.redirects) == 0
		if p := c.positions; p != nil && len(a) > 0 {
			switch {
			case canInline && i == len(cmds)-1 && (m.hasBuiltin(a[0]) || m.hasFunction(a[0])):
				// $0 is temporary here, changes to argv survive a builtin.
				if p.zero != nil {
					saved := m.zero
					defer func() { m.zero = saved }()
				}
				p.apply(m)
			case p.zero != nil:
				c.env = append(c.env, "0="+*p.zero)
			}
		}
		if len(a) == 0 {
			if c.variant != "" && c.declaration {
				// Like integer, a foreground declaration at the tail of a
				// pipeline updates the calling shell under the stage redirects.
				c.env = nil
				c.inline = func() {
					if err := m.declare(c.variant, c.declOptions, c.decls); err == errDeclarationReported {
						m.status = 1
						m.checkFailure()
						return
					} else if err != nil {
						m.fail(err)
						return
					}
					if !m.interrupted {
						// A successful declaration returns its own status, even
						// when a command substitution in its value failed.
						m.status = 0
					}
				}
				if single {
					c.inline()
					return
				}
				continue
			}
			if !single {
				for _, pair := range c.env {
					k, _, _ := strings.Cut(pair, "=")
					if err := m.checkWritable(k); err != nil {
						m.fail(err)
						return
					}
				}
			}
			if len(c.env) == 0 && !c.declaration && c.positions == nil {
				m.fail(errors.New("use standalone assignments"))
				return
			}
			c.bareAssignment = len(cmds) > 1 && len(c.redirects) == 0
			c.hasSubstitution = hasSubstitution
			c.inline = func() {
				if c.positions != nil {
					c.positions.apply(m)
				}
				if err := m.commitAssignments(c); err != nil {
					m.fail(err)
					return
				}
				m.status = subStatus
			}
			if single {
				c.inline()
				// Plain scalar assignments set $? without running a pipeline.
				if onlyScalarAssignments(s) && m.status == subStatus {
					m.pipe = env.pipelineStatus()
				}
				return
			}
			continue
		}
		for _, w := range c.arrayWrites {
			if err := m.checkWritable(w.name); err != nil {
				m.fail(err)
				return
			}
		}
		for _, pair := range c.env {
			k, _, _ := strings.Cut(pair, "=")
			if err := m.checkWritable(k); err != nil {
				if m.hasBuiltin(a[0]) || m.hasFunction(a[0]) {
					m.fail(err)
				} else {
					m.reportCommandError("", err)
					m.status = 1
				}
				return
			}
		}
		for !m.disabledBuiltins["exec"] && (a[0] == "exec" || len(a) > 1 && !m.disabledBuiltins["builtin"] && a[0] == "builtin" && a[1] == "exec") {
			if a[0] == "builtin" {
				a = a[1:]
			}
			opts, words, err := parseExec(a[1:])
			if err != nil {
				m.fail(err)
				m.interrupted = true
				return
			}
			if len(words) == 0 {
				c.replace, c.execOpts = false, nil
				if len(c.redirects) == 0 || len(cmds) > 1 || s.Background {
					a = []string{":"}
					c.argv = a
				} else {
					a = []string{"exec"}
					c.argv = a
				}
				break
			}
			a, c.argv = words, words
			// Repeated exec prefixes accumulate flags. The last explicit
			// argv[0] takes precedence over login-shell spelling.
			if prev := c.execOpts; prev != nil {
				opts.clear = opts.clear || prev.clear
				opts.login = opts.login || prev.login
				if opts.name == nil {
					opts.name = prev.name
				}
			}
			c.execOpts = &opts
			c.execName = a[0]
			c.replace = !s.Background && i == len(cmds)-1
		}
		if single && c.replace {
			defer m.finishExec()
		}
		if len(a) == 1 && a[0] == "exec" && !m.disabledBuiltins["exec"] && len(c.redirects) > 0 && len(cmds) == 1 && !s.Background && len(c.env) == 0 {
			// Use the same ordered redirect plan as ordinary commands.
			// Install it only once every redirect has succeeded.
			if m.tty {
				targets := redirectTargets(c.redirects)
				widgetInput := m.editing != nil && m.editing.completion != nil &&
					len(c.redirects) == 1 && c.redirects[0].op == syntax.RdrIn
				if targets[0] && !widgetInput || targets[1] || targets[2] {
					m.fail(errors.New("exec: persistent terminal redirection unavailable"))
					return
				}
			}
			c.splitElements()
			c.persist = true
			continue
		}
		if prefix, ok := m.aliases[a[0]]; c.anonymous == nil && ok && !m.disabledAliases[a[0]] && !m.extra.noAliases && !m.suppressAliases {
			a = append(append([]string{}, prefix...), a[1:]...)
			c.argv = a
		}
		forceBuiltin := false
		if a[0] == "builtin" && !m.disabledBuiltins["builtin"] {
			a = a[1:]
			if len(a) == 0 {
				a = []string{":"}
			} else if !m.hasBuiltin(a[0]) {
				m.fail(fmt.Errorf("no such builtin: %s", a[0]))
				return
			}
			c.argv = a
			forceBuiltin = true
		}
		// A disabled builtin can still resolve to a function or an executable.
		if m.disabledBuiltins[a[0]] || m.removedBuiltin(a[0]) {
			if !m.hasFunction(a[0]) && c.anonymous == nil {
				continue
			}
			goto functionLookup
		}
		if a[0] == "command" {
			args, mode, system := commandOptions(a[1:])
			if mode == 0 {
				if len(args) == 0 {
					m.status = 0
					return
				}
				c.argv = args
				c.execName = args[0]
				c.defaultPath = system
				// Carry the original argv[0] through lookup and redirect
				// helpers. Only an explicit exec sets c.replace.
				if c.execOpts == nil {
					c.execOpts = &execOptions{}
				}
				continue
			}
		}
		if canInline && i == len(cmds)-1 && len(c.arrayWrites) > 0 && (m.hasBuiltin(a[0]) || m.hasFunction(a[0]) || c.anonymous != nil) {
			c.splitElements()
			if single {
				if err := m.commitElements(c); err != nil {
					m.fail(err)
					return
				}
			}
		}
		if canInline && i == len(cmds)-1 && (a[0] == "read" || a[0] == "getln") {
			var files [descriptorLimit]*os.File
			c.readFiles = &files
			c.inline = func() {
				if err := m.readLine(cfg, a, c.env, files); err != nil {
					switch err.(type) {
					case invalidReadName, invalidScalarIndex:
						m.interrupted = true
						m.fail(err)
					default:
						m.failCommand(a[0], err)
					}
				}
			}
			continue
		}
		switch a[0] {
		case "float", "integer", "unset", "functions", "unfunction", "whence", "which", "where", "umask", "type", "command", "alias", "unalias", "read", "getln", "setopt", "unsetopt":
			if canInline && i == len(cmds)-1 {
				c.inline = func() {
					if a[0] == "unset" {
						m.status = m.unsetCommand(cfg, a[1:])
					} else if a[0] == "functions" || a[0] == "unfunction" {
						m.status = m.functionCommand(a[0], a[1:])
					} else if a[0] == "integer" || a[0] == "float" {
						m.status = 0
						if err := m.declareNumeric(a[0], a[1:], c.numericWords); err != nil {
							m.failCommand(a[0], err)
						}
					} else if a[0] == "umask" || a[0] == "setopt" || a[0] == "unsetopt" {
						if err := m.builtin(a, env.pipeline); err != nil {
							m.failCommand(a[0], err)
						}
					} else if a[0] == "alias" || a[0] == "unalias" {
						m.status = 0
						if err := m.aliasCommand(a); err != nil {
							m.failCommand(a[0], err)
						}
					} else {
						m.withCommandPrefix(c.env, c.integerBases, c.arrayWrites, false, func() { m.status = m.whence(a) })
					}
				}
			} else {
				var program bytes.Buffer
				if err := m.childOptions(&program); err != nil {
					m.fail(err)
					return
				}
				start := program.Len()
				// With builtin disabled the caller cannot have forced a builtin.
				if m.disabledBuiltins["builtin"] {
					program.WriteString(`"$0" "$@"`)
				} else {
					program.WriteString(`builtin "$0" "$@"`)
				}
				c.env = append(c.env, m.shellVarsEnv()...)
				c.internalChild = true
				c.argv = m.childCommand(&program, start, a[0], a[1:])
			}
			continue
		}
	functionLookup:
		if _, lazy := m.lazy[a[0]]; !forceBuiltin && !m.disabledFunctions[a[0]] && lazy && m.procedures[a[0]] == nil && (single || canInline && i == len(cmds)-1) {
			if err := m.loadFunction(a[0]); err != nil {
				m.fail(err)
				return
			}
		}
		if _, lazy := m.lazy[a[0]]; !forceBuiltin && (c.anonymous != nil || !m.disabledFunctions[a[0]] && (lazy || m.procedures[a[0]] != nil)) {
			body := m.procedures[a[0]]
			if c.anonymous != nil {
				body = c.anonymous
				a[0] = "(anon)"
			}
			prefix := c.env
			if single {
				m.pipe = env.pipeline
				m.withCommandPrefix(prefix, c.integerBases, c.arrayWrites, true, func() {
					m.callWithPipes(c.processPipes, body, a, src, scratch)
				})
				m.pipe = nil
				return
			}
			if canInline && i == len(cmds)-1 {
				c.env = nil
				c.inline = func() {
					m.withCommandPrefix(prefix, c.integerBases, c.arrayWrites, true, func() {
						m.callWithPipes(c.processPipes, body, a, src, nil)
					})
				}
				continue
			}
			// Use the normal stage plumbing for pipes, signals and status.
			// Even the function name travels as data, outside the program.
			var program bytes.Buffer
			if err := m.childOptions(&program); err != nil {
				m.fail(err)
				return
			}
			start := program.Len()
			// Keep the caller’s $0 for NO_FUNCTION_ARG_ZERO. The function
			// name travels as the first positional word, without reparsing.
			program.WriteString(`"$@"`)
			if !m.snapshotPrefix(c, true) {
				return
			}
			c.internalChild = true
			c.argv = m.childWithHeader(&program, start, m.zero, a, "@line:"+strconv.Itoa(m.sourceLine)+"\n")
			continue
		}
		if f, ok := m.functions[a[0]]; ok && !forceBuiltin && !m.disabledFunctions[a[0]] {
			if len(f.params) != len(a)-1 {
				m.fail(errors.New("wrong number of arguments"))
				return
			}
			// Native stages see shell-only scalars; parameters are exported.
			c.env = append(c.env, m.shellVarsEnv()...)
			for i, k := range f.params {
				c.env = append(c.env, k+"="+a[i+1])
			}
			c.argv = append(m.nativeCommand(), "-c", f.body)
			continue
		}
		if a[0] == "micromamba" && len(a) > 1 && (a[1] == "activate" || a[1] == "deactivate" || a[1] == "reactivate") && os.Getenv("MAMBA_EXE") != "" {
			if !single || len(c.env) > 0 {
				m.fail(errors.New("activation requires standalone foreground command"))
				return
			}
			m.status = 0
			if err := m.activate(a[1:]); err != nil {
				m.fail(err)
			}
			return
		}
		if canInline && i == len(cmds)-1 && (a[0] == "printf" || a[0] == "let" || assignsPrint(a)) && (!single || len(c.env) > 0 || len(c.arrayWrites) > 0) {
			prefix := c.env
			c.env = nil
			c.inline = func() {
				if len(c.arrayWrites) == 0 {
					m.status = m.runInlineBuiltin(a, prefix)
					return
				}
				m.withCommandPrefix(prefix, c.integerBases, c.arrayWrites, false, func() { m.status = m.runInlineBuiltin(a, nil) })
			}
			continue
		}
		if single && len(c.env) == 0 {
			// Zsh reports a buffered stdout failure after a builtin, without
			// changing its exit status. It clears when stdout is reopened.
			if m.hasBuiltin(a[0]) || a[0] == "echo" || a[0] == "print" {
				defer func() {
					if m.stdoutFailed && os.Stdout == nil {
						m.reportCommandError("", errors.New("write error: bad file descriptor"))
					}
				}()
			}
			switch a[0] {
			case "print", "echo", "printf":
				m.status = m.runPrint(a, m.printContext(a))
				return
			case "true":
				m.status = 0
				return
			case "false":
				m.status = 1
				return
			}
		}
		if a[0] == "pwd" {
			dir, err := m.workingDirectory(a[1:])
			if err != nil {
				m.fail(err)
				return
			}
			if single {
				fmt.Println(dir)
				m.status = 0
				return
			}
			c.argv = []string{m.exe, "native", printStage, "print", "-r", "--", dir}
			c.env, c.arrayWrites = nil, nil
			continue
		}
		// A builtin prefix restores RANDOM in this shell. External commands
		// receive the exported draw without advancing the parent.
		for j, pair := range c.env {
			if value, ok := strings.CutPrefix(pair, "RANDOM="); ok {
				if len(cmds) == 1 && !s.Background && (m.hasBuiltin(a[0]) || a[0] == "print" || a[0] == "echo" || a[0] == ":") {
					m.random.seed(uint32(m.random.next()))
				}
				var child shellRandom
				n, _ := integerNumber(value)
				child.seed(uint32(n))
				c.env[j] = "RANDOM=" + strconv.Itoa(child.next())
			}
		}
		// These builtins use child execution for redirected commands,
		// but their named descriptor bindings belong to the caller.
		if a[0] == ":" || a[0] == "true" || a[0] == "false" || a[0] == "pwd" {
			c.bindFD = true
		}
		if a[0] == ":" {
			// Run through the normal child redirection path.
			c.argv = []string{m.exe, "-c", "true"}
			continue
		}
		if a[0] == "work" {
			a = a[1:]
			if len(a) == 0 {
				a = []string{"help"}
			}
			switch a[0] {
			case "jobs", "recover", "inspect", "on":
				c.argv = append([]string{m.exe, "linked", m.goal, m.runRef}, a...)
				continue
			case "status", "next", "stop", "reopen", "plan", "limits", "advance", "timeline", "view", "verify":
				if m.goal == "" {
					m.fail(errors.New("select a goal first"))
					return
				}
				c.argv = append([]string{m.exe, a[0], m.goal}, a[1:]...)
				continue
			case "goal", "resume", "again", "budget", "brief", "compare", "json", "packet", "save", "agent":
			default:
				c.argv = append([]string{m.exe}, a...)
				continue
			}
		} else if a[0] == "compare" && (m.goal == "" || len(c.env) > 0) {
			continue
		} else if a[0] == "resume" || a[0] == "save" || a[0] == "packet" || a[0] == "json" {
			continue
		}
		switch a[0] {
		case "dirs":
			options, err := parseDirs(a[1:])
			if err != nil {
				m.failCommand(a[0], err)
				return
			}
			if !options.clear && len(options.entries) == 0 {
				result, err := m.formatDirs(options)
				if err != nil {
					m.fail(err)
					return
				}
				if single {
					fmt.Println(result)
					m.status = 0
					return
				}
				c.argv = []string{m.exe, "native", printStage, "print", "-r", "--", result}
				c.env, c.arrayWrites = nil, nil
				continue
			}
			fallthrough
		case "hash", "unhash", "rehash", "wait", "jobs", "disown", "kill", "trap", "cd", "chdir", "pushd", "popd":
			if (a[0] == "trap" || a[0] == "wait" || a[0] == "jobs" || a[0] == "disown" || a[0] == "kill") && (!canInline || i != len(cmds)-1) {
				line := m.sourceLine
				if m.tty {
					line = 0
				}
				c.argv = append([]string{m.exe, "native", "--job-stage", m.sourceName, strconv.Itoa(line)}, a...)
				c.env, c.arrayWrites = nil, nil
				continue
			}
			fallthrough
		case "let", "export", "private", "local", "readonly", "typeset", "declare", "[", "test", "autoload", "emulate", "source", ".", "eval", "return", "break", "continue", "shift", "getopts", "zparseopts", "zstyle", "zmodload", "log", "sched", "fc", "history", "r", "echoti", "echotc", "bindkey", "zle", "vared", "compctl", "compcall", "compadd", "compset", "comptags", "comptry", "compfiles", "compquote", "comparguments", "compvalues", "compgroups", "compdescribe", "zformat", "zregexparse", "zcompile", "set", "exit", "bye", "logout", "times", "enable", "disable", "suspend", "ttyctl", "ulimit", "limit", "unlimit", "pushln":
			if !canInline || i != len(cmds)-1 {
				var program bytes.Buffer
				if err := m.childOptions(&program); err != nil {
					m.fail(err)
					return
				}
				if !m.snapshotPrefix(c, false) {
					return
				}
				// Pass words as data. Reprinting the statement here would
				// repeat substitutions and could change quoting.
				line := m.sourceLine
				if m.tty {
					line = 0
				}
				header := "@builtin:" + strconv.Itoa(len(a)) + "\n@line:" + strconv.Itoa(max(0, line)) + "\n"
				words := append(a[:len(a):len(a)], m.args...)
				c.internalChild = true
				c.argv = m.childWithHeader(&program, program.Len(), m.zero, words, header)
				continue
			}
			prefix := c.env
			c.env = nil
			c.inline = func() {
				m.withCommandPrefix(prefix, c.integerBases, c.arrayWrites, false, func() {
					if err := m.builtinWords(a, env.pipeline, c.numericWords); err != nil {
						m.failCommand(a[0], err)
					}
				})
			}
			if single {
				c.inline()
				return
			}
			continue
		case "path-unique", "bind", "goal", "resume", "again", "fg", "bg":
			if !single || len(c.env) > 0 {
				m.fail(errors.New("stateful command must run alone in foreground"))
				return
			}
			if e := m.builtin(a, env.pipeline); e != nil {
				m.failCommand(a[0], e)
			}
			return
		case "agent":
			c.argv = append([]string{m.exe, "linked", m.goal, m.runRef}, a...)
		case "cap":
			c.argv = append([]string{m.exe}, a...)
		case "flow":
			c.argv = append([]string{filepath.Join(filepath.Dir(m.exe), "relay-sh")}, a[1:]...)
		case "budget", "brief", "compare", "json", "packet", "save":
			if m.goal == "" {
				m.fail(errors.New("select a goal first"))
				return
			}
			c.argv = append([]string{m.exe, a[0], m.goal}, a[1:]...)
		case "print", "echo", "printf":
			c.printBuiltin = true
			c.printStdout = a[0] != "print"
			c.argv = []string{m.exe, "native", printStage, a[0]}
			context := m.printContext(a)
			var words []string
			if a[0] == "printf" {
				words = a[1:]
			} else if a[0] == "print" {
				opt, w, err := parsePrint(a[1:])
				c.printStdout = err == nil && opt.fd == 1 && !opt.coprocess
				if opt.format != nil {
					words = w
				}
			}
			// A redirected print or pipeline stage reports its own errors.
			// Keep the caller's location even without format operands.
			if context == nil && (words != nil || a[0] == "printf" || a[0] == "print" && len(a) > 1 && strings.HasPrefix(a[1], "-")) {
				context = &promptContext{Source: m.sourceName}
				if !m.tty {
					context.Line = m.sourceLine
				}
			}
			if context != nil {
				context.Unnamed = m.stdinScript && m.sourceName == ""
			}
			if words != nil {
				context.Operands = m.formatOperands(words, c.env...)
				for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
					v, _ := m.lookupVar(key)
					for _, pair := range c.env {
						if val, ok := strings.CutPrefix(pair, key+"="); ok {
							v = val
						}
					}
					context.Operands = append(context.Operands, key+"="+v)
				}
			}
			c.env, c.arrayWrites = nil, nil
			if context != nil {
				data, err := json.Marshal(context)
				if err != nil {
					m.fail(err)
					return
				}
				c.argv[2] = promptStage
				c.argv = append(c.argv, string(data))
			}
			c.argv = append(c.argv[:2], encodePrintArgs(c.argv[2:], a[1:])...)

		}
	}
	if s.Background && !m.tty {
		var desc bytes.Buffer
		bare := *s
		bare.Background, bare.Coprocess = false, false
		if syntax.NewPrinter(syntax.SpaceRedirects(true)).Print(&desc, &bare) == nil {
			src = desc.String()
		}
	}
	// Only the target program receives exec options. Internal builtin
	// stages need their own argv and the shell environment.
	for i := range cmds {
		c := &cmds[i]
		if c.inline == nil && len(c.arrayWrites) > 0 {
			m.arrayPrefixEnv(c)
		}
		if c.execOpts != nil && c.argv[0] != c.execName {
			c.execOpts = nil
		}
	}
	processPipes = nil // spawn owns pipe cleanup, including background jobs
	m.status = m.spawn(cmds, s.Background, s.Coprocess, src, scratch)
	scratch = nil
}

// A subscript changes the existing binding for a foreground builtin or
// function. A whole assignment anywhere in the prefix makes that name
// temporary instead. Keep child stages on the ordinary snapshot path.
func (c *command) splitElements() {
	temporary := make(map[string]bool)
	for _, pair := range c.env {
		k, _, _ := strings.Cut(pair, "=")
		temporary[k] = true
	}
	for _, w := range c.arrayWrites {
		if !w.element {
			temporary[w.name] = true
		}
	}
	kept := c.arrayWrites[:0]
	for _, w := range c.arrayWrites {
		if temporary[w.name] {
			kept = append(kept, w)
		} else {
			c.elements = append(c.elements, w)
		}
	}
	c.arrayWrites = kept
}

func (m *machine) commitElements(c *command) error {
	for _, w := range c.elements {
		if err := m.commitArray(w); err != nil {
			return err
		}
	}
	c.elements = nil
	return nil
}

// Merge temporary arrays into an external command's environment in
// assignment order. A later scalar may export the same name again.
// A tied array also updates its exported peer before command lookup.
func (m *machine) arrayPrefixEnv(c *command) {
	prefix := c.env
	c.env = nil
	start := 0
	for _, w := range c.arrayWrites {
		c.env = append(c.env, prefix[start:w.before]...)
		start = w.before
		if !w.indexed && w.assoc == nil {
			// Updating a substring preserves the scalar's export flag.
			_, exported := os.LookupEnv(w.name)
			for _, pair := range c.env {
				if strings.HasPrefix(pair, w.name+"=") {
					exported = true
				}
			}
			if exported {
				c.env = append(c.env, w.name+"="+w.value)
			}
			continue
		}
		c.unexport = append(c.unexport, w.name)
		kept := c.env[:0]
		scalar := m.tiedScalar(w.name)
		_, exported := os.LookupEnv(scalar)
		for _, pair := range c.env {
			key, _, _ := strings.Cut(pair, "=")
			if key == w.name {
				continue
			}
			if key == scalar {
				exported = true
			}
			kept = append(kept, pair)
		}
		c.env = kept
		if scalar != "" && exported && m.visiblePeer(w.name) == scalar {
			sep := ":"
			if t, ok := m.ties[w.name]; ok {
				sep = t.Sep
			}
			list := w.list
			if m.unique[w.name] {
				list = uniqueValues(list)
			}
			c.env = append(c.env, scalar+"="+strings.Join(list, sep))
		}
	}
	c.env = append(c.env, prefix[start:]...)
}

func (m *machine) snapshotPrefix(c *command, export bool) bool {
	prefix := c.env
	// Snapshot the converted exports and corresponding raw values
	// together, before unwinding the parent for the next stage.
	ready := false
	m.withCommandPrefix(prefix, c.integerBases, c.arrayWrites, export, func() {
		c.env = nil
		capture := func(k string) {
			if scalar := m.tiedScalar(k); scalar != "" {
				k = scalar
			}
			if v, ok := os.LookupEnv(k); ok {
				c.env = append(c.env, k+"="+v)
			}
		}
		for _, pair := range prefix {
			k, _, _ := strings.Cut(pair, "=")
			capture(k)
		}
		for _, w := range c.arrayWrites {
			c.unexport = append(c.unexport, w.name)
			capture(w.name)
		}
		c.arrayWrites = nil
		c.env = append(c.env, m.shellVarsEnv()...)
		ready = true
	})
	return ready
}

// The times builtin truncates fractional seconds to whole hundredths.
func cpuTime(t syscall.Timeval) string {
	return fmt.Sprintf("%dm%d.%02ds", t.Sec/60, t.Sec%60, t.Usec/10000)
}

func (m *machine) builtin(a, previousPipe []string) error {
	return m.builtinWords(a, previousPipe, nil)
}

func (m *machine) builtinWords(a, previousPipe []string, words []*syntax.Word) error {
	prev := m.status
	m.status = 0
	if mod := builtinModule[a[0]]; mod != "" {
		m.modules().load(mod)["b:"+a[0]] = true
		if mod == "zsh/computil" {
			if len(a) > 1 && a[1] == "--" {
				a = append([]string{a[0]}, a[2:]...)
			}
			if len(a) == 1 && a[0] != "comptry" || a[0] == "compdescribe" && len(a) < 4 {
				return fmt.Errorf("%s: not enough arguments", a[0])
			}
		}
	}
	switch a[0] {
	case "test", "[":
		m.runTest(a, previousPipe, prev)
	case "trap":
		m.status = m.trap(a[1:])
	case "source", ".", "eval":
		m.status, m.pipe = prev, previousPipe
		defer func() { m.pipe = nil }()
		return m.runBuiltinText(a)
	case "return":
		return m.returnFrom(a, prev)
	case "break", "continue":
		return m.jumpLoop(a)
	case "enable", "disable":
		m.status = m.changeAvailability(a)
	case "suspend":
		return m.suspend(a[1:])
	case "ttyctl":
		return m.ttyControl(a[1:])
	case "pushln":
		args := a[1:]
		if len(args) > 0 && args[0] == "--" {
			args = args[1:]
		}
		m.status = m.runPrint(append([]string{"print", "-z", "--"}, args...), nil)
	case "times":
		if len(a) > 1 && (len(a) != 2 || a[1] != "--") {
			return errors.New("too many arguments")
		}
		for _, who := range []int{syscall.RUSAGE_SELF, syscall.RUSAGE_CHILDREN} {
			var usage syscall.Rusage
			if err := syscall.Getrusage(who, &usage); err != nil {
				return err
			}
			fmt.Println(cpuTime(usage.Utime), cpuTime(usage.Stime))
		}
	case "exit", "bye", "logout":
		code, err := m.completionStatus(a, prev)
		if err != nil {
			return err
		}
		if a[0] == "logout" && !m.extra.login {
			// A rejected logout aborts a script without running EXIT traps.
			if !m.tty {
				m.done, m.interrupted, m.shellTrapRan = true, true, true
			}
			return errors.New("not login shell")
		}
		prev = code
		m.done = true
		m.status, m.pipe = prev, previousPipe
		if m.frame != nil && !m.shellTrapRan {
			// Function cleanup observes the builtin's success. Deliver
			// the requested exit code once we reach the shell.
			m.deferredExit = &prev
			m.status = 0
		} else {
			m.finishExitTrap()
		}
	case "fc", "history", "r":
		return m.historyCommand(a)
	case "log":
		return m.logUsers(a[1:])
	case "sched":
		m.modules().load("zsh/sched")["b:sched"] = true
		return m.sched(a[1:])
	case "zmodload":
		m.status = m.zmodload(a[1:])
	case "echoti", "echotc":
		return m.echoTerminal(a[0] == "echotc", a[1:])
	case "compset":
		return m.compset(a[1:])
	case "compfiles":
		return m.compfiles(a[1:])
	case "compgroups", "compdescribe":
		if m.editing == nil || m.editing.completion == nil {
			return fmt.Errorf("%s: can only be called from completion function", a[0])
		}
		c := m.editing.completion
		if a[0] == "compgroups" {
			c.reserveGroups(a[1:])
			return nil
		}
		return m.compdescribe(c, a[1:])
	case "compctl":
		return m.compctl(a[1:])
	case "compcall":
		return m.compcall(a[1:])
	case "compvalues":
		return m.compvalues(a[1:])
	case "comparguments":
		return m.comparguments(a[1:])
	case "compquote":
		return m.compquote(a[1:])
	case "comptags", "comptry":
		return m.completionTagCommand(a[0], a[1:])
	case "compadd":
		return m.compadd(a[1:])
	case "vared":
		return m.vared(a[1:])
	case "zle":
		return m.zle(a[1:])
	case "bindkey":
		return m.bindkey(a[1:])
	case "zcompile":
		m.status = m.zcompile(a[1:])
	case "zregexparse":
		m.status = m.zregexparse(a[1:])
	case "zformat":
		return m.zformat(a[1:])
	case "zstyle":
		if err := m.zstyle(a[1:]); err != nil {
			return fmt.Errorf("zstyle: %w", err)
		}
	case "getopts":
		return m.getopts(a[1:])
	case "zparseopts":
		if err := m.parseOptions(a[1:]); err != nil {
			return fmt.Errorf("zparseopts: %w", err)
		}
	case "shift":
		return m.shift(a[1:], previousPipe, prev)
	case "autoload":
		return m.autoload(a[1:])
	case "emulate":
		if err := m.emulate(a[1:]); err != nil {
			m.interrupted = true
			return err
		}
	case "umask":
		return m.umaskCommand(a[1:])
	case "setopt", "unsetopt":
		return m.optionCommand(a[0], a[1:])
	case "set":
		if len(a) > 1 && (a[1] == "-A" || a[1] == "+A") {
			return m.setArrayArgs(a[1:])
		}
		if err := m.setOptions(a[1:]); err != nil {
			// Never continue a script with a requested safety option missing.
			m.interrupted = true
			return err
		}
	case "hash", "unhash", "rehash":
		return m.hashBuiltin(a[0], a[1:])
	case "dirs":
		opt, err := parseDirs(a[1:])
		if err != nil {
			return err
		}
		return m.setArray("dirstack", opt.entries)
	case "cd", "chdir", "pushd", "popd":
		return m.changeDirectory(a[0], a[1:], prev, previousPipe)
	case "path-unique":
		if len(a) != 1 {
			return errors.New("use path-unique")
		}
		if val, ok := m.lookupVar("PATH"); ok {
			seen := make(map[string]bool)
			parts := strings.Split(val, ":")
			out := parts[:0]
			for _, p := range parts {
				if !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
			return m.assign("PATH", strings.Join(out, ":"), m.types["PATH"])
		}
	case "let":
		return m.let(a[1:])
	case "private", "export", "local", "readonly", "typeset", "declare":
		// With a command prefix these are ordinary arguments, not a
		// DeclClause. Never reparse expanded text as shell source.
		args := a[1:]
		var flags []string
		for len(args) > 0 && len(args[0]) > 1 && (args[0][0] == '-' || args[0][0] == '+') {
			flag := args[0]
			args = args[1:]
			if flag == "--" {
				break
			}
			if a[0] != "private" && strings.Trim(flag[1:], "gxrulU") != "" {
				return errors.New("unsupported declaration flag")
			}
			flags = append(flags, flag)
		}
		if a[0] == "private" && (len(args) == 0 || len(args) == 1 && (args[0] == "-" || args[0] == "+") || strings.Contains(strings.Join(flags, ""), "p")) {
			return m.inspectPrivate(flags, args)
		}
		opts, err := declFlags(a[0], flags)
		if err != nil {
			return err
		}
		if len(args) == 0 {
			return errors.New("expected a declaration name")
		}
		var items []declItem
		for i, arg := range args {
			k, v, assigned := strings.Cut(arg, "=")
			if !namePattern.MatchString(k) {
				return invalidDeclaration(a[0], k)
			}
			if assigned && (opts.indexed || opts.associative) {
				return declarationError{a[0], k + ": inconsistent type for assignment"}
			}
			item := declItem{name: k, value: v, naked: !assigned}
			if a[0] == "private" && assigned && len(words) == len(a)-1 {
				item.literal = declarationLiteral(words[len(words)-len(args)+i], arg)
			}
			if opts.associative {
				item.assoc = map[string]string{}
			} else if opts.indexed && !assigned {
				item.indexed = true
			}
			items = append(items, item)
		}
		return m.declare(a[0], opts, items)
	case "integer":
		return m.declareInteger(a[1:])
	case "float":
		return m.declareNumeric(a[0], a[1:], nil)
	case "bind":
		if len(a) != 3 {
			return errors.New("bind NAME:TYPE VALUE")
		}
		k, t, _ := strings.Cut(a[1], ":")
		if !namePattern.MatchString(k) || t == "" || isIntegerKind(t) || isFloatKind(t) {
			return errors.New("bind NAME:TYPE VALUE")
		}
		return m.assign(k, a[2], t)
	case "goal":
		if len(a) == 2 && a[1] == "-" {
			m.goal = ""
			return nil
		}
		if len(a) == 1 {
			a = []string{"list"}
		}
		s, e := m.self("", a...)
		if e != nil {
			return e
		}
		fmt.Println(s)
		if len(a) > 1 {
			m.goal = a[1]
		}
	case "resume":
		s, e := m.self("", append([]string{"linked", m.goal, m.runRef}, a...)...)
		if e != nil || !valid.MatchString(s) {
			return errors.New("resume failed")
		}
		m.goal = s
	case "again":
		if !m.tty || len(a) != 2 {
			return errors.New("again LABEL requires interactive mode")
		}
		s, e := m.self("", "recall", m.goal, a[1])
		if e != nil {
			return e
		}
		m.draft = ":" + a[1] + " " + clean(s)
	case "limit", "unlimit":
		m.status = m.limit(a[0], a[1:])
	case "ulimit":
		return m.ulimit(a[1:])
	case "kill":
		m.status = m.kill(a[1:])
	case "disown":
		m.status = m.disown(a[1:])
	case "wait":
		m.status = m.waitFor(a[1:])
	case "jobs":
		m.status = m.listJobs(a[1:])
	case "fg", "bg":
		if !m.tty {
			return errors.New("no job control in this shell")
		}
		return m.jobControl(a)
	}
	return nil
}
