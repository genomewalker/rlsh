// relay-shell provides a native runtime, Zsh compatibility and a local work journal.
package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

//go:embed interactive.zsh
var startup []byte

//go:embed manual.md
var manual string
var valid = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)

type Goal struct {
	Name   string `json:"name"`
	Intent string `json:"intent"`
	Budget int64  `json:"budget_ms,omitempty"`
}
type Attempt struct {
	Run      string `json:"run,omitempty"`
	ID       string `json:"id,omitempty"`
	At       string `json:"at"`
	Label    string `json:"label"`
	Dir      string `json:"cwd"`
	Command  string `json:"command"`
	Exit     int    `json:"exit"`
	Pipeline string `json:"pipeline"`
	Millis   int64  `json:"elapsed_ms"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if code, ok := err.(exitStatus); ok {
			os.Exit(int(code))
		}
		fmt.Fprintln(os.Stderr, "relay-shell:", clean(err.Error()))
		os.Exit(1)
	}
}
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
}
func private(dir string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !f.IsDir() || f.Mode().Perm()&0077 != 0 || f.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
		return fmt.Errorf("expected a private directory owned by you: %s", dir)
	}
	return nil
}
func atomic(path string, b []byte, create bool) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if create {
		return os.Link(f.Name(), path)
	}
	return os.Rename(f.Name(), path)
}
func zshPath(exe string) string {
	if _, err := os.Stat("/bin/zsh"); errors.Is(err, os.ErrNotExist) {
		return filepath.Join(filepath.Dir(exe), "relay-shell-zsh")
	}
	return "/bin/zsh"
}

// Hand the original argument vector to Zsh before touching the journal,
// ZDOTDIR, startup files, stdin or the working directory.
func execZsh(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	return syscall.Exec(zshPath(exe), append([]string{"zsh"}, args...), os.Environ())
}

func launch(root string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	zsh := zshPath(exe)
	dir := filepath.Join(root, fmt.Sprintf("zsh-%x", sha256.Sum256(startup))[:20])
	if err = private(dir); err != nil {
		return err
	}
	rc := filepath.Join(dir, ".zshrc")
	if b, _ := os.ReadFile(rc); !bytes.Equal(b, startup) {
		if err = atomic(rc, startup, false); err != nil {
			return err
		}
	}
	for k, v := range map[string]string{"ZDOTDIR": dir, "RELAY_SHELL_BIN": exe, "RELAY_SHELL_HOME": root} {
		if err = os.Setenv(k, v); err != nil {
			return err
		}
	}
	return syscall.Exec(zsh, []string{"zsh", "-d", "-i"}, os.Environ())
}

const help = `Relay Shell   ·   rlsh

  rlsh cap [-b BYTES] PROGRAM [ARG ...]    bounded output, combined streams
  rlsh --profile -c PROGRAM   native script with personal startup
  rlsh          native prompt or stdin   rlsh zsh   compatibility prompt
  rlsh --version         show native build and platform
  rlsh --zsh [ARG ...]   run Zsh with its own startup files and options
  rlsh -lc PROGRAM    load the native profile and set the login option
  rlsh -c 'program' [NAME ARG ...]   or   rlsh run FILE [ARG ...]
  rlsh [-feu] [-o OPTION] ./FILE [ARG ...]   or   rlsh -s [ARG ...]
  agent doctor | list | show ID | status ID | watch ID
  agent run KEY claude|codex|agy ACCOUNT MODEL   visible, read-only
  work on @TAB_UUID ABS_DIR 'query'   exact Relay tab and directory

  work manual                         full guide and walkthrough
  , files | sort bytes desc | take 5  structured query (flow help for syntax)

  goal build 'Keep the build fast'    create a goal, or select with goal build
  :base make test | tee test.log      run a line and save its command and status
  work status                         see the selected goal and latest verdict
  work next 'step'                    keep the next action locally
  work stop done 'reason' LABEL       accept evidence, or use blocked or stopped
  work verify REQUEST_ID accept|reject LABEL VERIFIER 'reason'
  work plan FILE                      freeze one local correction plan
  work limits                         inspect the plan, remaining limits and exits
  work advance DIGEST                 start the reviewed plan once
  work reopen                         allow new attempts after a stop
  budget 2s                           recheck all attempts against a time limit
  compare                             see each run and the change from the first
  again base                          put the latest base command back for editing
  brief | less                        inspect the evidence or pipe it to another tool
  work jobs                           list recorded Relay tab jobs
  work timeline [JOB_ID]              show dated history, optionally check a job
  work view [JOB_ID]                  open the same history in this Relay pane
  work recover JOB_ID                 check the same job without resubmitting
  work here                           inspect your Relay tab workspace
  work on HOST /dir 'files | count'   run a structured query through Relay
  work packet 'next step'             preview the agent handoff as JSON
  work save 'next step'               save to Chitta and verify the exact key
  work leftovers [--json]             review local scratch and linked checkouts
  work save --result REF 'next step'  include a result reference and decision
  work saved                          list local checkpoint references
  work export KEY > packet.json       write an agent-readable checkpoint
  work import KEY < packet.json       verify and cache a transferred packet
  work inspect KEY [HOST /dir]        read the checkpoint without applying it
  work resume KEY [HOST /dir]         select the goal, never replay commands
  work json                           stream one JSON object per attempt
  goal                                list saved goals     goal -   leave the goal

Tab completes. Ctrl-R searches. In Zsh, Right accepts a suggestion. Exit returns to your shell.
Only :label lines enter the journal. Ordinary history is separate. Omit secrets.`

func stateDir(home string) string { return filepath.Join(home, ".local", "state", "relay-shell") }

// Use the Go module version stamped at build time. Source archives
// without revision information are explicitly development builds.
func printVersion() {
	version := "(devel)"
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		version = info.Main.Version
	}
	fmt.Printf("rlsh %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
}

func showInfo(flag string) bool {
	switch flag {
	case "--version":
		printVersion()
	case "--help":
		fmt.Println(help)
	default:
		return false
	}
	return true
}

func run(args []string) error {
	if len(args) >= 2 && args[0] == "native" && args[1] == "--file-stage" {
		if len(args) < 4 {
			return exitStatus(2)
		}
		finish, err := fileStageCleanup(args[2])
		if err != nil {
			return err
		}
		defer finish()
		args = append([]string{"native"}, args[3:]...)
	}
	if len(args) >= 2 && args[0] == "native" {
		switch args[1] {
		case "--resource-stage":
			return runResourceStage(args[2:])
		case "--job-stage":
			return runJobStage(args[2:])
		case "--redirect-stage":
			return runRedirectStage(args[2:])
		case "--redirect-copy":
			return runRedirectCopy(args[2:])
		}
	}
	// A print pipeline stage has no persistent state. In particular, changing
	// HOME in a script must not create a new state directory for each print.
	if len(args) > 0 && args[0] == "native" && isPrintStage(args[1:]) {
		return native("", args[1:])
	}
	if len(args) > 0 && (args[0] == "--zsh" || args[0] == "zsh" && len(args) > 1) {
		return execZsh(args[1:])
	}
	if len(args) > 0 && args[0] == "cap" {
		return compact(args[1:])
	}
	if len(args) == 1 && (args[0] == "manual" || args[0] == "--manual") {
		fmt.Print(manual)
		return nil
	}
	// Informational requests need neither a writable HOME nor a journal.
	info := args
	if len(info) > 0 && info[0] == "native" {
		info = info[1:]
	}
	if len(info) > 0 && showInfo(info[0]) {
		return nil
	}
	if len(args) == 1 && args[0] == "help" {
		fmt.Println(help)
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil && (len(args) == 0 || shellInvocation(args[0]) || args[0] == "native" || args[0] == "run") {
		// Keep the journal rooted in the account directory even when
		// a native command starts with an explicitly empty HOME.
		if account, e := user.Current(); e == nil && filepath.IsAbs(account.HomeDir) {
			home, err = account.HomeDir, nil
		}
	}
	if len(args) >= 5 && args[0] == "native" && args[1] == "--state-home" && (args[3] == "--child" || args[3] == "-c") {
		if !filepath.IsAbs(args[2]) {
			return errors.New("absolute home required for shell state")
		}
		home, err = args[2], nil
		args = append(args[:1], args[3:]...)
	}
	if err != nil {
		return err
	}
	if len(args) > 0 && (args[0] == "leftovers" || args[0] == "_scratch-start" || args[0] == "_scratch-end") {
		return inventoryCommand(args)
	}
	root := stateDir(home)
	if err = private(root); err != nil {
		return err
	}
	if len(args) == 0 {
		return native(home, nil)
	}
	var link runLink
	if args[0] == "linked" {
		if len(args) < 4 {
			return errors.New("missing linked command")
		}
		link = runLink{args[1], args[2]}
		args = args[3:]
		if (link.Goal != "" && !valid.MatchString(link.Goal)) || (link.Run != "" && !keyPattern.MatchString(link.Run)) {
			return errors.New("invalid run link")
		}
		switch args[0] {
		case "jobs", "recover", "agent", "inspect", "resume", "on":
		default:
			return errors.New("invalid linked command")
		}
	}
	switch args[0] {
	case "jobs", "recover":
		return tabWork(root, link.Goal, args, relayCall)
	case "agent":
		return agent(root, args[1:], link)
	case "-c", "-lc", "run", "--profile":
		return native(home, args)
	case "native":
		return native(home, args[1:])
	case "zsh":
		if len(args) != 1 {
			return errors.New("use rlsh zsh")
		}
		return launch(root)
	case "import", "saved", "inspect", "resume", "export", "here", "on":
		return linkedBridge(root, args, link)
	}
	if shellInvocation(args[0]) {
		return native(home, args)
	}
	if args[0] == "list" && len(args) == 1 {
		files, err := os.ReadDir(root)
		if err != nil {
			return err
		}
		count := 0
		for _, f := range files {
			if strings.HasSuffix(f.Name(), ".json") {
				var g Goal
				if err = read(filepath.Join(root, f.Name()), &g); err != nil {
					return err
				}
				fmt.Printf("%-14s %s\n", clean(g.Name), clean(g.Intent))
				count++
			}
		}
		if count == 0 {
			fmt.Println("Start with   goal build 'Keep the build fast'")
		}
		return nil
	}
	if len(args) < 2 || !valid.MatchString(args[1]) {
		return errors.New("use a goal name of 1–63 letters, digits, dots, underscores or dashes, starting with a letter or digit")
	}
	op, name, rest := args[0], args[1], args[2:]
	meta := filepath.Join(root, name+".json")
	dir := filepath.Join(root, name+".runs")
	if op == "begin" || op == "verify" || op == "record" || op == "budget" || op == "stop" || op == "next" || op == "reopen" {
		if err = private(dir); err != nil {
			return err
		}
		lock, e := editLock(dir)
		if e != nil {
			return e
		}
		defer lock.Close()
	}
	var g Goal
	err = read(meta, &g)
	if op == "goal" && len(rest) > 0 {
		intent := strings.Join(rest, " ")
		if errors.Is(err, os.ErrNotExist) {
			g = Goal{name, intent, 0}
			b, _ := json.Marshal(g)
			if err = atomic(meta, b, true); err != nil {
				return err
			}
		} else if err == nil && intent != g.Intent {
			return errors.New("goal exists with a different intent; use goal " + name + " to resume")
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("unknown goal; create it with goal " + name + " 'your objective'")
	}
	if err != nil {
		return err
	}
	if g.Name != name {
		return errors.New("goal name mismatch; check capitalization")
	}
	if op == "goal" {
		fmt.Printf("%s  ·  %s\n", name, clean(g.Intent))
		return nil
	}
	if op == "budget" && len(rest) == 1 {
		d, e := time.ParseDuration(rest[0])
		if e != nil || d < 0 || (d > 0 && d.Milliseconds() == 0) {
			return errors.New("use budget 2s, budget 500ms or budget 0 to clear")
		}
		g.Budget = d.Milliseconds()
		b, _ := json.Marshal(g)
		if err = atomic(meta, b, false); err != nil {
			return err
		}
		op = "compare"
		rest = nil
	}
	if err = private(dir); err != nil {
		return err
	}
	if op == "plan" || op == "limits" || op == "advance" {
		return limitedWork(dir, g, op, rest)
	}
	if op == "begin" {
		if e := checkActive(dir); e != nil {
			return e
		}
		ref, e := newRef()
		if e != nil {
			return e
		}
		if e = atomic(filepath.Join(dir, ".pending-"+ref), nil, true); e != nil {
			return e
		}
		fmt.Println(ref)
		return nil
	}
	var ref string
	if op == "record" && len(rest) == 6 {
		ref = rest[5]
		if !keyPattern.MatchString(ref) {
			return errors.New("invalid run reference")
		}
		rest = rest[:5]
	}
	if op == "check-active" || (op == "record" && ref == "") {
		if e := checkActive(dir); e != nil || op == "check-active" {
			return e
		}
	}
	if op == "record" && len(rest) == 5 {
		if !valid.MatchString(rest[0]) {
			return errors.New("invalid attempt name")
		}
		code, e := strconv.Atoi(rest[2])
		if e != nil {
			return e
		}
		ms, e := strconv.ParseInt(rest[4], 10, 64)
		if e != nil {
			return e
		}
		command, e := io.ReadAll(os.Stdin)
		if e != nil {
			return e
		}
		a := Attempt{ref, "", time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"), rest[0], rest[1], string(command), code, rest[3], ms}
		b, _ := json.Marshal(a)
		dest := filepath.Join(dir, fmt.Sprintf("%s-%d.json", a.At, os.Getpid()))
		if ref != "" {
			// Publish by consuming the admission under the decision lock.
			// A stop blocks new work, but cannot revoke a running command.
			pending := filepath.Join(dir, ".pending-"+ref)
			if f, err := os.Lstat(pending); err != nil || !f.Mode().IsRegular() {
				return errors.New("unknown or completed run reference")
			}
			if e = atomic(pending, b, false); e != nil {
				return e
			}
			if e = os.Rename(pending, filepath.Join(dir, a.At+"-"+ref+".json")); e != nil {
				return e
			}
		} else if e = atomic(dest, b, true); e != nil {
			return e
		}
		fmt.Printf("  %s · %s · %d ms · exit %d\n", a.Label, verdict(g, a), a.Millis, a.Exit)
		return nil
	}
	handoff := op == "packet" || op == "save"
	var result *retainedResult
	if handoff && len(rest) > 1 && rest[0] == "--result" {
		d, e := loadDecision(dir)
		if e != nil {
			return e
		}
		result = &retainedResult{rest[1], d.State, d.Evidence, d.Verdict}
		rest = rest[2:]
	}
	if handoff && len(rest) == 0 {
		d, e := loadDecision(dir)
		if e != nil {
			return e
		}
		if d.Next == "" {
			return errors.New("provide a next step or use work next first")
		}
		rest = []string{d.Next}
	}
	if handoff && len(rest) != 1 {
		return errors.New("expected one next step")
	}
	decisionOp := op == "timeline" || op == "view" || op == "verify" || op == "status" || op == "next" || op == "stop" || op == "reopen"
	if !decisionOp && !handoff && !(op == "recall" && len(rest) == 1 || (op == "labels" || op == "compare" || op == "brief" || op == "json") && len(rest) == 0) {
		return errors.New("see work help")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var runs []Attempt
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		var a Attempt
		data, e := os.ReadFile(filepath.Join(dir, f.Name()))
		if e != nil {
			return e
		}
		if e = json.Unmarshal(data, &a); e != nil {
			return e
		}
		// Stable across restarts, including old attempts. Bind to the original bytes.
		a.ID = fmt.Sprintf("%x", sha256.Sum256(append([]byte(f.Name()+"\x00"), data...)))[:16]
		runs = append(runs, a)
	}
	if op == "timeline" || op == "view" {
		return timeline(root, dir, g, runs, op, rest, relayCall)
	}
	if op == "verify" {
		return verifyReport(root, dir, g, runs, rest)
	}
	if decisionOp {
		return decide(dir, g, runs, op, rest)
	}
	if handoff {
		b, e := snapshotWithResult(g, runs, rest[0], result)
		if e != nil {
			return e
		}
		if op == "save" {
			return publish(root, b)
		}
		fmt.Println(string(b))
		return nil
	}
	return show(op, rest, g, runs)
}
func read(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
func verdict(g Goal, a Attempt) string {
	if a.Exit != 0 {
		return "failed"
	}
	for _, s := range strings.Split(a.Pipeline, ",") {
		if s != "0" {
			return "partial"
		}
	}
	if g.Budget > 0 && a.Millis > g.Budget {
		return "over"
	}
	return "passed"
}
func show(op string, rest []string, g Goal, runs []Attempt) error {
	switch op {
	case "labels":
		seen := make(map[string]bool)
		for _, a := range runs {
			if valid.MatchString(a.Label) && !seen[a.Label] {
				fmt.Println(a.Label)
				seen[a.Label] = true
			}
		}
		return nil
	case "recall":
		for i := len(runs) - 1; i >= 0; i-- {
			a := runs[i]
			if a.Label != rest[0] {
				continue
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			if cwd != a.Dir {
				return fmt.Errorf("recorded in %s; change there first", a.Dir)
			}
			if a.Command != clean(a.Command) {
				return errors.New("control characters or multiple lines; inspect with work json")
			}
			fmt.Print(a.Command)
			return nil
		}
		return errors.New("no such attempt")
	case "json":
		enc := json.NewEncoder(os.Stdout)
		for _, a := range runs {
			if err := enc.Encode(struct {
				Goal Goal `json:"goal"`
				Attempt
				Verdict string `json:"verdict"`
			}{g, a, verdict(g, a)}); err != nil {
				return err
			}
		}
		return nil
	}
	fmt.Printf("%s  ·  %s", g.Name, clean(g.Intent))
	if g.Budget > 0 {
		fmt.Printf("  ·  limit %d ms", g.Budget)
	}
	fmt.Println()
	if len(runs) == 0 {
		fmt.Println("  No attempts yet. Try   :base echo hello")
		return nil
	}
	fmt.Printf("  %-13s %-8s %9s %11s  %-8s %s\n", "attempt", "result", "time", "vs first", "status", "command")
	for i, a := range runs {
		delta := "—"
		if i != 0 {
			delta = fmt.Sprintf("%+d ms", a.Millis-runs[0].Millis)
		}
		fmt.Printf("  %-13s %-8s %6d ms %11s  %-8s %s\n", clean(a.Label), verdict(g, a), a.Millis, delta, clean(a.Pipeline), clean(a.Command))
		if op == "brief" {
			fmt.Printf("    %s  exit %d  %s  @%s\n", clean(a.At), a.Exit, clean(a.Dir), a.ID)
		}
	}
	return nil
}
