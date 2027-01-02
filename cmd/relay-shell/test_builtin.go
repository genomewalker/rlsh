package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/chzyer/readline"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// test and [ receive expanded arguments. In particular, neither side of
// an equality is a pattern and numeric comparisons take decimal data.
type testParser struct {
	args  []string
	env   wordEnv
	cmd   string
	err   error
	fatal bool
}

func (m *machine) runTest(argv, pipe []string, status int) {
	p := testParser{cmd: argv[0], args: argv[1:], env: wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc, args: m.args, zero: m.zero, opts: m.options(), status: status, pipeline: pipe}}
	if p.cmd == "[" {
		if n := len(p.args); n == 0 || p.args[n-1] != "]" {
			p.err = errors.New("']' expected")
		} else {
			p.args = p.args[:n-1]
		}
	}
	// The four-argument form negates the entire three-argument test.
	negate := len(p.args) == 4 && p.args[0] == "!"
	if negate {
		p.args = p.args[1:]
	}
	pass := p.or(true, 0)
	if p.err == nil && len(p.args) != 0 {
		p.err = errors.New("too many arguments")
	}
	switch {
	case p.err == errTestSubscript:
		m.invalidTestSubscript()
	case p.err != nil:
		m.reportCommandError(p.cmd, p.err)
		m.status = 2
		if p.fatal {
			m.interrupted = true
			m.status = 1
		}
	case pass == negate:
		m.status = 1
	default:
		m.status = 0
	}
}

// Short-circuit the predicates, but still consume the skipped syntax.
func (p *testParser) or(eval bool, depth int) bool {
	v := p.and(eval, depth)
	for p.err == nil && len(p.args) > 0 && p.args[0] == "-o" {
		p.args = p.args[1:]
		next := p.and(eval && !v, depth)
		v = v || next
	}
	return v
}

func (p *testParser) and(eval bool, depth int) bool {
	v := p.atom(eval, depth)
	for p.err == nil && len(p.args) > 0 && p.args[0] == "-a" {
		p.args = p.args[1:]
		next := p.atom(eval && v, depth)
		v = v && next
	}
	return v
}

func (p *testParser) atom(eval bool, depth int) bool {
	if p.err != nil || len(p.args) == 0 {
		return false
	}
	if depth > 256 {
		p.err = errors.New("condition nested too deeply")
		return false
	}
	a := p.args[0]
	p.args = p.args[1:]
	if len(p.args) == 0 {
		if a == "-t" {
			return eval && readline.IsTerminal(1)
		}
		return a != ""
	}
	op := p.args[0]
	if len(p.args) >= 2 {
		switch op {
		case "=", "==", "!=", "-nt", "-ot", "-ef", "-eq", "-ne", "-le", "-lt", "-ge", "-gt":
			b := p.args[1]
			p.args = p.args[2:]
			return eval && p.binary(a, op, b)
		}
	}
	// With two arguments a unary predicate consumes even an operator
	// as its operand. Logical operators otherwise delimit string tests.
	if len(p.args) == 1 && strings.HasPrefix(a, "-") && a != "-a" && a != "-o" {
		p.args = p.args[1:]
		return eval && p.unary(a, op)
	}
	if op == "-a" || op == "-o" {
		if a != "(" && !(a == "!" && len(p.args) == 1) {
			return a != ""
		}
	}
	switch a {
	case "!":
		return !p.atom(eval, depth+1)
	case "(":
		if len(p.args) >= 2 && (op == ")" || op == "-a" || op == "-o") {
			p.err = errors.New("parse error")
			return false
		}
		v := p.or(eval, depth+1)
		if p.err == nil {
			if len(p.args) == 0 || p.args[0] != ")" {
				p.err = errors.New("argument expected")
			} else {
				p.args = p.args[1:]
			}
		}
		return v
	case "-o", "-a", ")":
		p.err = errors.New("too many arguments")
		return false
	}
	switch op {
	case ")", "(", "!":
		return a != ""
	}
	if strings.HasPrefix(a, "-") {
		p.args = p.args[1:]
		return eval && p.unary(a, op)
	}
	if len(p.args) == 1 {
		p.cmd = ""
		p.err = fmt.Errorf("parse error: condition expected: %s", a)
	} else if strings.HasPrefix(op, "-") {
		p.args = p.args[2:]
		if eval {
			p.err = fmt.Errorf("unknown condition: %s", op)
		}
	} else {
		p.cmd = ""
		p.err = fmt.Errorf("condition expected: %s", op)
	}
	return false
}

// Diagnose common arithmetic errors without treating arbitrary input as code.
func testMathError(v string, err error) error {
	rest := strings.TrimLeft(v, "0123456789")
	switch {
	case v == ".":
		return errors.New("bad floating point constant")
	case v == "(":
		return errors.New("bad math expression: ')' expected")
	case strings.HasPrefix(v, ")"):
		return fmt.Errorf("bad math expression: operand expected at %c%s'", 96, v)
	case v != "" && strings.ContainsAny(v[len(v)-1:], "+-*/%!&|^~"):
		return errors.New("bad math expression: operand expected at end of string")
	case strings.Contains(err.Error(), "division by zero"):
		return errors.New("division by zero")
	case rest != "" && rest != v && rest[0] != '.':
		return fmt.Errorf("bad math expression: operator expected at %c%s'", 96, rest)
	}
	return nil
}

func (p *testParser) unary(op, v string) bool {
	switch op {
	case "-n":
		return v != ""
	case "-z":
		return v == ""
	case "-v":
		return p.testVariable(v)
	case "-t":
		fd, _, err := integerValue(p.env, v)
		if err != nil {
			p.err = testMathError(v, err)
			if p.err != nil {
				p.cmd = ""
				p.fatal = true
			}
			return false
		}
		return fd >= 0 && fd < 1<<31 && readline.IsTerminal(fd)
	case "-h", "-L":
		f, err := os.Lstat(v)
		return err == nil && f.Mode()&os.ModeSymlink != 0
	case "-r", "-w", "-x":
		return syscall.Access(v, map[string]uint32{"-r": 4, "-w": 2, "-x": 1}[op]) == nil
	case "-b", "-c", "-d", "-e", "-f", "-g", "-G", "-k", "-N", "-O", "-p", "-s", "-S", "-u":
		f, err := os.Stat(v)
		if err != nil {
			return false
		}
		mode := f.Mode()
		switch op {
		case "-e":
			return true
		case "-b":
			return mode&(os.ModeDevice|os.ModeCharDevice) == os.ModeDevice
		case "-c":
			return mode&os.ModeCharDevice != 0
		case "-d":
			return f.IsDir()
		case "-f":
			return mode.IsRegular()
		case "-g":
			return mode&os.ModeSetgid != 0
		case "-k":
			return mode&os.ModeSticky != 0
		case "-p":
			return mode&os.ModeNamedPipe != 0
		case "-s":
			return f.Size() > 0
		case "-S":
			return mode&os.ModeSocket != 0
		case "-u":
			return mode&os.ModeSetuid != 0
		}
		st, ok := f.Sys().(*syscall.Stat_t)
		if !ok {
			return false
		}
		switch op {
		case "-G":
			return int(st.Gid) == os.Getegid()
		case "-O":
			return int(st.Uid) == os.Geteuid()
		case "-N":
			at, _ := globTimes(st)
			return f.ModTime().After(time.Unix(at.Unix()))
		}
	}
	p.err = fmt.Errorf("unknown condition: %s", op)
	return false
}

var errTestSubscript = errors.New("invalid subscript")

// Zsh stops command processing on a malformed -v operand, even when
// the enclosing command leaves status zero. Never run either branch.
func (m *machine) invalidTestSubscript() {
	m.reportCommandError("", errTestSubscript)
	m.interrupted = true
	m.textFailure = subscriptFailure
	m.status = 0
	if m.loopDepth != 0 {
		m.status = 1
	}
}

func (p *testParser) testVariable(word string) bool {
	env := p.env
	name, index, sub := strings.Cut(word, "[")
	if !sub {
		switch name {
		case "@":
			return false
		case "ZSH_VERSION", "-", "status":
			return true
		}
		return env.rawVariable(name).Set
	}
	if !strings.HasSuffix(index, "]") {
		return false
	}
	index = index[:len(index)-1]
	v := env.Get(name)
	if index == "" && v.IsSet() {
		p.err = errTestSubscript
		return false
	}
	// The two literal selectors have different set-test semantics.
	if index == "*" {
		return v.Set
	}
	if index == "@" {
		return v.Set && v.Kind == expand.String
	}
	switch v.Kind {
	case expand.Indexed:
		// A variable index can supply a number, never another expression.
		if ref, ok := strings.CutPrefix(index, "$"); ok {
			if strings.HasPrefix(ref, "{") && strings.HasSuffix(ref, "}") {
				ref = ref[1 : len(ref)-1]
			}
			if !namePattern.MatchString(ref) {
				return false
			}
			index = strings.TrimSpace(env.Get(ref).Str)
			if _, err := strconv.Atoi(index); err != nil {
				return false
			}
		}
		n, _, err := integerValue(env, index)
		if err != nil {
			return false
		}
		i, err := arrayOffset(strconv.Itoa(n), len(v.List))
		return err == nil && i >= 0 && i < len(v.List)
	case expand.Associative:
		// Expand variable references once. A resulting * or @ is a key.
		index = strings.TrimPrefix(index, "(e)")
		if strings.Contains(index, "$") {
			param := &syntax.ParamExp{Param: &syntax.Lit{Value: name}}
			key, err := searchPattern(&expand.Config{Env: env}, param, index)
			if err != nil {
				return false
			}
			index = key
		}
		if name == "options" && env.assoc[name] == nil && (env.machine == nil || !env.machine.localParameter(name)) {
			_, ok := env.optionSubscript(index)
			return ok
		}
		_, ok := v.Map[index]
		return ok
	}
	return false
}

func (p *testParser) integer(s string) (int, error) {
	raw := strings.TrimLeft(s, " \t\r\n\v\f")
	digits := raw
	negative := strings.HasPrefix(digits, "-")
	if negative || strings.HasPrefix(digits, "+") {
		digits = digits[1:]
	}
	if digits == "" {
		return 0, nil
	}
	if strings.Trim(digits, "0123456789") != "" {
		return 0, fmt.Errorf("integer expression expected: %s", s)
	}
	// Zsh checks the signed limit on the last digit. Earlier digits
	// can use the full unsigned width until the next would overflow.
	var n uint
	for i := 0; i < len(digits); i++ {
		limit := ^uint(0)
		if i == len(digits)-1 {
			limit >>= 1
			if negative {
				limit++
			}
		}
		digit := uint(digits[i] - '0')
		if n > (limit-digit)/10 {
			p.env.machine.reportCommandError("", fmt.Errorf("number truncated after %d digits: %s", i, digits))
			break
		}
		n = n*10 + digit
	}
	if negative {
		return -int(n), nil
	}
	return int(n), nil
}

func (p *testParser) binary(a, op, b string) bool {
	switch op {
	case "=", "==":
		return a == b
	case "!=":
		return a != b
	case "-nt", "-ot", "-ef":
		return testFiles(a, op, b)
	}
	i, err := p.integer(a)
	if err != nil {
		p.err = err
		return false
	}
	j, err := p.integer(b)
	if err != nil {
		p.err = err
		return false
	}
	return compareNumbers(i, op, j)
}

func compareNumbers[T int | float64](i T, op string, j T) bool {
	switch op {
	case "-eq":
		return i == j
	case "-ne":
		return i != j
	case "-le":
		return i <= j
	case "-lt":
		return i < j
	case "-ge":
		return i >= j
	case "-gt":
		return i > j
	}
	return false
}
