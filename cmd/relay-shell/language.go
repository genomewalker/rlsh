package main

import (
	"encoding/json"
	"errors"
	"mvdan.cc/sh/v3/syntax"
	"regexp"
	"strconv"
	"strings"
)

var namePattern = regexp.MustCompile("^[A-Za-z_][A-Za-z_0-9]*$")

type function struct {
	params []string
	body   string
}

// Bind data as environment values, never as fragments of source text.
func (m *machine) assign(k, v, kind string) error {
	return m.assignBase(k, v, kind, 0)
}

func (m *machine) assignBase(k, v, kind string, base int) error {
	return m.assignValue(k, v, kind, base, m.extra.allExport)
}

func (m *machine) assignValue(k, v, kind string, base int, autoExport bool) error {
	old := m.types[k]
	if old != "" && old != kind && !((isIntegerKind(old) || isFloatKind(old)) && (isIntegerKind(kind) || isFloatKind(kind))) {
		return errors.New("unset before changing type")
	}
	if isIntegerKind(kind) {
		if base == 0 {
			base = integerBase(old)
		}
		kind = arithmeticKind
	}
	if isFloatKind(kind) {
		f, err := m.floatValue(v)
		if err != nil {
			return err
		}
		v = rawFloat(f)
	}
	switch kind {
	case "", "str":
	case arithmeticKind:
		if m.tiedPeer(k) != "" || k == "pipestatus" || k == "PIPESTATUS" {
			return errInteger
		}
		n, inferred, err := parseIntegerValue(wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc}, v, true)
		if err != nil {
			return err
		}
		if base == 0 {
			base = inferred
		}
		v = formatInteger(n, base)
		kind = integerKind(base)
	case "int":
		if _, err := strconv.ParseInt(v, 10, 64); err != nil {
			return errors.New("expected integer")
		}
	case "bool":
		if v != "true" && v != "false" {
			return errors.New("expected true or false")
		}
	case "json":
		if !json.Valid([]byte(v)) {
			return errors.New("expected JSON")
		}
	default:
		if !isFloatKind(kind) {
			return errors.New("types: int bool str json")
		}
	}
	if isFloatKind(kind) || isFloatKind(old) {
		if m.types == nil {
			m.types = make(map[string]string)
		}
		m.types[k] = kind
	}
	if e := m.setVar(k, v); e != nil {
		if isFloatKind(kind) || isFloatKind(old) {
			m.types[k] = old
		}
		return e
	}
	if m.types == nil {
		m.types = map[string]string{}
	}
	m.types[k] = kind
	// Apply ALL_EXPORT to user assignments, leaving internal writes and
	// restoration of private variables independent of the current option.
	if autoExport && k != "argv" && pathScalar(k) == "" && m.ties[k].Array != k {
		return m.exportVar(k)
	}
	return nil
}

// Functions are isolated native stages. Only the declared program is parsed.
// Positional input crosses the process boundary as data, including metacharacters.
func (m *machine) define(line string) error {
	head, body, ok := strings.Cut(line, "=")
	words := strings.Fields(head)
	if !ok || len(words) < 2 || strings.TrimSpace(body) == "" {
		return errors.New("fn NAME [PARAM ...] = program")
	}
	seen := map[string]bool{}
	for _, v := range words[1:] {
		if !namePattern.MatchString(v) || seen[v] {
			return errors.New("invalid or duplicate name")
		}
		seen[v] = true
	}
	if _, err := syntax.NewParser().Parse(strings.NewReader(body), ""); err != nil {
		return err
	}
	if m.functions == nil {
		m.functions = map[string]function{}
	}
	m.recordFunction(words[1])
	m.functions[words[1]] = function{words[2:], body}
	return nil
}
