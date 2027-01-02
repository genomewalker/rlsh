package main

import (
	"fmt"
	"os/user"
	"strconv"
	"strings"
	"time"
)

type loginRecord struct {
	name, line, host string
	when             time.Time
}
type loginWatch struct {
	last     time.Time
	previous []loginRecord
}

const defaultWatchFormat = "%n has %a %l from %m."

func watchName(k string) bool { return k == "WATCH" || k == "watch" }

// Unsetting an autoload placeholder removes that name entirely. Once
// loaded, an unset name stays special but is invisible until assigned.
func (m *machine) watchParameter(k string) bool {
	return watchName(k) && m.lazyParams[k] != paramRemoved
}

func (m *machine) activateWatch() {
	active := m.modules().load("zsh/watch")
	for _, k := range []string{"WATCH", "watch"} {
		if m.lazyParams[k] != paramUnloaded {
			continue
		}
		active["p:"+k] = true
		m.markLazyParameter(k, paramLoaded)
		if k == "WATCH" {
			if _, ok := m.lookupVar(k); !ok {
				m.setShell(k, "")
			}
		} else {
			list := []string{}
			if v, ok := m.lookupVar("WATCH"); ok && v != "" && m.watchParameter("WATCH") {
				list = strings.Split(v, ":")
			}
			m.cacheWatch(list)
		}
	}
	if _, ok := m.lookupVar("WATCHFMT"); !ok {
		m.setShell("WATCHFMT", defaultWatchFormat)
	}
	if _, ok := m.lookupVar("LOGCHECK"); !ok {
		if m.types == nil {
			m.types = map[string]string{}
		}
		m.types["LOGCHECK"] = integerKind(0)
		m.setShell("LOGCHECK", "60")
	}
}

func (m *machine) cacheWatch(list []string) {
	if m.arrays == nil {
		m.arrays = map[string][]string{}
	}
	m.arrays["watch"] = list
}

func (m *machine) unsetWatch(k string) error {
	switch m.lazyParams[k] {
	case paramUnloaded:
		m.markLazyParameter(k, paramRemoved)
	case paramLoaded:
		if k == "WATCH" && m.lazyParams["watch"] == paramLoaded {
			m.cacheWatch([]string{})
		}
		if k == "watch" && m.lazyParams["WATCH"] == paramLoaded {
			if err := m.storeScalar("WATCH", ""); err != nil {
				return err
			}
		}
		m.markLazyParameter(k, paramDetached)
	}
	return nil
}

func (m *machine) watchFilters() []string {
	if m.lazyParams["watch"] == paramLoaded {
		return m.arrays["watch"]
	}
	if m.lazyParams["WATCH"] == paramLoaded {
		if v, ok := m.lookupVar("WATCH"); ok && v != "" {
			return strings.Split(v, ":")
		}
	}
	return nil
}

func (m *machine) logUsers(args []string) error {
	m.activateWatch()
	m.modules()["zsh/watch"]["b:log"] = true
	if len(args) != 0 && !(len(args) == 1 && args[0] == "--") {
		return fmt.Errorf("log: too many arguments")
	}
	filters := m.watchFilters()
	if len(filters) == 0 {
		return nil
	}
	rows, err := currentLogins()
	if err != nil {
		return err
	}
	m.watchState = loginWatch{time.Now(), rows}
	for _, r := range rows {
		m.reportLogin(filters, r, true)
	}
	return nil
}

// The first prompt establishes a baseline. An explicit log also resets
// that baseline, but always displays the entire matching snapshot.
func (m *machine) checkLogins(now time.Time) {
	filters := m.watchFilters()
	if len(filters) == 0 {
		m.watchState = loginWatch{}
		return
	}
	raw, _ := m.lookupVar("LOGCHECK")
	interval, _ := strconv.ParseInt(raw, 10, 64)
	w := &m.watchState
	if !w.last.IsZero() && now.Unix()-w.last.Unix() < interval {
		return
	}
	rows, err := currentLogins()
	if err != nil {
		return
	}
	w.update(rows, now, func(r loginRecord, on bool) { m.reportLogin(filters, r, on) })
}

func (w *loginWatch) update(rows []loginRecord, now time.Time, emit func(loginRecord, bool)) {
	if !w.last.IsZero() {
		changes := map[loginRecord]int{}
		for _, r := range w.previous {
			changes[r]--
		}
		for _, r := range rows {
			changes[r]++
		}
		for _, r := range w.previous {
			if changes[r] < 0 {
				changes[r]++
				r.when = now
				emit(r, false)
			}
		}
		for _, r := range rows {
			if changes[r] > 0 {
				changes[r]--
				emit(r, true)
			}
		}
	}
	w.previous, w.last = rows, now
}

func (m *machine) reportLogin(filters []string, r loginRecord, on bool) {
	self := ""
	if filters[0] == "notme" {
		if u, err := user.Current(); err == nil {
			self = u.Username
		}
	}
	if !r.matches(filters, self, wordEnv{machine: m, opts: m.options()}) {
		return
	}
	format, ok := m.lookupVar("WATCHFMT")
	if !ok {
		format = defaultWatchFormat
	}
	term := ""
	if m.tty {
		term, _ = m.lookupVar("TERM")
	}
	fmt.Println(r.format(format, on, term))
}

func (r loginRecord) matches(filters []string, self string, env wordEnv) bool {
	if len(filters) == 0 {
		return false
	}
	switch filters[0] {
	case "all":
		return true
	case "notme":
		if len(filters) == 1 {
			return self != r.name
		}
	}
	for _, s := range filters {
		if s == "" {
			continue
		}
		key := byte(0)
		for {
			i := strings.IndexAny(s, "@%")
			if i < 0 {
				i = len(s)
			}
			subject := r.name
			if key == '@' {
				subject = r.host
			} else if key == '%' {
				subject = r.line
			}
			if i > 0 {
				pat, err := env.compilePattern(s[:i])
				if err != nil || !pat.matches(subject) {
					break
				}
			}
			if i == len(s) {
				return true
			}
			key, s = s[i], s[i+1:]
		}
	}
	return false
}

func (r loginRecord) format(format string, on bool, term string) string {
	short := r.host
	if i := strings.IndexByte(short, '.'); i >= 0 && !strings.Contains(short, ":") && strings.Trim(short, "0123456789.") != "" {
		short = short[:i]
	}
	action := "logged off"
	if on {
		action = "logged on"
	}
	values := map[byte]string{'a': action, 'n': r.name, 'm': short, 'M': r.host, 'l': r.line, '%': "%"}
	p := promptContext{Term: term}
	var out strings.Builder
	// Parse both branches, emitting only the chosen one. Never feed login
	// fields back into the format parser or shell expansion.
	var segment func(byte, int, bool)
	segment = func(stop byte, depth int, emit bool) {
		for len(format) > 0 {
			c := format[0]
			format = format[1:]
			if stop != 0 && c == stop {
				return
			}
			if c == '\\' && depth > 0 && len(format) > 0 {
				c = format[0]
				format = format[1:]
				if emit {
					out.WriteByte(c)
				}
				continue
			}
			if c != '%' || len(format) == 0 {
				if emit {
					out.WriteByte(c)
				}
				continue
			}
			c = format[0]
			format = format[1:]
			if c == '(' && len(format) >= 2 && depth < 64 {
				test, sep := format[0], format[1]
				format = format[2:]
				v, valid := values[test]
				yes := v != ""
				if test == 'a' {
					yes = on
				}
				valid = valid && test != '%'
				segment(sep, depth+1, emit && valid && yes)
				segment(')', depth+1, emit && valid && !yes)
				continue
			}
			arg := ""
			if (c == 'D' || c == 'F' || c == 'K') && strings.HasPrefix(format, "{") {
				if a, rest, ok := strings.Cut(format[1:], "}"); ok {
					arg, format = a, rest
				}
			}
			if !emit {
				continue
			}
			if value, ok := values[c]; ok {
				out.WriteString(value)
				continue
			}
			switch c {
			case 't', '@', 'T', 'w', 'W', 'D':
				v := promptDate(r.when, c, arg)
				if c == 'T' {
					v = strings.TrimPrefix(v, "0")
					if strings.HasPrefix(v, ":") {
						v = "0" + v
					}
				}
				if c == 't' || c == '@' {
					v = strings.TrimLeft(v, " ")
				}
				out.WriteString(v)
			case 'B', 'b', 'U', 'u', 'S', 's', 'F', 'f', 'K', 'k':
				out.WriteString(p.escape(c, 0, arg))
			default:
				out.WriteByte('%')
				out.WriteByte(c)
			}
		}
	}
	segment(0, 0, true)
	return out.String()
}
