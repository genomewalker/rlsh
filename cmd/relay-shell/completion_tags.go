package main

import (
	"fmt"
	"maps"
	"strings"
)

// _tags, _requested and _next_label normally run at the same function
// depth. A trailing dash asks for the caller's level (e.g. _all_labels).
// Keep every level local to one invocation of the completion widget.
type completionTags struct {
	levels   map[int]*tagOrder
	building *tagOrder
}

type tagOrder struct {
	offered []string
	tried   map[string]bool
	groups  []map[string][]tagLabel
	started bool
	current string
	cursor  int
}

type tagLabel struct{ name, spec string }

func (m *machine) completionTagCommand(cmd string, args []string) error {
	if m.editing == nil || m.editing.completion == nil {
		return fmt.Errorf("%s: can only be called from completion function", cmd)
	}
	tags := &m.editing.completion.tags
	m.status = 1
	if cmd == "comptry" {
		if t := tags.building; t != nil {
			m.status = 0
			group := make(map[string][]tagLabel)
			if len(args) > 0 && args[0] == "-m" {
				// Each argument adds a new alternative containing all patterns
				// specified so far in this invocation of comptry.
				for _, arg := range args[1:] {
					t.addLabels(group, tagFields(arg), true)
					if len(group) > 0 {
						t.groups = append(t.groups, maps.Clone(group))
					}
				}
			} else {
				t.addLabels(group, args, false)
				if len(group) > 0 {
					t.groups = append(t.groups, group)
				}
			}
			t.markTried(group)
		}
		return nil
	}
	if len(args) == 0 {
		return nil
	}
	depth := 0
	if m.frame != nil {
		depth = m.frame.depth
	}
	op := args[0]
	if strings.HasSuffix(op, "-") {
		op = strings.TrimSuffix(op, "-")
		depth--
	}
	args = args[1:]
	if op == "-i" && len(args) > 0 {
		if tags.levels == nil {
			tags.levels = make(map[int]*tagOrder)
		}
		t := &tagOrder{offered: args[1:], tried: make(map[string]bool)}
		tags.levels[depth] = t
		tags.building = t
		m.status = 0
		return nil
	}
	t := tags.levels[depth]
	if t == nil || len(t.groups) == 0 {
		return nil
	}
	switch op {
	case "-T":
	case "-N":
		if t.started {
			t.groups = t.groups[1:]
		}
		t.started = true
		t.cursor = 0
		if len(t.groups) == 0 {
			return nil
		}
	case "-R", "-A":
		if len(args) == 0 {
			return nil
		}
		tag := args[0]
		labels := t.groups[0][tag]
		if len(labels) == 0 {
			return nil
		}
		if op == "-A" {
			if tag != t.current {
				t.current, t.cursor = tag, 0
			}
			i := t.cursor
			if i >= len(labels) || len(args) < 2 {
				t.cursor = 0
				return nil
			}
			if err := m.setVar(args[1], labels[i].name); err != nil {
				return err
			}
			if len(args) > 2 {
				if err := m.setVar(args[2], labels[i].spec); err != nil {
					return err
				}
			}
			t.cursor++
		}
	default:
		return nil
	}
	m.status = 0
	return nil
}

// A tag-order style is a list of groups. Backslash-quoted spaces in
// descriptions are part of the label, not a boundary between patterns.
func tagFields(s string) []string {
	var fields []string
	var word strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n':
			if word.Len() > 0 {
				fields = append(fields, word.String())
				word.Reset()
			}
			continue
		case '\\':
			if i+1 < len(s) && strings.ContainsRune(" \t\n", rune(s[i+1])) {
				i++
			}
		}
		word.WriteByte(s[i])
	}
	if word.Len() > 0 {
		fields = append(fields, word.String())
	}
	return fields
}

func (t *tagOrder) addLabels(group map[string][]tagLabel, specs []string, patterns bool) {
	for _, spec := range specs {
		pat, label, labeled := strings.Cut(spec, ":")
		test := func(tag string) bool { return tag == pat }
		if patterns {
			match, err := compileZPattern(pat, true)
			if err != nil {
				continue
			}
			test = match.matches
		}
		for _, tag := range t.offered {
			if t.tried[tag] || !test(tag) {
				continue
			}
			l := tagLabel{tag, tag}
			if labeled {
				name, _, _ := strings.Cut(label, ":")
				l.spec += ":" + name
				l.name = label
				if strings.HasPrefix(label, "-") {
					l.name = tag + label
				}
			}
			group[tag] = append(group[tag], l)
		}
	}
}

func (t *tagOrder) markTried(group map[string][]tagLabel) {
	// A plain request consumes the tag for subsequent groups. Labeled
	// requests leave it available for fallback with different styles.
	for tag, labels := range group {
		for _, l := range labels {
			if l.spec == tag {
				t.tried[tag] = true
				break
			}
		}
	}
}
