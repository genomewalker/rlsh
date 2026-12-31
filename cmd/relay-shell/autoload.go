package main

import (
	"errors"
	"fmt"
	"io"
	"mvdan.cc/sh/v3/syntax"
	"os"
	"regexp"
	"strings"
	"syscall"
)

// These names may also be printed in a child shell's declaration prelude.
// Never admit arbitrary argument text or path components as program text.
var functionName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_-]*$")

func (m *machine) autoload(argv []string) error {
	eager, unalias, zsh := false, false, false
	for len(argv) > 0 && (strings.HasPrefix(argv[0], "-") || argv[0] == "+X") {
		flag := argv[0]
		argv = argv[1:]
		if flag == "--" {
			break
		}
		if flag == "+X" {
			eager = true
			continue
		}
		for _, f := range flag[1:] {
			switch f {
			case 'U':
				unalias = true
			case 'z':
				zsh = true
			default:
				return fmt.Errorf("autoload: unsupported flag %c", f)
			}
		}
	}
	if len(argv) == 0 {
		return fmt.Errorf("autoload: expected a function name")
	}
	for _, name := range argv {
		if !functionName.MatchString(name) {
			return fmt.Errorf("autoload: invalid function name %q", name)
		}
	}
	if m.lazy == nil {
		m.lazy = map[string]bool{}
	}
	if m.lazyZ == nil {
		m.lazyZ = map[string]bool{}
	}
	for _, name := range argv {
		if m.procedures[name] != nil {
			continue
		}
		m.lazy[name] = unalias
		m.lazyZ[name] = zsh
		if eager {
			if err := m.loadFunction(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Parse the entire file before installing any definition. A file may
// contain a function body, or a single definition of the named function.
func functionFile(name, text string) (*syntax.Stmt, error) {
	var stmts []*syntax.Stmt
	next := func() (string, error) {
		if text == "" {
			return "", io.EOF
		}
		var line string
		line, text, _ = strings.Cut(text, "\n")
		return strings.TrimSuffix(line, "\r"), nil
	}
	for text != "" {
		first, _ := next()
		if line := strings.TrimSpace(first); line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		list, _, err := parseCommand(first, next)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		stmts = append(stmts, list...)
	}
	if len(stmts) == 1 {
		s := stmts[0]
		if f, ok := s.Cmd.(*syntax.FuncDecl); ok && f.Name.Value == name && !s.Background && len(s.Redirs) == 0 {
			return f.Body, nil
		}
	}
	return &syntax.Stmt{Cmd: &syntax.Block{Stmts: stmts}}, nil
}

func (m *machine) loadFunction(name string) error {
	dirs, ok := m.arrays["fpath"]
	if !ok {
		if v, set := m.lookupVar("FPATH"); set {
			dirs = strings.Split(v, ":")
		}
	}
	for _, dir := range dirs {
		if dir == "" {
			dir = "."
		}
		path := dir + "/" + name
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		body, err := functionFile(name, string(data))
		if err != nil {
			return err
		}
		if m.procedures == nil {
			m.procedures = map[string]*syntax.Stmt{}
		}
		if !m.lazy[name] {
			if err := m.expandAliases([]*syntax.Stmt{body}); err != nil {
				return err
			}
		}
		m.procedures[name] = body
		return nil
	}
	return fmt.Errorf("%s: function definition file not found", name)
}
