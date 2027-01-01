package main

import (
	"errors"
	"fmt"
	"maps"
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"slices"
)

var errMissingPair = errors.New("missing associative value")

// Keep keys oldest first. Zsh prepends new nodes in a bucket and
// replaces existing values in place. Rehashing visits each chain from
// head to tail and prepends again, reversing ties in the larger table.
type assocOrder struct {
	Keys    []string
	Buckets uint32
}

func (o *assocOrder) addKey(name string, initial uint32) {
	if o.Buckets == 0 {
		o.Buckets = initial
	}
	o.insert(name)
}

func (o *assocOrder) removeKey(name string) {
	if i := slices.Index(o.Keys, name); i >= 0 {
		o.Keys = slices.Delete(o.Keys, i, i+1)
	}
}

func (o *assocOrder) insert(k string) {
	if o.Buckets == 0 {
		o.Buckets = 17
	}
	o.Keys = append(o.Keys, k)
	if len(o.Keys) == 2*int(o.Buckets) {
		o.Buckets *= 4
		slices.Reverse(o.Keys)
	}
}

func (m *machine) rememberOrder(name string, o assocOrder) {
	if o.Buckets == 0 {
		return
	}
	if m.assocOrders == nil {
		m.assocOrders = make(map[string]assocOrder)
	}
	m.assocOrders[name] = o
}

func (m *machine) setAssoc(name string, pairs map[string]string) error {
	return m.setOrderedAssoc(name, pairs, assocOrder{})
}

func (m *machine) setOrderedAssoc(name string, pairs map[string]string, order assocOrder) error {
	if err := m.checkWritable(name); err != nil {
		return err
	}
	if m.ties[name].Scalar != "" || !m.canAssignArray(name) {
		return fmt.Errorf("cannot assign array to %s", name)
	}
	if err := m.prepareArray(name); err != nil {
		return err
	}
	if m.assoc == nil {
		m.assoc = make(map[string]map[string]string)
	}
	m.assoc[name] = pairs
	m.rememberOrder(name, order)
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
func assocAssignment(cfg *expand.Config, a *syntax.Assign, src string, order *assocOrder) (map[string]string, error) {
	pairs := map[string]string{}
	if a.Append || a.Index != nil {
		maps.Copy(pairs, cfg.Env.Get(a.Name.Value).Map)
		if env, ok := cfg.Env.(wordEnv); ok && order != nil && env.machine != nil {
			*order = env.machine.assocOrders[a.Name.Value]
			if prev, ok := env.staged[a.Name.Value]; ok {
				*order = prev.order
			}
			order.Keys = slices.Clone(order.Keys)
			if len(order.Keys) != len(pairs) {
				// A synthetic table has no insertion history.
				*order = assocOrder{}
				order = nil
			}
		}
	}
	put := func(key, value string) {
		if _, exists := pairs[key]; !exists && order != nil {
			order.insert(key)
		}
		pairs[key] = value
	}
	if a.Naked {
		return pairs, nil
	}
	if a.Index != nil && a.Array != nil {
		return nil, declarationError{"", a.Name.Value + ": attempt to set slice of associative array"}
	}
	if a.Index != nil && a.Array == nil {
		v, err := arrayLiteral(cfg, a.Value)
		if err != nil {
			return nil, err
		}
		key, err := assocWriteKey(cfg, a)
		if err != nil {
			return nil, err
		}
		if a.Append {
			v = pairs[key] + v
		}
		put(key, v)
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
				put(k, v)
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
						put(key, v)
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
func aliasAssignment(cfg *expand.Config, a *syntax.Assign, src string, order *assocOrder) (map[string]string, error) {
	if a.Index == nil || a.Array != nil {
		pairs, err := assocAssignment(cfg, a, src, order)
		if err == errMissingPair {
			return nil, declarationError{"", "bad set of key/value pairs for associative array"}
		}
		return pairs, err
	}
	value, err := arrayLiteral(cfg, a.Value)
	if err != nil {
		return nil, err
	}
	key, err := assocWriteKey(cfg, a)
	if err != nil {
		return nil, err
	}
	if a.Append {
		value = cfg.Env.Get(a.Name.Value).Map[key] + value
	}
	return map[string]string{key: value}, nil
}

// A child may receive malformed shell state. Only use an order that is
// a permutation of this table with a reachable bucket count.
func (o assocOrder) valid(a map[string]string) bool {
	return o.validFor(a, 17)
}

func (o assocOrder) validFor(a map[string]string, initial uint32) bool {
	if len(o.Keys) != len(a) || len(a) >= int(o.Buckets)*2 {
		return false
	}
	for n := initial; n <= maxArraySize*2; n *= 4 {
		if n != o.Buckets {
			continue
		}
		seen := make(map[string]bool, len(a))
		for _, k := range o.Keys {
			if _, ok := a[k]; !ok || seen[k] {
				return false
			}
			seen[k] = true
		}
		return true
	}
	return false
}
