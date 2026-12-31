package main

import (
	"errors"
	"strings"
)

// Treat command text as data. Never parse an expansion as an executable
// program, even when it contains substitutions, pipelines or redirects.
type textGroup struct {
	end    byte
	opaque bool // retain quotes inside command substitutions
}

func textOperator(s string) string {
	switch s[0] {
	case '\n':
		return ";"
	case ';', '&', '|', '>', '<':
		for _, op := range []string{"&>>!", "&>>|", ">>&!", ">>&|", "<<<", "<<-", ">&!", ">&|", ">>!", ">>|", ">>&", "&>>", "&>!", "&>|", ";|", ";;", ";&", "&&", "||", "|&", "&!", "&|", "&>", "<<", "<&", "<>", ">>", ">&", ">|", ">!"} {
			if strings.HasPrefix(s, op) {
				switch op {
				case "&>>":
					return ">>&"
				case "&>>!", "&>>|":
					return ">>&|"
				case ">&!", ">&|":
					return "&>|"
				}
				return strings.ReplaceAll(op, "!", "|")
			}
		}
		return s[:1]
	}
	return ""
}

func commandText(s string, split bool, limit int) ([]string, error) {
	return scanCommandText(s, split, limit, "")
}

func scanCommandText(s string, split bool, limit int, opts string) ([]string, error) {
	keepComments := strings.Contains(opts, "c")
	comments := keepComments || strings.Contains(opts, "C")
	omitNewlines := strings.Contains(opts, "n")
	lineStart := 0
	var words []string
	var word strings.Builder
	var groups []textGroup
	flush := func() {
		if word.Len() > 0 {
			words = append(words, word.String())
			word.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		if len(words) > limit {
			return nil, errors.New("too many command fields")
		}
		if len(groups) > 128 {
			return nil, errors.New("command text nesting limit reached")
		}
		c := s[i]
		var top textGroup
		if len(groups) > 0 {
			top = groups[len(groups)-1]
		}
		raw := split || top.opaque
		if c == top.end && top.end != 0 {
			groups = groups[:len(groups)-1]
			if raw || c != '"' && c != '\'' {
				word.WriteByte(c)
			}
			continue
		}
		if top.end == '\'' {
			word.WriteByte(c)
			continue
		}
		if c == '\\' {
			if i+1 == len(s) {
				if raw {
					word.WriteByte(c)
				}
				continue
			}
			next := s[i+1]
			if next != '\n' {
				if raw || top.end == '"' && !strings.ContainsRune("$\\\"`", rune(next)) {
					word.WriteByte(c)
				}
				word.WriteByte(next)
			}
			i++
			continue
		}
		if top.end == '`' {
			word.WriteByte(c)
			continue
		}
		if c == '`' {
			groups = append(groups, textGroup{c, true})
			word.WriteByte(c)
			continue
		}
		if (c == '$' && i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '{')) ||
			(top.end != '"' && (c == '<' || c == '>') && strings.HasPrefix(s[i+1:], "(")) {
			end := byte(')')
			if s[i+1] == '{' {
				end = '}'
			}
			groups = append(groups, textGroup{end, top.opaque || end == ')'})
			word.WriteString(s[i : i+2])
			i++
			continue
		}
		if top.end == '"' {
			word.WriteByte(c)
			continue
		}
		if c == '$' && strings.HasPrefix(s[i+1:], "'") {
			j := i + 2
			for j < len(s) && s[j] != '\'' {
				if s[j] == '\\' && j+1 < len(s) {
					j++
				}
				j++
			}
			if j == len(s) {
				if !split {
					return []string{s}, nil
				}
				word.WriteString(s[i:])
				break
			}
			if raw {
				word.WriteString(s[i : j+1])
			} else {
				printEscapes(&word, s[i+2:j], false, false)
			}
			i = j
			continue
		}
		if c == '\'' || c == '"' {
			groups = append(groups, textGroup{c, top.opaque})
			if raw {
				word.WriteByte(c)
			}
			continue
		}
		if c == '(' && (top.end == ')' || split && top.end == 0) {
			if top.end == 0 && strings.HasSuffix(word.String(), "=") {
				word.WriteByte(c)
				flush()
				continue
			}
			if top.end == 0 && word.Len() == 0 && !strings.HasPrefix(s[i:], "((") &&
				(len(words) == lineStart || strings.ContainsAny(words[len(words)-1], ";|&")) {
				words = append(words, "(")
				continue
			}
			groups = append(groups, textGroup{')', top.opaque})
		}
		if split && len(groups) == 0 {
			// A comment starts only where a new word could begin. Keep
			// the newline for the operator scanner, even for discarded text.
			if comments && c == '#' && word.Len() == 0 {
				comment, _, _ := strings.Cut(s[i:], "\n")
				if keepComments {
					words = append(words, comment)
				}
				i += len(comment) - 1
				continue
			}
			if c == ' ' || c == '\t' || omitNewlines && c == '\n' {
				flush()
				// Z:n: suppresses the semicolon token but still starts a command.
				if c == '\n' {
					lineStart = len(words)
				}
				continue
			}
			if c == ')' {
				flush()
				words = append(words, ")")
				continue
			}
			if op := textOperator(s[i:]); op != "" {
				if (c == '>' || c == '<') && word.Len() == 1 && word.String()[0] >= '0' && word.String()[0] <= '9' {
					word.WriteString(op)
					flush()
				} else {
					flush()
					words = append(words, op)
				}
				i += len(op) - 1
				continue
			}
		}
		word.WriteByte(c)
	}
	if len(groups) > 128 {
		return nil, errors.New("command text nesting limit reached")
	}
	if !split {
		if len(groups) != 0 {
			return []string{s}, nil
		}
		return []string{word.String()}, nil
	}
	flush()
	if len(words) > limit {
		return nil, errors.New("too many command fields")
	}
	return words, nil
}
