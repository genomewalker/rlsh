package main

import (
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// Expand the command position once, before expanding operands. A quoted
// name, substitution or array can supply one or several precommands.
func (m *machine) commandFields(cfg *expand.Config, words []*syntax.Word, c *command) ([]string, error) {
	fields := *cfg
	var prefix, pending []string
	next := func() error {
		values, err := arrayFields(&fields, words[0])
		words = words[1:]
		pending = append(pending, values...)
		return err
	}
	forced, login := false, false
	for {
		if len(pending) == 0 {
			if len(words) == 0 {
				return prefix, nil
			}
			words = jobWords(words)
			if err := next(); err != nil {
				return nil, err
			}
			continue
		}
		name := pending[0]
		if !m.disabledBuiltins[name] && (forced || !m.hasFunction(name)) {
			switch name {
			case "builtin":
				forced = true
				pending = pending[1:]
				continue
			case "-":
				// Like exec -l, but without replacing the shell.
				forced, login = false, true
				pending = pending[1:]
				continue
			case "noglob":
				// Consume builtin along with noglob. Its operand may
				// itself be a function or an external command.
				forced = false
				fields.ReadDir2 = nil
				pending = pending[1:]
				continue
			case "exec":
				// Keep exec and its options for the normal replacement
				// path. Its command can start with further modifiers.
				forced = false
				prefix = append(prefix, name)
				pending = pending[1:]
				if login {
					// A preceding dash ends exec option parsing.
					prefix = append(prefix, "-")
					continue
				}
				for {
					_, rest, err := parseExec(pending)
					if err == nil && len(rest) > 0 {
						prefix = append(prefix, pending[:len(pending)-len(rest)]...)
						pending = rest
						break
					}
					if len(words) == 0 || err != nil && err != errExecCommand && err != errExecName {
						// The execution path diagnoses incomplete and invalid options.
						return append(prefix, pending...), nil
					}
					if err := next(); err != nil {
						return nil, err
					}
				}
				continue
			}
		}
		if forced {
			prefix = append(prefix, "builtin")
			if !m.hasBuiltin(name) {
				return append(prefix, name), nil
			}
		}
		if login {
			c.execOpts = &execOptions{login: true}
			c.execName = name
		}
		prefix = append(prefix, pending...)
		var args []string
		var err error
		if name == "hash" {
			args, err = hashFields(&fields, words)
		} else if name == "private" && len(pending) == 1 {
			// private uses ordinary argument expansion. Keep literal provenance
			// aligned even when earlier words expand to zero or many fields.
			for _, w := range words {
				values, e := arrayFields(&fields, w)
				if e != nil {
					return nil, e
				}
				args = append(args, values...)
				for range values {
					if len(values) == 1 {
						c.numericWords = append(c.numericWords, w)
					} else {
						c.numericWords = append(c.numericWords, nil)
					}
				}
			}
		} else {
			args, err = arrayFields(&fields, words...)
		}
		return append(prefix, args...), err
	}
}
