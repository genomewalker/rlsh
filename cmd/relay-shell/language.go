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
	if old := m.types[k]; old != "" && old != kind {
		return errors.New("unset before changing type")
	}
	switch kind {
	case "", "str":
	case arithmeticKind:
		if pathPeer(k) != "" || k == "pipestatus" || k == "PIPESTATUS" {
			return errInteger
		}
		var err error
		v, err = integerValue(wordEnv{machine: m, shell: m.vars, arrays: m.arrays, assoc: m.assoc}, v)
		if err != nil {
			return err
		}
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
		return errors.New("types: int bool str json")
	}
	if e := m.setVar(k, v); e != nil {
		return e
	}
	if m.types == nil {
		m.types = map[string]string{}
	}
	m.types[k] = kind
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
	m.functions[words[1]] = function{words[2:], body}
	return nil
}
