package main

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"
)

// A pipeline stage gets only the values required for prompt expansion.
// Neither prompt text nor a value inserted into it is shell source.
const promptStage = "--prompt-print-stage"

type promptContext struct {
	BSDEcho                                             bool     `json:",omitempty"`
	Unnamed                                             bool     `json:",omitempty"`
	Operands                                            []string `json:",omitempty"`
	Percent, Bang, ByteMode                             bool
	Status, Line, FileLine, Depth, Jobs, Level, Columns int
	Source, Dir, Home, Term                             string
}

func (m *machine) printContext(a []string) *promptContext {
	if a[0] == "echo" && m.extra.bsdEcho {
		return &promptContext{BSDEcho: true}
	}
	if a[0] == "print" {
		if opt, _, _ := parsePrint(a[1:]); opt.prompt || opt.auto || opt.cols > 0 || opt.tabWidth != nil {
			return m.promptContext()
		}
	}
	return nil
}
func (m *machine) promptContext() *promptContext {
	if m == nil {
		m = &machine{}
	}
	dir, _ := m.lookupVar("PWD")
	if dir == "" {
		dir, _ = os.Getwd()
	}
	home, _ := m.lookupVar("HOME")
	term, _ := m.lookupVar("TERM")
	level, _ := m.lookupVar("SHLVL")
	l, _ := strconv.Atoi(level)
	cols, _ := m.lookupVar("COLUMNS")
	columns, _ := strconv.Atoi(cols)
	locale := ""
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if locale, _ = m.lookupVar(key); locale != "" {
			break
		}
	}
	source := m.sourceName
	if source == "" {
		source = "rlsh"
	}
	return &promptContext{Columns: columns, ByteMode: locale == "C" || locale == "POSIX", Percent: !m.extra.noPromptPercent, Bang: m.extra.promptBang, Status: m.status,
		Line: m.sourceLine, FileLine: m.sourceLine - m.sourceBase, Depth: len(m.trace.Frames), Jobs: len(m.jobs), Level: l + 1,
		Source: source, Dir: dir, Home: home, Term: term}
}

func (p *promptContext) path(named bool) string {
	d := p.Dir
	if named && p.Home != "" && (d == p.Home || strings.HasPrefix(d, p.Home+"/")) {
		d = "~" + d[len(p.Home):]
	}
	return d
}

func promptParts(s, sep string, n int) string {
	if n == 0 {
		return s
	}
	base := strings.TrimPrefix(s, sep)
	parts := strings.Split(base, sep)
	if n >= len(parts) || -n >= len(parts) {
		return s
	}
	if n < 0 {
		return strings.TrimSuffix(s, base) + strings.Join(parts[:-n], sep)
	}
	return strings.Join(parts[len(parts)-n:], sep)
}

func (p *promptContext) test(code byte, n, width int) (bool, bool) {
	switch code {
	case '?':
		return p.Status == n, true
	case '#':
		return os.Geteuid() == n, true
	case 'g':
		return os.Getegid() == n, true
	case '!':
		return os.Geteuid() == 0, true
	case 'j':
		return p.Jobs >= n, true
	case 'L':
		return p.Level >= n, true
	case 'l':
		if p.Columns > 0 {
			width %= p.Columns
		} else {
			// Without a terminal, Zsh restarts the column on each character.
			// Keep control sequences zero-width even with no columns.
			width = min(width, 1)
		}
		if n < 0 {
			return p.Columns-width >= -n, true
		}
		return width >= n, true
	case 'e':
		return p.Depth >= n, true
	case 'v', '_':
		return n <= 0, true
	case 'd', '/', 'C', '~', 'c', '.':
		dir := p.path(strings.ContainsRune("~c.", rune(code)))
		depth := 0
		if dir != "/" && dir != "" {
			depth = 1 + strings.Count(strings.TrimPrefix(dir, "/"), "/")
		}
		return depth >= n, true
	}
	return false, false
}

func (p *promptContext) render(s string) string {
	out := promptOutput{bytes: p.ByteMode}
	p.segment(&out, s, 0, 0, true)
	var b strings.Builder
	for _, r := range out.runs {
		b.WriteString(r.text)
	}
	return b.String()
}

func promptNumber(s string) (int, string) {
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	n := 0
	for len(s) > 0 && s[0] >= '0' && s[0] <= '9' {
		if n < 1000000 {
			n = n*10 + int(s[0]-'0')
		}
		s = s[1:]
	}
	if neg {
		n = -max(n, 1)
	}
	return n, s
}

// Parse both alternatives so nested separators are consumed exactly once.
// Inactive branches generate no output. Limit nesting for arbitrary input.
func (p *promptContext) segment(b *promptOutput, s string, stop byte, depth int, active bool) string {
	var limit promptLimit
	defer func() { limit.finish(b) }()
	for len(s) > 0 {
		c := s[0]
		s = s[1:]
		if stop != 0 && c == stop {
			return s
		}
		if c == '!' && p.Bang {
			c = '0'
			if strings.HasPrefix(s, "!") {
				c = '!'
				s = s[1:]
			}
		}
		if c != '%' || !p.Percent {
			if active {
				i := 0
				for i < len(s) && s[i] != stop && !(s[i] == '%' && p.Percent) && !(s[i] == '!' && p.Bang) {
					i++
				}
				b.write(string([]byte{c}) + s[:i])
				s = s[i:]
			}
			continue
		}
		n, tail := promptNumber(s)
		s = tail
		if len(s) == 0 {
			break
		}
		code := s[0]
		s = s[1:]
		if code == '<' || code == '>' || code == '[' {
			limit.finish(b)
			if n < 0 {
				n = max(1, p.Columns-b.column+n)
			}
			limit, s = parsePromptLimit(code, n, s)
			if limit.unfinished {
				if active && limit.width > 0 {
					b.write(limit.marker)
				}
				limit.width = 0
				return ""
			}
			if !active {
				limit.width = 0
			}
			limit.start, limit.column = len(b.runs), b.column
			continue
		}
		if code == '(' {
			if depth >= 64 {
				return ""
			}
			if len(s) > 0 && s[0] >= '0' && s[0] <= '9' {
				n, s = promptNumber(s)
			}
			if len(s) < 2 || s[1] == 0 {
				return ""
			}
			yes, known := p.test(s[0], n, b.column)
			sep := s[1]
			s = p.segment(b, s[2:], sep, depth+1, active && known && yes)
			s = p.segment(b, s, ')', depth+1, active && known && !yes)
			continue
		}
		arg := ""
		if (code == 'F' || code == 'K' || code == 'D') && strings.HasPrefix(s, "{") {
			var ok bool
			arg, s, ok = strings.Cut(s[1:], "}")
			if !ok {
				return ""
			}
			if code == 'D' && arg == "" {
				continue
			}
		}
		if active {
			b.format(code, n, p.escape(code, n, arg))
		}
	}
	return ""
}

func (p *promptContext) escape(c byte, n int, arg string) string {
	switch c {
	case '%', ')':
		return string(c)
	case 'h', '!':
		return "0"
	case '?':
		return strconv.Itoa(p.Status)
	case 'L':
		return strconv.Itoa(p.Level)
	case 'j':
		return strconv.Itoa(p.Jobs)
	case 'e':
		return strconv.Itoa(p.Depth)
	case 'i':
		return strconv.Itoa(p.Line)
	case 'I':
		return strconv.Itoa(p.FileLine)
	case 'N':
		return promptParts(p.Source, "/", n)
	case 'x':
		if p.Depth > 0 {
			return "rlsh"
		}
		return promptParts(p.Source, "/", n)
	case 'l', 'y':
		return "()"
	case '#':
		if os.Geteuid() == 0 {
			return "#"
		}
		return "%"
	case 'n':
		if u, err := user.Current(); err == nil {
			return u.Username
		}
		return os.Getenv("USER")
	case 'm', 'M':
		h, _ := os.Hostname()
		if c == 'M' {
			return h
		}
		if n == 0 {
			n = 1
		}
		return promptParts(h, ".", -n)
	case 'd', '/', '~', 'C', 'c', '.':
		if n == 0 && (c == 'C' || c == 'c' || c == '.') {
			n = 1
		}
		return promptParts(p.path(c == '~' || c == 'c' || c == '.'), "/", n)
	case 'D', 'W', 'w', 'T', 't', '@', '*':
		return promptDate(time.Now(), c, arg)
	case 'F', 'K', 'f', 'k':
		return promptColor(c, n, arg, p.Term)
	}
	if p.Term != "dumb" && p.Term != "" {
		return map[byte]string{'B': "\x1b[1m", 'b': "\x1b[0m", 'S': "\x1b[7m", 's': "\x1b[27m", 'U': "\x1b[4m", 'u': "\x1b[24m", 'E': "\x1b[K"}[c]
	}
	return ""
}

func promptColor(c byte, n int, arg, term string) string {
	base := 30
	if c == 'K' || c == 'k' {
		base = 40
	}
	reset := "\x1b[" + strconv.Itoa(base+9) + "m"
	if c == 'f' || c == 'k' {
		return reset
	}
	if strings.HasPrefix(arg, "#") {
		h := arg[1:]
		if len(h) == 3 {
			h = h[:1] + h[:1] + h[1:2] + h[1:2] + h[2:] + h[2:]
		}
		v, err := strconv.ParseUint(h, 16, 24)
		if err != nil || len(h) != 6 {
			return reset
		}
		return fmt.Sprintf("\x1b[%d;2;%d;%d;%dm", base+8, v>>16, (v>>8)&255, v&255)
	}
	if arg != "" {
		var err error
		n, err = strconv.Atoi(arg)
		if err != nil {
			n = -1
			for i, name := range []string{"black", "red", "green", "yellow", "blue", "magenta", "cyan", "white"} {
				if name == arg {
					n = i
					break
				}
			}
		}
	}
	if n < 0 || n > 255 {
		return reset
	}
	if n < 8 {
		return fmt.Sprintf("\x1b[%dm", base+n)
	}
	if term == "" || term == "dumb" {
		return fmt.Sprintf("\x1b[%d%dm", base/10, n)
	}
	if n < 16 {
		return fmt.Sprintf("\x1b[%dm", base+60+n-8)
	}
	return fmt.Sprintf("\x1b[%d;5;%dm", base+8, n)
}

var dateLayouts = map[byte]string{'Y': "2006", 'y': "06", 'm': "01", 'd': "02", 'e': "_2", 'H': "15", 'M': "04", 'S': "05", 'a': "Mon", 'A': "Monday", 'b': "Jan", 'B': "January", 'I': "03", 'p': "PM", 'z': "-0700", 'Z': "MST", 'T': "15:04:05", 'R': "15:04", 'F': "2006-01-02", 'j': "002", '%': "%"}

func promptDate(t time.Time, c byte, arg string) string {
	switch c {
	case 'T':
		return t.Format("15:04")
	case '*':
		return t.Format("15:04:05")
	case '@', 't':
		return fmt.Sprintf("%2s", t.Format("3")) + t.Format(":04PM")
	case 'w':
		return t.Format("Mon 2")
	case 'W':
		return t.Format("01/02/06")
	}
	if arg == "" {
		return t.Format("06-01-02")
	}
	var out strings.Builder
	for i := 0; i < len(arg); i++ {
		if arg[i] != '%' || i+1 == len(arg) {
			out.WriteByte(arg[i])
			continue
		}
		i++
		switch arg[i] {
		case 's':
			out.WriteString(strconv.FormatInt(t.Unix(), 10))
		case 'w':
			out.WriteString(strconv.Itoa(int(t.Weekday())))
		case 'k':
			fmt.Fprintf(&out, "%2d", t.Hour())
		case 'l':
			fmt.Fprintf(&out, "%2s", t.Format("3"))
		default:
			if layout, ok := dateLayouts[arg[i]]; ok {
				out.WriteString(t.Format(layout))
			} else {
				out.WriteString(arg[i-1 : i+1])
			}
		}
	}
	return out.String()
}
