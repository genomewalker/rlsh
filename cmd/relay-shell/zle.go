package main

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Names reported by Zsh 5.9. Only editorActions have Readline translations.
//
//go:embed widgets.txt
var widgetNames string

type widget struct {
	Builtin, Function, Completion string
	Removed                       bool
}

var baseWidgets = func() map[string]widget {
	table := make(map[string]widget)
	for _, name := range strings.Fields(widgetNames) {
		w := widget{Builtin: name}
		table[name], table["."+name] = w, w
	}
	return table
}()

// Keep only overrides and deletions in the snapshot sent to child shells.
// Aliases copy the current definition, so redefinition cannot form a cycle.
type widgetChanges map[string]widget

func (changes widgetChanges) lookup(name string) (widget, bool) {
	if w, ok := changes[name]; ok {
		return w, !w.Removed
	}
	w, ok := baseWidgets[name]
	return w, ok
}

func (changes widgetChanges) table() map[string]widget {
	table := maps.Clone(baseWidgets)
	for name, w := range changes {
		if w.Removed {
			delete(table, name)
		} else {
			table[name] = w
		}
	}
	return table
}

func (changes widgetChanges) parameters() map[string]string {
	table := map[string]string{}
	for name, w := range changes.table() {
		switch {
		case w.Builtin != "":
			table[name] = "builtin"
		case w.Completion != "":
			table[name] = "completion:" + w.Completion + ":" + w.Function
		default:
			table[name] = "user:" + w.Function
		}
	}
	return table
}

func widgetWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.:/") == "" {
		return s
	}
	return bindWord(s)
}

func (w widget) show(name string, list bool) {
	if !list {
		switch {
		case w.Completion != "":
			fmt.Println(name, "-C", w.Completion, w.Function)
		case name == w.Function:
			fmt.Println(name)
		default:
			fmt.Printf("%s (%s)\n", name, w.Function)
		}
		return
	}
	if w.Builtin != "" {
		return
	}
	op := "-N"
	if w.Completion != "" {
		op = "-C"
	}
	args := []string{"zle", op}
	if strings.HasPrefix(name, "-") {
		args = append(args, "--")
	}
	args = append(args, widgetWord(name))
	if w.Completion != "" {
		args = append(args, widgetWord(w.Completion))
	}
	if w.Completion != "" || name != w.Function {
		args = append(args, widgetWord(w.Function))
	}
	fmt.Println(strings.Join(args, " "))
}

func (m *machine) listWidgets(names []string, all, list bool) {
	if len(names) == 0 {
		table := m.widgets.table()
		for _, name := range slices.Sorted(maps.Keys(table)) {
			w := table[name]
			if all {
				fmt.Println(name)
			} else if w.Builtin == "" {
				w.show(name, list)
			}
		}
		return
	}
	for _, name := range names {
		w, ok := m.widgets.lookup(name)
		if !ok || !all && w.Builtin != "" {
			m.status = 1
			return
		}
		if list {
			w.show(name, true)
		}
	}
}

func (m *machine) setWidget(name string, w widget) error {
	if _, protected := baseWidgets[name]; protected && strings.HasPrefix(name, ".") {
		return fmt.Errorf("widget name `%s' is protected", name)
	}
	if m.widgets == nil {
		m.widgets = widgetChanges{}
	}
	m.widgets[name] = w
	return nil
}

func (m *machine) zle(args []string) error {
	var op byte
	var all, list bool
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opt := args[0][1:]
		args = args[1:]
		if opt == "" || opt == "-" {
			break
		}
		for i := 0; i < len(opt); i++ {
			c := opt[i]
			switch c {
			case 'a':
				all = true
			case 'L':
				list = true
			case 'c', 'm', 'r', 'w':
			case 'N', 'A', 'D', 'C', 'l', 'I', 'R', 'M', 'U', 'K', 'F', 'f':
				if op != 0 && op != c {
					return fmt.Errorf("incompatible operation selection options")
				}
				op = c
			default:
				return fmt.Errorf("bad option: -%c", c)
			}
		}
	}
	minArgs, maxArgs := 0, -1
	switch op {
	case 'N':
		minArgs, maxArgs = 1, 2
	case 'A':
		minArgs, maxArgs = 2, 2
	case 'C':
		minArgs, maxArgs = 3, 3
	case 'D', 'f':
		minArgs = 1
	case 'K', 'M', 'U':
		minArgs, maxArgs = 1, 1
	case 'I':
		maxArgs = 0
	case 'F':
		maxArgs = 2
	}
	if len(args) < minArgs {
		return fmt.Errorf("not enough arguments for -%c", op)
	}
	if maxArgs >= 0 && len(args) > maxArgs {
		return fmt.Errorf("too many arguments for -%c", op)
	}
	switch op {
	case 'l':
		m.listWidgets(args, all, list)
	case 'N':
		return m.setWidget(args[0], widget{Function: args[len(args)-1]})
	case 'C':
		// -C accepts a standard completion name even after compinit
		// has rebound it. Aliases of the builtin are not valid bases.
		w := baseWidgets[args[1]]
		switch w.Builtin {
		case "complete-word", "delete-char-or-list", "expand-or-complete", "expand-or-complete-prefix", "list-choices", "menu-complete", "menu-expand-or-complete", "reverse-menu-complete":
			m.modules().load("zsh/complete")
			return m.setWidget(args[0], widget{Function: args[2], Completion: args[1]})
		}
		return fmt.Errorf("invalid widget `%s'", args[1])
	case 'A':
		w, ok := m.widgets.lookup(args[0])
		if !ok {
			return fmt.Errorf("no such widget `%s'", args[0])
		}
		return m.setWidget(args[1], w)
	case 'D':
		for _, name := range args {
			var err error
			if _, ok := m.widgets.lookup(name); !ok {
				err = fmt.Errorf("no such widget `%s'", name)
			} else {
				err = m.setWidget(name, widget{Removed: true})
			}
			if err != nil {
				m.reportCommandError("zle", err)
				m.status = 1
			}
		}
	case 'K', 'M', 'U':
		return fmt.Errorf("can only be called from widget function")
	case 'f':
		return fmt.Errorf("can only set flags from a widget")
	case 'F':
		if len(args) > 0 {
			return fmt.Errorf("file descriptor handlers require Zsh")
		}
	case 'I', 'R':
		if m.editing == nil && m.idleWidget == nil {
			m.status = 1
		}
	default:
		if m.editing != nil {
			return m.editing.action(m, args)
		}
		if m.idleWidget != nil {
			return m.idleWidget(args)
		}
		if len(args) != 0 {
			return fmt.Errorf("widgets can only be called when ZLE is active")
		}
		m.status = 1
	}
	return nil
}
