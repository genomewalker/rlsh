package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// A unary-looking token can instead stand alone or be the left
// operand of a comparison. Bash consumes the next word (even ]]) as
// its argument. Only disambiguate at confirmed test word positions.
var possibleTestWord = regexp.MustCompile(`-[a-zA-Z](?:[ \t\n]|[&|)<>])`)
var startsComparison = regexp.MustCompile(`^(?:==?|!=|=~|[<>]|-eq|-ne|-le|-lt|-ge|-gt|-nt|-ot|-ef)[ \t\n]+`)

func testWordFollows(tail string) bool {
	if strings.HasPrefix(tail, "&&") || strings.HasPrefix(tail, "||") || strings.HasPrefix(tail, ")") || testEnd(tail) {
		return true
	}
	if loc := startsComparison.FindStringIndex(tail); loc != nil {
		// With no third word, e.g. [[ -n = ]], '=' is the argument.
		arg := tail[loc[1]:]
		return !testEnd(arg) && !strings.HasPrefix(arg, "&&") && !strings.HasPrefix(arg, "||") && !strings.HasPrefix(arg, ")")
	}
	return false
}

func testEnd(s string) bool {
	return strings.HasPrefix(s, "]]") && (len(s) == 2 || strings.ContainsAny(s[2:3], " \t\n;&|()<>"))
}

func (in *commandInput) maskTestWords() {
	if in.disabled["[["] || !strings.Contains(in.rest, "-") {
		return
	}
	start := in.source.Len() + 1 - len(in.rest)
	if start < 0 {
		return
	}
	// Probe all candidates on this line together. Parsing a separate
	// prefix for every token is quadratic and can miss later conditions.
	var probe []byte
	incomplete := -1
	for i := 0; i < len(in.rest); {
		loc := possibleTestWord.FindStringIndex(in.rest[i:])
		if loc == nil {
			break
		}
		at := i + loc[0]
		i = at + 2
		if !testWordFollows(strings.TrimLeft(in.rest[i:], " \t\n")) {
			continue
		}
		if probe == nil {
			in.wordCost += start + len(in.rest)
			if in.wordCost > 8*in.source.Len()+4096 || !strings.Contains(in.source.String(), "[[") {
				return
			}
			probe = append([]byte(in.testPrefix(start)), in.rest...)
		}
		probe[start+at] = '_'
		// An incomplete comparison may leave no tree to inspect. Supply
		// an operand in the disposable probe only, before a comment or EOL.
		tail := strings.TrimLeft(in.rest[i:], " \t")
		if loc := startsComparison.FindStringIndex(tail); loc != nil {
			if strings.IndexByte(tail[:loc[1]], '\n') >= 0 || strings.HasPrefix(tail[loc[1]:], "#") {
				incomplete = start + at
			}
		}
	}
	if probe == nil {
		return
	}
	// Prefer the entire probe. An apparent unfinished comparison can
	// occur inside quoted data before a real condition on the same line.
	f, parseErr := syntax.NewParser(syntax.RecoverErrors(64)).Parse(bytes.NewReader(probe), "")
	var line []byte
	mask := func(lit *syntax.Lit) {
		at := int(lit.Pos().Offset()) - start
		if at < 0 || at+2 > len(in.rest) || start+at+2 > len(probe) || in.rest[at] != '-' || probe[start+at] != '_' || lit.Value != string(probe[start+at:start+at+2]) {
			return
		}
		if line == nil {
			line = []byte(in.rest)
		}
		if in.testWords == nil {
			in.testWords = map[int]string{}
		}
		in.testWords[start+at] = in.rest[at : at+2]
		line[at] = '_'
	}
	visitTestTerms(f.Stmts, true, mask)
	if parseErr != nil && incomplete >= 0 {
		// Complete only the prefix on a failed parse, retaining any
		// later terms already identified by the full probe.
		probe = append(probe[:incomplete+2], " = arg ]]"...)
		prefix, _ := syntax.NewParser(syntax.RecoverErrors(64)).Parse(bytes.NewReader(probe), "")
		visitTestTerms(prefix.Stmts, true, mask)
	}
	if line != nil {
		in.rest = string(line)
	}
}

// Only bare terms and comparison subjects can be ambiguous. Leave
// unary arguments, comparison right operands and quoted data intact.
func visitTestTerms(list []*syntax.Stmt, subjects bool, visit func(*syntax.Lit)) {
	term := func(expr syntax.TestExpr) {
		if w, ok := expr.(*syntax.Word); ok && len(w.Parts) == 1 {
			if lit, ok := w.Parts[0].(*syntax.Lit); ok {
				visit(lit)
			}
		}
	}
	syntax.Walk(&syntax.File{Stmts: list}, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.TestClause:
			term(x.X)
		case *syntax.ParenTest:
			term(x.X)
		case *syntax.UnaryTest:
			if x.Op == syntax.TsNot {
				term(x.X)
			}
		case *syntax.BinaryTest:
			if x.Op == syntax.AndTest || x.Op == syntax.OrTest {
				term(x.X)
				term(x.Y)
			} else if subjects {
				term(x.X)
			}
		}
		return true
	})
}

// Only restore exact words at the same positions in the final tree.
func (in *commandInput) restoreTestWords(list []*syntax.Stmt) error {
	visitTestTerms(list, true, func(lit *syntax.Lit) {
		at := int(lit.Pos().Offset())
		if word := in.testWords[at]; word != "" && lit.Value == "_"+word[1:] {
			lit.Value = word
			delete(in.testWords, at)
		}
	})
	for _, word := range in.testWords {
		return fmt.Errorf("invalid conditional operand: %s", word)
	}
	return nil
}

// A standalone dash is a syntax error even in a short-circuited
// branch. As a comparison operand, unary argument or quoted word it
// remains data. Zsh reports the line of the following token.
func bareTestDash(src string, list []*syntax.Stmt) error {
	var err error
	visitTestTerms(list, false, func(lit *syntax.Lit) {
		if err != nil || lit.Value != "-" {
			return
		}
		at := int(lit.Pos().Offset())
		if at >= len(src) || src[at] != '-' {
			return
		}
		end := skipListSpace(src, at+1)
		for strings.HasPrefix(src[end:], "\\\n") {
			end = skipListSpace(src, end+2)
		}
		pos := syntax.NewPos(uint(end), 1+uint(strings.Count(src[:end], "\n")), uint(end-strings.LastIndexByte(src[:end], '\n')))
		err = syntax.ParseError{Pos: pos, Text: missingComparisonPrefix + "condition expected: -"}
	})
	return err
}
