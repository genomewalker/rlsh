package main

import (
	"sort"
	"strconv"
	"strings"
)

// _describe fetches batches with -g and feeds each back to compadd. Keep
// the display strings separate from the literal values that can be inserted.
type descriptionBatch struct {
	layout                    string
	options, matches, display []string
}

func (m *machine) compdescribe(c *widgetCompletion, args []string) error {
	m.status = 1
	if args[0] == "-g" {
		if len(args) != 5 || len(c.descriptions) == 0 {
			return nil
		}
		b := c.descriptions[0]
		c.descriptions = c.descriptions[1:]
		if err := m.setVar(args[1], b.layout); err != nil {
			return err
		}
		for i, values := range [][]string{b.options, b.matches, b.display} {
			if err := m.setArray(args[2+i], values); err != nil {
				return err
			}
		}
		m.status = 0
		return nil
	}
	c.descriptions = nil
	show := args[0] == "-I"
	if !show && args[0] != "-i" {
		return nil
	}
	hide := len(args[1])
	limit, _ := strconv.Atoi(args[2])
	packed := false
	args = args[3:]
	var sep string
	var common []string
	if show {
		if len(args) < 2 {
			return nil
		}
		var ok bool
		sep = args[0]
		common, ok = m.arrays[args[1]]
		if !ok {
			return nil
		}
		args = args[2:]
	}
	if len(args) > 0 && args[0] == "-g" {
		packed = show
		args = args[1:]
	}
	var sets []descriptionSet
	width := 0
	for len(args) > 0 {
		names, ok := m.arrays[args[0]]
		if !ok {
			return nil
		}
		args = args[1:]
		var matches []string
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			matches, ok = m.arrays[args[0]]
			if !ok {
				return nil
			}
			args = args[1:]
		}
		var s descriptionSet
		for len(args) > 0 && args[0] != "--" {
			s.options = append(s.options, args[0])
			args = args[1:]
		}
		if len(args) > 0 {
			args = args[1:]
		}
		s.options = append(s.options, common...)
		for i, name := range names {
			label, desc, has := splitDescription(name)
			match := label
			if i < len(matches) {
				match = matches[i]
			}
			originalWidth := columnWidth(label, false)
			hidden := hide > 0 && (strings.HasPrefix(label, "-") || strings.HasPrefix(label, "+"))
			if hidden {
				if hide >= 2 && strings.HasPrefix(label, "--") {
					label = label[2:]
				} else {
					label = label[1:]
				}
			}
			width = max(width, columnWidth(label, false))
			s.entries = append(s.entries, descriptionEntry{label, match, desc, originalWidth, show && has, hidden, s.options})
		}
		sets = append(sets, s)
	}
	cols, _ := m.lookupVar("COLUMNS")
	columns, _ := strconv.Atoi(cols)
	if columns <= 0 || columns > 65536 {
		columns = 80
	}
	if packed {
		c.descriptions = packDescriptions(sets, sep, limit, columns)
		packed = len(c.descriptions) > 0
	}
	for _, s := range sets {
		with := descriptionBatch{options: append([]string{"-l"}, s.options...)}
		plain := descriptionBatch{options: s.options}
		for _, e := range s.entries {
			b := &plain
			display := e.name
			if e.described {
				if packed {
					continue
				}
				b = &with
				if !e.hidden {
					display += strings.Repeat(" ", width+2-e.width)
					room := columns - width - columnWidth(sep, false) - 3
					if room < 0 {
						room = (room%columns + columns) % columns
					}
					if room > len(sep) {
						display += sep + fitDescription(e.desc, room-len(sep))
					}
				}
			}
			b.matches = append(b.matches, e.match)
			b.display = append(b.display, display)
		}
		for _, b := range []descriptionBatch{with, plain} {
			if len(b.matches) > 0 {
				c.descriptions = append(c.descriptions, b)
			}
		}
	}
	m.status = 0
	return nil
}

func splitDescription(text string) (string, string, bool) {
	var label strings.Builder
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case ':':
			return label.String(), unescapeDescription(text[i+1:]), true
		case '\\':
			if i+1 < len(text) {
				i++
			}
		}
		label.WriteByte(text[i])
	}
	return label.String(), "", false
}

type descriptionEntry struct {
	name, match, desc string
	width             int
	described, hidden bool
	options           []string
}
type descriptionSet struct {
	entries []descriptionEntry
	options []string
}

func unescapeDescription(text string) string {
	var result strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+1 < len(text) {
			i++
		}
		result.WriteByte(text[i])
	}
	return result.String()
}

func fitDescription(text string, room int) string {
	for i, r := range text {
		room -= columnWidth(string(r), false)
		if room < 0 {
			return text[:i]
		}
	}
	return text
}

func sortDescriptions(sets []descriptionSet) bool {
	for _, s := range sets {
		for _, opt := range s.options {
			if strings.HasPrefix(opt, "-V") {
				return false
			}
			if strings.HasPrefix(opt, "-J") {
				return true
			}
		}
	}
	return true
}

type descriptionRow struct {
	cells []descriptionEntry
	width int
}

// Group in input order. Within each row Zsh puts the widest name first,
// taking the last of equal widths. Prefix removal only affects display.
func descriptionRows(sets []descriptionSet, sepWidth, limit, maxCells int) ([]descriptionRow, int, int) {
	var rows []descriptionRow
	last := make(map[string]int)
	for _, s := range sets {
		for _, e := range s.entries {
			if !e.described {
				continue
			}
			i, ok := last[e.desc]
			if !ok || len(rows[i].cells) >= maxCells || rows[i].width+2+e.width > limit {
				i = len(rows)
				last[e.desc] = i
				rows = append(rows, descriptionRow{width: sepWidth - 2})
			}
			rows[i].cells = append(rows[i].cells, e)
			rows[i].width += 2 + e.width
		}
	}
	var widths []int
	for _, row := range rows {
		cells := row.cells
		for i, j := 0, len(cells)-1; i < j; i, j = i+1, j-1 {
			cells[i], cells[j] = cells[j], cells[i]
		}
		sort.SliceStable(cells, func(i, j int) bool { return cells[i].width > cells[j].width })
		for i, e := range cells {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], e.width+2)
		}
	}
	used := 0
	for _, w := range widths {
		used += w
	}
	return rows, len(widths), used
}

// Packed lists are read back one column at a time. Each match retains its
// own compadd flags. Empty cells and the final text column use -E instead.
func packDescriptions(sets []descriptionSet, sep string, limit, columns int) []descriptionBatch {
	sepWidth := columnWidth(sep, false)
	limit = max(4, min(limit, columns-sepWidth-4))
	rows, n, used := descriptionRows(sets, sepWidth, limit, columns)
	// Column maxima may come from different rows. Reduce the number of
	// columns until their combined width fits the match area.
	for n >= 2 && used > limit {
		rows, n, used = descriptionRows(sets, sepWidth, limit, n-1)
	}
	if n < 2 {
		return nil
	}
	if sortDescriptions(sets) {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].cells[0].name < rows[j].cells[0].name })
	}
	// Keep continuations together even when sorting separated the rows.
	rank := make(map[string]int)
	for i, row := range rows {
		desc := row.cells[0].desc
		if _, ok := rank[desc]; !ok {
			rank[desc] = i
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rank[rows[i].cells[0].desc] < rank[rows[j].cells[0].desc] })
	var result []descriptionBatch
	empty := func(count int, display []string) {
		if count > 0 {
			result = append(result, descriptionBatch{layout: "packed", options: append([]string{"-E" + strconv.Itoa(count)}, rows[0].cells[0].options...), display: display})
		}
	}
	for col := 0; col < n; col++ {
		gap := 0
		for _, row := range rows {
			if col >= len(row.cells) {
				gap++
				continue
			}
			empty(gap, nil)
			gap = 0
			e := row.cells[col]
			result = append(result, descriptionBatch{layout: "packed", options: packedOptions(e.options), matches: []string{e.match}, display: []string{e.name}})
		}
		empty(gap, nil)
	}
	labels := make([]string, len(rows))
	space := columns - used - 2 - sepWidth
	for i, row := range rows {
		desc := row.cells[0].desc
		if i+1 < len(rows) && rows[i+1].cells[0].desc == desc {
			continue
		}
		label := fitDescription(desc, space)
		labels[i] = sep + label + strings.Repeat(" ", max(0, space-columnWidth(label, false)))
	}
	empty(len(rows), labels)
	return result
}

func packedOptions(options []string) []string {
	for i, opt := range options {
		if strings.HasPrefix(opt, "-J") || strings.HasPrefix(opt, "-V") {
			result := append([]string(nil), options...)
			result[i] = "-2V" + opt[2:]
			return result
		}
	}
	return append([]string{"-2V-default-"}, options...)
}
