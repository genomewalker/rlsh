package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Commands remain data until the interactive shell reaches a prompt or
// a safe point in the editor. Subshells get their own copy of this list.
type scheduledEvent struct {
	When             int64
	Options, Command string
}

func (m *machine) scheduledValues() []string {
	values := make([]string, len(m.scheduled))
	for i, e := range m.scheduled {
		values[i] = fmt.Sprintf("%d:%s:%s", e.When, e.Options, e.Command)
	}
	return values
}

func scheduleTime(spec string, now time.Time) (int64, bool) {
	spec, relative := strings.CutPrefix(spec, "+")
	number := func(s string) (int64, bool) {
		if s == "" {
			return 0, true
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	}
	h, rest, clock := strings.Cut(spec, ":")
	hours, ok := number(h)
	if !ok {
		return 0, false
	}
	if !clock {
		if relative {
			when := now.Unix() + hours
			return when, hours <= 0 || when >= now.Unix()
		}
		return hours, true
	}
	if !relative {
		if i := strings.IndexAny(rest, "aApP"); i >= 0 {
			if rest[i] == 'p' || rest[i] == 'P' {
				hours += 12
			}
			rest = rest[:i]
		}
	}
	minText, secText, _ := strings.Cut(rest, ":")
	minutes, ok := number(minText)
	seconds, valid := number(secText)
	if !ok || !valid || int64(int32(hours)) != hours || int64(int32(minutes)) != minutes || int64(int32(seconds)) != seconds {
		return 0, false
	}
	offset := hours*3600 + minutes*60 + seconds
	if relative {
		return now.Unix() + offset, true
	}
	current := int64(now.Hour()*3600 + now.Minute()*60 + now.Second())
	if offset < current {
		offset += 86400
	}
	return now.Unix() + offset - current, true
}

func (m *machine) sched(args []string) error {
	// The builtin dispatcher consumes one leading -- before sched
	// processes its own options, including a second --.
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	options := ""
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			break
		}
		if arg == "-o" {
			options = arg
			continue
		}
		if arg == "-" {
			return fmt.Errorf("sched: option expected")
		}
		if arg[1] < '0' || arg[1] > '9' {
			return fmt.Errorf("sched: bad option: -%c", arg[1])
		}
		end := 2
		for end < len(arg) && arg[end] >= '0' && arg[end] <= '9' {
			end++
		}
		n, err := strconv.Atoi(arg[1:end])
		if n == 0 {
			return fmt.Errorf("sched: usage for delete: sched -<item#>.")
		}
		if err != nil || n > len(m.scheduled) {
			return fmt.Errorf("sched: not that many entries")
		}
		m.scheduled = slices.Delete(m.scheduled, n-1, n)
		return nil
	}
	now := time.Now()
	if tz, ok := m.vars["TZ"]; ok {
		if loc, err := time.LoadLocation(tz); err == nil {
			now = now.In(loc)
		}
	}
	if len(args) == 0 {
		for i, e := range m.scheduled {
			prefix := ""
			if e.Options != "" {
				prefix = e.Options + " "
			}
			if strings.HasPrefix(e.Command, "-") {
				prefix += "-- "
			}
			t := time.Unix(e.When, 0).In(now.Location())
			fmt.Printf("%3d %s %2d:%02d:%02d %s%s\n", i+1, t.Format("Mon Jan _2"), t.Hour(), t.Minute(), t.Second(), prefix, e.Command)
		}
		return nil
	}
	if len(args) < 2 {
		return fmt.Errorf("sched: not enough arguments")
	}
	when, ok := scheduleTime(args[0], now)
	if !ok {
		return fmt.Errorf("sched: bad time specifier")
	}
	// Zsh keeps the first entry on equal times, then inserts before ties.
	i := 0
	if len(m.scheduled) > 0 && m.scheduled[0].When <= when {
		i = 1
		for i < len(m.scheduled) && m.scheduled[i].When < when {
			i++
		}
	}
	m.scheduled = slices.Insert(m.scheduled, i, scheduledEvent{when, options, strings.Join(args[1:], " ")})
	return nil
}

func (m *machine) runScheduled(b *widgetBridge) {
	now := time.Now().Unix()
	for len(m.scheduled) > 0 && m.scheduled[0].When <= now && !m.done && !m.interrupted {
		e := m.scheduled[0]
		m.scheduled = m.scheduled[1:]
		redraw := e.Options == "-o" && b != nil
		if redraw {
			b.editor.Clean()
		}
		if err := m.runContextText([]string{"eval", "--", e.Command}, "sched"); err != nil {
			m.fail(err)
		}
		if redraw {
			b.editor.Refresh()
		}
	}
}
