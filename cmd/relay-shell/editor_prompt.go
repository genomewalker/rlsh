package main

import (
	"os"
	"regexp"
	"strings"
)

func sharedScalarNames(k string) []string {
	switch k {
	case "HISTCHARS", "histchars":
		return []string{"HISTCHARS", "histchars"}
	case "PS1", "PROMPT", "prompt":
		return []string{"PS1", "PROMPT", "prompt"}
	case "PS2", "PROMPT2":
		return []string{"PS2", "PROMPT2"}
	case "PS3", "PROMPT3":
		return []string{"PS3", "PROMPT3"}
	case "PS4", "PROMPT4":
		return []string{"PS4", "PROMPT4"}
	}
	return nil
}

// The last inherited spelling supplies the shared value. Each spelling
// keeps its own export snapshot, even after a write through another name.
func (m *machine) initEditorScalars(interactive bool) error {
	// These settings are ignored in the startup environment. Internal
	// children instead inherit the live values and per-name exports.
	for _, k := range []string{"HISTCHARS", "histchars", "KEYBOARD_HACK"} {
		if err := m.unsetVar(k); err != nil {
			return err
		}
	}
	m.setShell("KEYBOARD_HACK", "")
	defaults := map[string]string{"HISTCHARS": defaultHistChars, "PS1": "", "PS2": "", "PS3": "?# ", "PS4": "+%N:%i> "}
	if interactive {
		// Leave the editor's dynamic prompt and continuation fallback in place
		// unless the caller supplied a prompt.
		delete(defaults, "PS1")
		delete(defaults, "PS2")
	}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		if group := sharedScalarNames(key); len(group) > 0 {
			defaults[group[0]] = value
		}
	}
	for key, value := range defaults {
		for _, name := range sharedScalarNames(key) {
			if err := m.storeScalarPeer(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *machine) storeScalarPeer(name, value string) error {
	if snapshot, ok := os.LookupEnv(name); ok {
		return m.storeEnv(name, value, snapshot)
	}
	m.setShell(name, value)
	return nil
}

// Readonly and unset apply to an individual name, not the shared value.
func (m *machine) shareScalar(k, value string) error {
	names := sharedScalarNames(k)
	for _, peer := range names {
		if peer == k {
			continue
		}
		if _, ok := m.lookupVar(peer); !ok && !(m.eventInteractive && (names[0] == "PS1" || names[0] == "PS2")) {
			continue
		}
		if err := m.storeScalarPeer(peer, value); err != nil {
			return err
		}
	}
	return nil
}

// When several spellings are local, Zsh restores them in parameter
// bucket order. Preserve the last one's entry value across the group,
// without changing which names or exports exist in the outer scope.
func (m *machine) saveSharedValue(k string) {
	names := sharedScalarNames(k)
	if len(names) == 0 {
		return
	}
	saved := m.frame.locals
	if _, ok := saved[k]; !ok {
		return
	}
	for _, peer := range names {
		if old, ok := saved[peer]; ok && !old.peerOnly && parameterBucket(peer) > parameterBucket(k) {
			return
		}
	}
	value, _ := m.lookupVar(k)
	for _, peer := range names {
		if old, ok := saved[peer]; ok && old.state.set {
			old.state.value = value
			saved[peer] = old
		}
	}
}

// Readline accounts for SGR width. Other terminal controls could move
// the cursor, spoof integration events, or send commands to the terminal.
var promptSGR = regexp.MustCompile("\x1b\\[[0-9;]*m")

func (m *machine) editorPrompt(key, fallback string) string {
	for _, name := range sharedScalarNames(key) {
		if template, ok := m.lookupVar(name); ok {
			return m.renderEditorPrompt(template)
		}
	}
	return fallback
}

func (m *machine) renderEditorPrompt(template string) string {
	p := m.promptContext()
	p.Dir, p.Home, p.Source = clean(p.Dir), clean(p.Home), clean(p.Source)
	rendered := p.render(clean(template))
	var b strings.Builder
	start := 0
	for _, match := range promptSGR.FindAllStringIndex(rendered, -1) {
		b.WriteString(clean(rendered[start:match[0]]))
		if p.Term != "" && p.Term != "dumb" {
			b.WriteString(rendered[match[0]:match[1]])
		}
		start = match[1]
	}
	b.WriteString(clean(rendered[start:]))
	return b.String()
}

// Apply KEYBOARD_HACK after zle-line-finish, only on command input.
// A matching final quote may close a pair and must then be preserved.
func (m *machine) keyboardHack(line string) string {
	key, _ := m.lookupVar("KEYBOARD_HACK")
	if len(key) != 1 || !strings.HasSuffix(line, key) {
		return line
	}
	switch key[0] {
	case '\'', '"', '`':
		if strings.Count(line, key)%2 == 0 {
			return line
		}
	}
	return line[:len(line)-1]
}
