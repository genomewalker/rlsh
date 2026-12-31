package main

import (
	"fmt"
	"os"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// EXIT belongs to the current function or shell. A nil action means
// unset. An explicitly empty action is still visible to trap listings.
func (m *machine) trap(args []string) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		if m.exitTrap != nil {
			text := trapListing(*m.exitTrap)
			q := quoteParameter(text, 2)
			if strings.ContainsAny(text, "\n\t") {
				q = quoteParameter(text, 4)
			}
			fmt.Fprintln(os.Stdout, "trap -- "+q+" EXIT")
		}
		return 0
	}
	if len(args) == 1 && args[0] == "-" {
		m.exitTrap = nil
		return 0
	}
	var action *string
	if args[0] != "0" && args[0] != "EXIT" && args[0] != "SIGEXIT" {
		if args[0] != "-" {
			action = &args[0]
		}
		args = args[1:]
	}
	for _, sig := range args {
		if sig != "EXIT" && sig != "0" && sig != "SIGEXIT" {
			m.reportCommandError("trap", fmt.Errorf("undefined signal: %s", sig))
			return 1
		}
		m.exitTrap = action
	}
	return 0
}

// Run shell cleanup while the terminating command's file descriptors,
// temporary assignments and source arguments are still in scope. Nested
// exits, including one in the action itself, must not run it twice.
func (m *machine) finishExitTrap() {
	if !m.shellTrapRan {
		m.shellTrapRan = true
		m.runExitTrap(m.exitTrap)
	}
}

// Restore the status that triggered cleanup unless the action explicitly
// exits or returns. Never re-enter an action registered during cleanup.
// Report whether the action selected its own status.
func (m *machine) runExitTrap(action *string) bool {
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
		m.status, m.pipe = status, pipe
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
