package main

import (
	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The parser reads $+name as a standalone dollar followed by a literal
// or arithmetic addition. Only reinterpret dollar tokens the lexer saw,
// never dollar signs inside escapes, comments or single quotes. Restrict
// subscripts to names and simple variable references.
var shortPresence = regexp.MustCompile(`^\$\+[a-zA-Z_][a-zA-Z_0-9]*(\[(\$[a-zA-Z_][a-zA-Z_0-9]*|[a-zA-Z_0-9./-]+)\])?`)

func bracePresence(src string, list []*syntax.Stmt) string {
	if !strings.Contains(src, "$+") {
		return src
	}
	var offsets []int
	for _, st := range list {
		syntax.Walk(st, func(n syntax.Node) bool {
			if redir, ok := n.(*syntax.Redirect); ok && redir.Hdoc != nil {
				return false
			}
			lit, ok := n.(*syntax.Lit)
			if ok && lit.Value == "$" {
				at := int(lit.Pos().Offset())
				if at < len(src) && shortPresence.MatchString(src[at:]) {
					offsets = append(offsets, at)
				}
			}
			return true
		})
	}
	if len(offsets) == 0 {
		return src
	}
	sort.Ints(offsets)
	var out strings.Builder
	pos := 0
	for _, at := range offsets {
		if at < pos {
			continue
		}
		match := shortPresence.FindString(src[at:])
		out.WriteString(src[pos:at])
		out.WriteString("${")
		// The arithmetic grammar would interpret an absolute path as division.
		// Only literal keys in the restricted alphabet can enter this branch.
		if prefix, key, ok := strings.Cut(match[1:], "["); ok && strings.Contains(key, "/") {
			out.WriteString(prefix + "['" + key[:len(key)-1] + "']")
		} else {
			out.WriteString(match[1:])
		}
		out.WriteByte('}')
		pos = at + len(match)
	}
	out.WriteString(src[pos:])
	return out.String()
}

func (e wordEnv) specialMap(name string) (map[string]string, bool) {
	m := e.machine
	if m == nil {
		return nil, false
	}
	switch name {
	case "aliases", "builtins", "commands", "functions":
	default:
		return nil, false
	}
	table := map[string]string{}
	switch name {
	case "aliases":
		for k := range m.aliases {
			table[k], _ = m.aliasValue(k)
		}
		for k, v := range m.aliasText {
			table[k] = v
		}
	case "builtins":
		for _, k := range strings.Fields(nativeBuiltins) {
			table[k] = "defined"
		}
	case "functions":
		for k := range m.lazy {
			table[k] = "builtin autoload -X"
		}
		for k, v := range m.functions {
			table[k] = v.body
		}
		for k, v := range m.procedures {
			var b strings.Builder
			if err := syntax.NewPrinter().Print(&b, v); err == nil {
				body := strings.TrimSpace(b.String())
				if strings.HasPrefix(body, "{") && strings.HasSuffix(body, "}") {
					body = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(body[1:len(body)-1]), ";"))
				}
				table[k] = "\t" + body
			}
		}
	case "commands":
		// Individual lookups resolve only the requested executable.
	default:
		return nil, false
	}
	return table, true
}

// Use the same absolute PATH policy as dispatch. Treat keys as data.
func (e wordEnv) externalCommands(key string, single bool) map[string]string {
	out := map[string]string{}
	if single {
		if key != "" && !strings.Contains(key, "/") {
			if p, err := commandPath(command{argv: []string{key}, env: e.assigned}); err == nil {
				out[key] = p
			}
		}
		return out
	}
	for _, dir := range filepath.SplitList(e.Get("PATH").Str) {
		if !filepath.IsAbs(dir) {
			continue
		}
		files, _ := os.ReadDir(dir)
		for _, file := range files {
			k := file.Name()
			if _, ok := out[k]; ok || file.IsDir() {
				continue
			}
			if p, err := exec.LookPath(filepath.Join(dir, k)); err == nil {
				out[k] = p
			}
		}
	}
	return out
}

func (e wordEnv) commandTable(idx string, single bool) (map[string]string, bool) {
	if _, overridden := e.assoc["commands"]; overridden || e.machine == nil {
		return nil, false
	}
	return e.externalCommands(idx, single), true
}

func hasPresence(x syntax.ArithmExpr) bool {
	found := false
	syntax.Walk(x, func(n syntax.Node) bool {
		if pe, ok := n.(*syntax.ParamExp); ok && strings.HasPrefix(pe.Param.Value, "+") {
			found = true
		}
		return !found
	})
	return found
}

func presenceNumber(cfg *expand.Config, p *syntax.ParamExp) (int, error) {
	values, _, _, err := arrayParam(cfg, p, nil, false, false, nil)
	if err != nil {
		return 0, err
	}
	if len(values) == 1 && values[0] == "1" {
		return 1, nil
	}
	return 0, nil
}
