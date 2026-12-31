package main

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
)

// Read the inherited process mask once, before starting shell jobs. Umask has
// no portable read-only operation. Never widen permissions during the read.
func inheritedUmask() int {
	mask := syscall.Umask(0777)
	syscall.Umask(mask)
	return mask
}

func (m *machine) umaskCommand(args []string) error {
	symbolic := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		opt := args[0]
		if startsWithDigit(opt[1:]) {
			break
		}
		args = args[1:]
		if opt == "-" || opt == "--" {
			break
		}
		for _, flag := range opt[1:] {
			if flag != 'S' {
				return fmt.Errorf("bad option: -%c", flag)
			}
			symbolic = true
		}
	}
	switch len(args) {
	case 0:
		if symbolic {
			fmt.Println(symbolicUmask(m.fileMask))
		} else if m.fileMask&0700 != 0 {
			fmt.Printf("0%o\n", m.fileMask)
		} else {
			fmt.Printf("%03o\n", m.fileMask)
		}
		return nil
	case 1:
		mask, err := m.parseUmask(args[0])
		if err != nil {
			return err
		}
		// Commit only after every clause has been checked. Native child
		// stages inherit this through the OS, just like external commands.
		syscall.Umask(mask)
		m.fileMask = mask
		return nil
	default:
		return errors.New("too many arguments")
	}
}

func symbolicUmask(mask int) string {
	var out strings.Builder
	for i, class := range "ugo" {
		if i != 0 {
			out.WriteByte(',')
		}
		out.WriteRune(class)
		out.WriteByte('=')
		for j, perm := range "rwx" {
			if mask&(0400>>(3*i+j)) == 0 {
				out.WriteRune(perm)
			}
		}
	}
	return out.String()
}

var errBadUmask = errors.New("bad umask")

func (m *machine) parseUmask(s string) (int, error) {
	if startsWithDigit(s) {
		if strings.Trim(s, "01234567") != "" {
			return 0, errBadUmask
		}
		var n uint
		for i := range s {
			// Zsh detects unsigned wrap on each step and checks
			// the signed range when it reaches the final digit.
			next := n*8 + uint(s[i]-'0')
			if next < n || (i == len(s)-1 && int(next) < 0) {
				m.reportCommandError("", fmt.Errorf("number truncated after %d digits: %s", i, s))
				break
			}
			n = next
		}
		return int(n) & 07777, nil
	}

	// Symbolic modes describe allowed permissions, the inverse of the mask.
	mask := m.fileMask
	for {
		who := 0
		for len(s) > 0 && strings.IndexByte("ugoa", s[0]) >= 0 {
			switch s[0] {
			case 'u':
				who |= 0700
			case 'g':
				who |= 0070
			case 'o':
				who |= 0007
			case 'a':
				who = 0777
			}
			s = s[1:]
		}
		if who == 0 {
			who = 0777
		}
		if len(s) == 0 {
			return 0, errBadUmask
		}
		op := s[0]
		if op != '+' && op != '-' && op != '=' {
			return 0, fmt.Errorf("bad symbolic mode operator: %c", op)
		}
		perms, rest, more := strings.Cut(s[1:], ",")
		bits := 0
		for _, p := range perms {
			switch p {
			case 'r':
				bits |= 0444
			case 'w':
				bits |= 0222
			case 'x':
				bits |= 0111
			default:
				return 0, fmt.Errorf("bad symbolic mode permission: %c", p)
			}
		}
		switch op {
		case '=':
			mask |= who
			fallthrough
		case '+':
			mask &^= who & bits
		case '-':
			mask |= who & bits
		}
		if !more {
			return mask, nil
		}
		s = rest
	}
}
