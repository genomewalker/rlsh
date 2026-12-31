package main

import (
	"regexp"
	"strings"
)

func promptNames(k string) []string {
	switch k {
	case "PS1", "PROMPT", "prompt":
		return []string{"PS1", "PROMPT", "prompt"}
	case "PS2", "PROMPT2":
		return []string{"PS2", "PROMPT2"}
	}
	return nil
}

// Share ordinary prompt scalars. Never overwrite an independent typed,
// tied, array, or protected binding as a side effect of assigning a peer.
func (m *machine) sharePrompt(k, value string) error {
	for _, peer := range promptNames(k) {
		if peer == k || m.readonly[peer] || m.types[peer] != "" {
			continue
		}
		if _, tied := m.ties[peer]; tied {
			continue
		}
		if _, indexed := m.arrays[peer]; indexed || m.assoc[peer] != nil {
			continue
		}
		if err := m.storeScalar(peer, value); err != nil {
			return err
		}
	}
	return nil
}

// Readline accounts for SGR width. Other terminal controls could move
// the cursor, spoof integration events, or send commands to the terminal.
var promptSGR = regexp.MustCompile("\x1b\\[[0-9;]*m")

func (m *machine) editorPrompt(key, fallback string) string {
	for _, name := range promptNames(key) {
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
