package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/chzyer/readline"
	"github.com/chzyer/readline/runes"
)

const promptCommands = "fn bind agent work goal compare budget brief again flow jobs wait disown fg bg cd exit export unset print alias pwd set true false if then elif else fi case esac for in while until do done break continue cap path-unique"

type completionWord struct {
	start   int
	text    string
	command string
	args    int
	redir   bool
	quote   rune
	escape  bool
}

func (m *machine) complete(line []rune, pos int) ([][]rune, int) {
	if pos < 0 || pos > len(line) {
		return nil, 0
	}
	word, ok := scanCompletionWord(line[:pos])
	if !ok {
		return nil, 0
	}
	if pos < len(line) && (word.quote != 0 || word.escape || !strings.ContainsRune(" \t|;&<>", line[pos])) {
		return nil, 0
	}
	names := make(map[string]struct{})
	add := func(name string) {
		if strings.HasPrefix(name, word.text) && utf8.ValidString(name) &&
			strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) < 0 {
			names[name] = struct{}{}
		}
	}
	command := word.command == "" && !word.redir
	switch {
	case command && !strings.ContainsRune(word.text, '/'):
		for _, name := range strings.Fields(promptCommands) {
			add(name)
		}
		for _, name := range m.builtinNames(false) {
			add(name)
		}
		for name := range m.aliasText {
			if !m.disabledAliases[name] {
				add(name)
			}
		}
		for _, name := range m.functionNames() {
			add(name)
		}
		for name := range m.aliases {
			if !m.disabledAliases[name] {
				add(name)
			}
		}
		m.completeExecutables(word.text, add)
	case !word.redir && word.args == 0:
		switch word.command {
		case "agent":
			for _, name := range strings.Fields("run status watch list show doctor") {
				add(name)
			}
		case "work":
			for _, name := range strings.Fields("help manual here on saved inspect export import resume goal list status next stop reopen plan limits advance timeline view verify jobs recover compare again brief json budget packet save agent") {
				add(name)
			}
		}
	}
	if !command || strings.ContainsRune(word.text, '/') {
		completeFiles(word.text, command, add)
	}

	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	out := make([][]rune, 0, len(sorted))
	for _, name := range sorted {
		suffix, ok := word.suffix(name[len(word.text):])
		if !ok {
			continue
		}
		if word.quote != 0 && !strings.HasSuffix(name, "/") {
			suffix += string(word.quote)
		}
		out = append(out, []rune(suffix))
	}

	prefix := line[word.start:pos]
	offset := len(prefix)
	// Readline sizes candidate columns using the rune count of the prefix.
	if runes.WidthAll(prefix) > offset {
		offset = 0
	}
	if m.tty && len(out) > 1 {
		// Readline 1.5.1 cannot enter selection mode with zero columns.
		if width := readline.GetScreenWidth(); width > 0 {
			for _, suffix := range out {
				if offset+runes.WidthAll(suffix)+1 >= width {
					return nil, 0
				}
			}
		}
	}
	return out, offset
}

func (m *machine) completeExecutables(prefix string, add func(string)) {
	seen := make(map[string]bool)
	for _, dir := range filepath.SplitList(m.commandSearchPath()) {
		if dir == "" {
			dir = "."
		}
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || seen[name] || !matchCompletionBase(name, prefix) {
				continue
			}
			seen[name] = true
			// Use the runtime lookup rules, including rejection of implicit
			// relative paths. Stat follows symlinks and rules out special files.
			if path, err := m.commandPath(command{argv: []string{name}}); err == nil {
				if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
					add(name)
				}
			}
		}
	}
}

func completeFiles(prefix string, command bool, add func(string)) {
	dir, base := filepath.Split(prefix)
	path := dir
	if path == "" {
		path = "."
	}
	entries, _ := os.ReadDir(path)
	for _, entry := range entries {
		if !matchCompletionBase(entry.Name(), base) {
			continue
		}
		name := dir + entry.Name()
		info, err := os.Stat(name)
		switch {
		case err == nil && info.IsDir():
			add(name + "/")
		case !command:
			add(name)
		case err == nil && info.Mode().IsRegular():
			if _, err := exec.LookPath(name); err == nil {
				add(name)
			}
		}
	}
}

func matchCompletionBase(name, base string) bool {
	return strings.HasPrefix(name, base) &&
		(!strings.HasPrefix(name, ".") || strings.HasPrefix(base, "."))
}

// Scan only simple shell words. Substitutions and compound word syntax can
// change the quoting context, so leave those lines to the shell parser.
func scanCompletionWord(line []rune) (completionWord, bool) {
	return scanCompletionTokens(line, nil)
}

func scanCompletionTokens(line []rune, visit func(completionWord, int, rune) bool) (completionWord, bool) {
	var word completionWord
	var text strings.Builder
	literal := true
	finish := func(end int) bool {
		if visit != nil {
			word.text = text.String()
			if !visit(word, end, line[end]) {
				return false
			}
		}
		if end > word.start {
			switch {
			case word.redir:
				word.redir = false
			case word.command == "":
				word.command = text.String()
			default:
				word.args++
			}
		}
		word.start = end + 1
		text.Reset()
		literal = true
		return true
	}
	for i := 0; i < len(line); i++ {
		r := line[i]
		var next rune
		if i+1 < len(line) {
			next = line[i+1]
		}
		switch {
		case word.escape:
			if r != '\n' {
				text.WriteRune(r)
			}
			word.escape = false
		case word.quote != 0 && r == word.quote:
			word.quote = 0
		case word.quote == '\'':
			text.WriteRune(r)
		case r == '\\':
			if word.quote == 0 || next == 0 || strings.ContainsRune("\"\\$\x60\n", next) {
				word.escape = true
			} else {
				text.WriteRune(r)
			}
		case r == '$' || r == 0x60:
			if r == 0x60 || strings.ContainsRune("({['", next) {
				return completionWord{}, false
			}
			literal = false
			text.WriteRune(r)
		case word.quote != 0:
			text.WriteRune(r)
		case r == '\'' || r == '"':
			word.quote = r
		case r == '#' && i == word.start:
			return completionWord{}, false
		case r == ' ' || r == '\t':
			if !finish(i) {
				return word, literal
			}
		case strings.ContainsRune("|;&\n", r):
			if !finish(i) {
				return word, literal
			}
			word.command, word.args, word.redir = "", 0, false
		case r == '<' || r == '>':
			if r == '<' && next == '<' || next == '(' {
				return completionWord{}, false
			}
			if !finish(i) {
				return word, literal
			}
			word.redir = true
		case strings.ContainsRune("()", r):
			return completionWord{}, false
		default:
			if strings.ContainsRune("*?[{", r) || r == '~' && i == word.start {
				literal = false
			}
			text.WriteRune(r)
		}
	}
	word.text = text.String()
	return word, literal
}

func (word completionWord) suffix(rest string) (string, bool) {
	return word.quoteSuffix(rest, false)
}

func (word completionWord) quoteSuffix(rest string, candidate bool) (string, bool) {
	var result strings.Builder
	if word.escape {
		r, n := utf8.DecodeRuneInString(rest)
		if n == 0 || word.quote == '"' && !strings.ContainsRune("\"\\$\x60", r) {
			return "", false
		}
		result.WriteRune(r)
		rest = rest[n:]
	}
	for i, r := range rest {
		switch word.quote {
		case '\'':
			if r == '\'' {
				result.WriteString("'\\''")
				continue
			}
		case '"':
			if strings.ContainsRune("\"\\$\x60", r) {
				result.WriteByte('\\')
			}
		default:
			if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune("_./-", r) && !(candidate && (strings.ContainsRune(":@%+", r) || (r == '~' || r == '=') && i > 0)) {
				result.WriteByte('\\')
			}
		}
		result.WriteRune(r)
	}
	return result.String(), true
}
