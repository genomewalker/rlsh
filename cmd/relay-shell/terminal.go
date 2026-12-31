package main

import (
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Only the system database is consulted. Neither a shell PATH entry nor a
// user-supplied terminfo program may select a helper or its input files.
var terminalName = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.+-]{0,127}$")
var terminalPadding = regexp.MustCompile("\\$<[0-9.]+[*/]*>")
var terminalConversion = regexp.MustCompile("%(:?[-+# ]?[0-9.]*[doxXcs]|%)")
var terminalNumber = regexp.MustCompile("^[ \t\r\n\v\f]*([+-]?[0-9]+)")

type terminalData struct {
	name         string
	info, legacy map[string]string
}

func terminalOutput(term, path string, args ...string) (string, error) {
	cmd := exec.Command(path, args...)
	cmd.Dir = "/"
	cmd.Env = []string{"LC_ALL=C", "TERM=" + term}
	data, err := cmd.Output()
	return string(data), err
}

// infocmp quotes both field separators and control characters. Its output
// is data, never shell syntax.
func decodeCapability(s string) string {
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i+1 < len(s) {
			switch c {
			case '^':
				i++
				c = s[i] & 31
				if s[i] == '?' {
					c = 127
				}
			case '\\':
				i++
				c = s[i]
				switch c {
				case 'E', 'e':
					c = 27
				case 's':
					c = ' '
				case 'r':
					c = '\r'
				case 'n', 'l':
					c = '\n'
				case 'b':
					c = '\b'
				case 'f':
					c = '\f'
				case 't':
					c = '\t'
				case 'a':
					c = '\a'
				default:
					if c >= '0' && c <= '7' {
						c -= '0'
						for end := i + 3; i+1 < end && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '7'; {
							i++
							c = c*8 + s[i] - '0'
						}
					}
				}
			}
		}
		out.WriteByte(c)
	}
	return out.String()
}

func readTerminal(term string) *terminalData {
	t := &terminalData{name: term}
	if !terminalName.MatchString(term) {
		return t
	}
	listing, err := terminalOutput(term, "/usr/bin/infocmp", "-1", "-I", "-T", "-x")
	if err != nil {
		return t
	}
	t.info = map[string]string{"cols": "80", "lines": "24"}
	t.legacy = map[string]string{}
	for key, cap := range terminalNames {
		if cap.kind == 'b' {
			t.info[key] = "no"
		}
	}
	for line := range strings.SplitSeq(listing, "\n") {
		if !strings.HasPrefix(line, "\t") {
			continue
		}
		line = strings.TrimSuffix(line[1:], ",")
		i := strings.IndexAny(line, "=#@")
		if i < 0 {
			if terminalNames[line].kind == 'b' {
				t.info[line] = "yes"
			}
			continue
		}
		k, v := line[:i], line[i+1:]
		switch line[i] {
		case '=':
			if terminalNames[k].kind == 's' {
				t.info[k] = decodeCapability(v)
			}
		case '#':
			if n, err := strconv.ParseInt(v, 0, 32); err == nil && n >= 0 && terminalNames[k].kind == 'n' {
				t.info[k] = strconv.FormatInt(n, 10)
			}
		}
	}
	for k, v := range t.info {
		if code := terminalNames[k].code; legacyNames[code] == k {
			t.legacy[code] = v
		}
	}
	// ncurses tgetstr("me") removes the alternate charset reset from sgr0.
	if me, ok := t.legacy["me"]; ok {
		if acs := t.info["rmacs"]; acs != "" {
			me = strings.ReplaceAll(me, acs, "")
			if acs == "\033[10m" {
				me = strings.ReplaceAll(me, "\033[0;10m", "\033[0m")
			}
		}
		t.legacy["me"] = strings.ReplaceAll(me, "\033[m", "\033[0m")
	}
	return t
}

func (m *machine) terminalCapabilities() *terminalData {
	term, _ := m.lookupVar("TERM")
	if m.terminalDB == nil || m.terminalDB.name != term {
		m.terminalDB = readTerminal(term)
	}
	return m.terminalDB
}

func terminalKey(k string) string {
	if len(k) > 2 {
		return k[:2]
	}
	return k
}

func (m *machine) echoTerminal(legacy bool, args []string) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return errors.New("not enough arguments")
	}
	t := m.terminalCapabilities()
	if t.info == nil {
		m.status = 1
		return nil
	}
	key := args[0]
	args = args[1:]
	val, ok := t.info[key]
	if legacy {
		code := terminalKey(key)
		val, ok = t.legacy[code]
		if !ok {
			return fmt.Errorf("no such capability: %s", key)
		}
		key = legacyNames[code]
	}
	if !ok {
		return fmt.Errorf("no such terminfo capability: %s", key)
	}
	if terminalNames[key].kind != 's' {
		fmt.Println(val)
		return nil
	}
	if legacy {
		count := 0
		for _, spec := range terminalConversion.FindAllString(val, -1) {
			if spec != "%%" {
				count++
			}
		}
		if len(args) < count {
			return errors.New("not enough arguments")
		}
		if len(args) > count {
			return errors.New("too many arguments")
		}
	}
	if len(args) > 9 {
		return errors.New("too many arguments")
	}
	if len(args) > 0 && strings.Contains(val, "%") {
		// Only a known string capability and normalized decimal integers reach
		// tput. Its command modes (init/reset/longname) are never accepted.
		argv := []string{key}
		for _, s := range args {
			n := 0
			if match := terminalNumber.FindStringSubmatch(s); match != nil {
				n, _ = strconv.Atoi(match[1])
			}
			argv = append(argv, strconv.Itoa(int(int32(n))))
		}
		var err error
		val, err = terminalOutput(t.name, "/usr/bin/tput", argv...)
		if err != nil {
			m.status = 1
			return nil
		}
	}
	fmt.Print(terminalPadding.ReplaceAllString(val, ""))
	return nil
}

type capabilityName struct {
	kind byte
	code string
}

var terminalNames = map[string]capabilityName{}
var legacyNames = map[string]string{}

func init() {
	add := func(kind byte, table string) {
		for _, pair := range strings.Fields(table) {
			code, name := pair[:2], pair[2:]
			terminalNames[name] = capabilityName{kind, code}
			if legacyNames[code] == "" {
				legacyNames[code] = name
			}
		}
	}
	add('b', boolCaps)
	add('n', numCaps)
	add('s', strCaps)
}
