package main

import (
	"errors"
	"fmt"
	"maps"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

var errMissingPair = errors.New("missing associative value")

func (m *machine) setAssoc(name string, pairs map[string]string) error {
	if err := m.checkWritable(name); err != nil {
		return err
	}
	if m.ties[name].Scalar != "" || m.types[name] != "" || name == "pipestatus" || name == "PIPESTATUS" {
		return fmt.Errorf("cannot assign array to %s", name)
	}
	if err := m.prepareArray(name); err != nil {
		return err
	}
	if m.assoc == nil {
		m.assoc = make(map[string]map[string]string)
	}
	m.assoc[name] = pairs
	return nil
}

// An associative key is text. In particular a bare name does not reference
// another variable, and a dollar expansion is never evaluated as arithmetic.
func assocKey(cfg *expand.Config, expr syntax.ArithmExpr) (string, error) {
	switch x := expr.(type) {
	case *syntax.Word:
		return arrayLiteral(cfg, x)
	case *syntax.UnaryArithm:
		// Option names such as -v and --verbose are literal keys, never
		// negation or a pre-decrement of the variable after the dashes.
		if !x.Post && (x.Op.String() == "-" || x.Op.String() == "--") {
			key, err := assocKey(cfg, x.X)
			return x.Op.String() + key, err
		}
	case *syntax.BinaryArithm:
		if x.Op.String() == "-" || x.Op.String() == "/" || x.Op.String() == "." {
			a, err := assocKey(cfg, x.X)
			if err != nil {
				return "", err
			}
			b, err := assocKey(cfg, x.Y)
			return a + x.Op.String() + b, err
		}
	}
	return "", errors.New("use a literal or variable associative key")
}

// Build a new map so failed updates never change the previous binding.
func assocAssignment(cfg *expand.Config, a *syntax.Assign, src string) (map[string]string, error) {
	pairs := map[string]string{}
	if a.Append || a.Index != nil {
		maps.Copy(pairs, cfg.Env.Get(a.Name.Value).Map)
	}
	if a.Naked {
		return pairs, nil
	}
	if a.Index != nil && a.Array == nil {
		key, err := assocKey(cfg, a.Index)
		if err != nil {
			return nil, err
		}
		v, err := arrayLiteral(cfg, a.Value)
		if err != nil {
			return nil, err
		}
		if a.Append {
			v = pairs[key] + v
		}
		pairs[key] = v
	} else if a.Array != nil && a.Index == nil {
		var key string
		pending := false
		for _, e := range a.Array.Elems {
			if e.Index != nil {
				if pending {
					return nil, errMissingPair
				}
				k, err := assocKey(cfg, e.Index)
				if err != nil {
					return nil, err
				}
				v, err := arrayLiteral(cfg, e.Value)
				if err != nil {
					return nil, err
				}
				if appendEntry(e, src) {
					v = pairs[k] + v
				}
				pairs[k] = v
			} else {
				if e.Value == nil {
					return nil, errors.New("missing associative element")
				}
				fields, err := arrayFields(cfg, e.Value)
				if err != nil {
					return nil, err
				}
				for _, v := range fields {
					if pending {
						pairs[key] = v
					} else {
						key = v
					}
					pending = !pending
				}
			}
			if len(pairs) > maxArraySize {
				return nil, errors.New("array too large")
			}
		}
		if pending {
			return nil, errMissingPair
		}
	} else {
		return nil, errors.New("use associative key/value pairs")
	}
	if len(pairs) > maxArraySize {
		return nil, errors.New("array too large")
	}
	return pairs, nil
}

// Keep indexed writes separate from a replacement. Copying all entries
// back would turn unrelated literal profile aliases into parsed shell text.
func aliasAssignment(cfg *expand.Config, a *syntax.Assign, src string) (map[string]string, error) {
	if a.Index == nil || a.Array != nil {
		pairs, err := assocAssignment(cfg, a, src)
		if err == errMissingPair {
			return nil, declarationError{"", "bad set of key/value pairs for associative array"}
		}
		return pairs, err
	}
	key, err := assocKey(cfg, a.Index)
	if err != nil {
		return nil, err
	}
	value, err := arrayLiteral(cfg, a.Value)
	if err != nil {
		return nil, err
	}
	if a.Append {
		value = cfg.Env.Get(a.Name.Value).Map[key] + value
	}
	return map[string]string{key: value}, nil
}
