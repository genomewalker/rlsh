package main

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"mvdan.cc/sh/v3/syntax"
)

// ERR and ZERR name the same trap. Keep the spelling used for listings.
// Bytes preserve arbitrary shell text in a subshell's JSON header.
type errorTrap struct {
	Signal string
	Action []byte
}

// LOCAL_TRAPS takes effect when the trap changes, even if the option
// is reset before the function returns.
func (m *machine) setErrorTrap(action *string, sig string) {
	if f := m.frame; f != nil && m.extra.localTraps && !f.localErrorTrap {
		f.savedErrorTrap, f.localErrorTrap = m.errorTrap, true
	}
	m.errorTrap = nil
	if action != nil {
		m.errorTrap = &errorTrap{Signal: sig, Action: []byte(*action)}
	}
}

func listTrap(action, signal string) {
	text := trapListing(action)
	q := quoteParameter(text, 2)
	if text != "" && strings.Trim(text, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./:+-") == "" {
		q = text
	}
	if strings.ContainsAny(text, "\n\t") {
		q = quoteParameter(text, 4)
	}
	fmt.Fprintln(os.Stdout, "trap -- "+q+" "+signal)
}

func trapName(sig string) string {
	if sig == "SIGTSTP" || sig == "TSTP" || sig == strconv.Itoa(int(syscall.SIGTSTP)) {
		return "TSTP"
	}
	switch sig {
	case "0", "EXIT", "SIGEXIT":
		return "EXIT"
	case "ERR", "SIGERR":
		return "ERR"
	case "ZERR", "SIGZERR":
		return "ZERR"
	}
	return ""
}

// EXIT belongs to the current function or shell. A nil action means
// unset. An explicitly empty action is still visible to trap listings.
func (m *machine) trap(args []string) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		if m.exitTrap != nil {
			listTrap(*m.exitTrap, "EXIT")
		}
		if m.tstpTrap != nil {
			listTrap(*m.tstpTrap, "TSTP")
		} else if m.procedures["TRAPTSTP"] != nil && !m.disabledFunctions["TRAPTSTP"] {
			m.showFunction("TRAPTSTP")
		}
		if t := m.errorTrap; t != nil {
			listTrap(string(t.Action), t.Signal)
		}
		return 0
	}
	if len(args) == 1 && args[0] == "-" {
		m.exitTrap = nil
		m.setErrorTrap(nil, "")
		m.setTSTP(nil)
		return 0
	}
	var action *string
	if trapName(args[0]) == "" {
		if args[0] != "-" {
			action = &args[0]
		}
		args = args[1:]
	}
	for _, sig := range args {
		switch name := trapName(sig); name {
		case "EXIT":
			m.exitTrap = action
		case "TSTP":
			if m.tty && action != nil {
				m.reportCommandError("trap", fmt.Errorf("can't trap SIGTSTP in interactive shells"))
				return 1
			}
			m.setTSTP(action)
		case "ZERR", "ERR":
			m.setErrorTrap(action, name)
		default:
			m.reportCommandError("trap", fmt.Errorf("undefined signal: %s", sig))
			return 1
		}
	}
	return 0
}

func (m *machine) runErrorTrap() {
	t := m.errorTrap
	if t == nil || len(t.Action) == 0 || m.inErrorTrap || m.errorHandled {
		return
	}
	m.inErrorTrap = true
	action := string(t.Action)
	m.runTrap(&action, false)
	m.inErrorTrap = false
	m.errorHandled = true
}

// Run shell cleanup while the terminating command's file descriptors,
// temporary assignments and source arguments are still in scope. Nested
// exits, including one in the action itself, must not run it twice.
func (m *machine) finishExitTrap() {
	if !m.shellTrapRan {
		m.shellTrapRan = true
		m.runTrap(m.exitTrap, true)
	}
}

// Restore the status that triggered cleanup unless the action explicitly
// exits or returns. Never re-enter an action registered during cleanup.
// Report whether the action selected its own status.
func (m *machine) runTrap(action *string, restorePipe bool) bool {
	if m.replaced || action == nil || *action == "" || m.interrupted && !m.exitAfterError {
		return false
	}
	status, pipe := m.status, m.pipe
	done, interrupted, exiting := m.done, m.interrupted, m.exitAfterError
	pending := m.deferredExit
	m.deferredExit = nil
	src, base := m.source, m.sourceBase
	m.source = &sourceFrame{caller: m.frame}
	m.sourceBase = 0
	m.done, m.interrupted = false, false
	if err := m.runContextText([]string{"eval", "--", *action}, "trap"); err != nil {
		m.fail(err)
	}
	if !m.done && !m.source.returning && (status != 0 || !m.interrupted) {
		if restorePipe {
			m.pipe = pipe
		} else if m.pipe == nil {
			// ZERR restores $? but exposes the handler's last pipeline.
			m.pipe = []string{strconv.Itoa(m.status)}
		}
		m.status = status
	}
	returned := m.source.returning
	override := m.done || returned
	if m.deferredExit != nil {
		// Zsh exposes -2 to the enclosing function's EXIT action
		// when a nested action itself requests shell exit.
		m.status = -2
	} else {
		m.deferredExit = pending
	}
	m.source, m.sourceBase = src, base
	m.exitAfterError = exiting
	// A function's EXIT action runs in the caller, including a return
	// from that caller. At top level this ends the script.
	if returned {
		if target := m.returnTarget(); target != nil {
			*target = true
		} else {
			m.done = true
		}
	}
	m.done, m.interrupted = done || m.done, interrupted
	return override
}

// Normalize statement separators for display only. Execution always
// uses the original action, including its quoting and redirections.
func trapListing(text string) string {
	f, err := syntax.NewParser().Parse(strings.NewReader(text), "")
	if err != nil {
		return text
	}
	var out strings.Builder
	printer := syntax.NewPrinter(syntax.SpaceRedirects(true))
	for i, s := range f.Stmts {
		if i > 0 {
			out.WriteByte('\n')
		}
		if err := printer.Print(&out, s); err != nil {
			return text
		}
	}
	return out.String()
}

func (m *machine) setTSTP(action *string) {
	if f := m.frame; f != nil && m.extra.localTraps && !f.localTSTP {
		f.savedTSTP, f.localTSTP = m.tstpTrap, true
	}
	m.restoreTSTP(action)
}

func (m *machine) restoreTSTP(action *string) {
	m.tstpTrap = action
	if action == nil && m.tstpSignals != nil {
		signal.Stop(m.tstpSignals)
		m.tstpSignals = nil
	} else if action != nil && m.tstpSignals == nil {
		m.tstpSignals = make(chan os.Signal, 1)
		signal.Notify(m.tstpSignals, syscall.SIGTSTP)
	}
}

// Dispatch signals generated by the shell synchronously. An empty action
// ignores the signal. Avoid recursively entering an active trap.
func (m *machine) handleTSTP() bool {
	if m.inTSTP {
		return true
	}
	m.inTSTP = true
	defer func() { m.inTSTP = false }()
	if m.tstpTrap != nil {
		m.runTrap(m.tstpTrap, true)
		return true
	}
	if body := m.procedures["TRAPTSTP"]; body != nil && !m.disabledFunctions["TRAPTSTP"] {
		status, pipe := m.status, m.pipe
		m.callFunction(body, []string{"TRAPTSTP", strconv.Itoa(int(syscall.SIGTSTP))}, "TRAPTSTP", nil)
		if !m.done && !m.interrupted {
			m.status, m.pipe = status, pipe
		}
		return true
	}
	return false
}
