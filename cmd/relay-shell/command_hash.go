package main

import (
	"os/exec"
	"path/filepath"
	"strings"
)

// Only assignments are shown as "hashed" by whence. Entries discovered
// by an ordinary search are still listed by hash, but remain commands.
type commandHashes struct {
	Path     string
	Entries  map[string]string
	Explicit map[string]bool
	Filled   bool
	Removed  map[string]bool
	derived  map[string]bool
}

func (m *machine) hashes() *commandHashes {
	path := m.commandSearchPath()
	if m.cmdHash.Entries == nil || path != m.cmdHash.Path {
		m.cmdHash = commandHashes{Path: path, Entries: make(map[string]string), Explicit: make(map[string]bool)}
	} else if m.cmdHash.Filled && m.cmdHash.derived == nil {
		m.cmdHash.fill()
	}
	return &m.cmdHash
}

func (h *commandHashes) forget(name string) {
	if h.Filled {
		if h.Removed == nil {
			h.Removed = make(map[string]bool)
		}
		h.Removed[name] = true
	}
	delete(h.Entries, name)
	delete(h.Explicit, name)
}

func (h *commandHashes) fill() {
	if h.derived != nil {
		return
	}
	h.Filled = true
	h.derived = make(map[string]bool)
	for name, path := range commandDisplayTable(h.Path) {
		if h.Removed[name] {
			continue
		}
		if _, ok := h.Entries[name]; !ok {
			h.Entries[name] = path
			h.derived[name] = true
		}
	}
}

// Do not send an entire PATH listing via the environment. Child shells
// recreate display-only entries and retain explicit assignments and removals.
func (h commandHashes) snapshot() commandHashes {
	if !h.Filled {
		return h
	}
	entries := make(map[string]string)
	for name, path := range h.Entries {
		if h.Explicit[name] || !h.derived[name] {
			entries[name] = path
		}
	}
	h.Entries = entries
	h.derived = nil
	return h
}

func overridesPath(env []string) bool {
	for _, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			return true
		}
	}
	return false
}

// Never turn data from a hash listing into a shell program. Explicit
// paths may contain spaces. A stale target falls back to normal lookup.
func (m *machine) findCommand(c command, remember bool) (string, error) {
	name := c.argv[0]
	if m == nil || name == "" || strings.Contains(name, "/") {
		return m.commandPath(c)
	}
	h := m.hashes()
	if c.defaultPath || overridesPath(c.env) {
		// Zsh records the command under the ordinary PATH. The invocation
		// itself uses its own search path and ignores any existing hash.
		if remember && !m.extra.noHashCmds {
			if _, ok := h.Entries[name]; !ok {
				if normal, err := m.commandPath(command{argv: []string{name}}); err == nil {
					h.Entries[name] = normal
				}
			}
		}
		return m.commandPath(c)
	}
	if target := h.Entries[name]; h.Explicit[name] && filepath.IsAbs(target) {
		if path, err := exec.LookPath(target); err == nil {
			return path, nil
		}
	}
	path, err := m.commandPath(c)
	if err == nil && remember && !h.Explicit[name] && !m.extra.noHashCmds {
		h.Entries[name] = path
	}
	return path, err
}
