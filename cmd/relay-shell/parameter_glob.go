package main

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// A substitution takes the first successful alternative, even when a
// later alternative could match more characters. # and % instead choose
// the shortest matching prefix and suffix, respectively.
func transformGlob(cfg *expand.Config, env wordEnv, p *syntax.ParamExp, flags paramFlags, expr string, list []string) ([]string, error) {
	bytes := byteLocale(env)
	if bytes {
		expr = matchBytes(expr)
	}
	var prefix, suffix, short, all, reverse bool
	if p.Repl != nil {
		// Anchors are source operators. A quoted or expanded marker
		// is data. In this order, #% requires a whole-subject match.
		if w := p.Repl.Orig; w != nil && len(w.Parts) > 0 {
			if lit, ok := w.Parts[0].(*syntax.Lit); ok {
				rest := lit.Value
				rest, prefix = strings.CutPrefix(rest, "#")
				_, suffix = strings.CutPrefix(rest, "%")
				if prefix {
					expr = strings.TrimPrefix(expr, "#")
				}
				if suffix {
					expr = strings.TrimPrefix(expr, "%")
				}
			}
		}
		short = flags.has("S")
		reverse = short && suffix && !prefix
		all = p.Repl.All && !prefix && !suffix
	} else {
		prefix = p.Exp.Op == syntax.RemSmallPrefix || p.Exp.Op == syntax.RemLargePrefix
		suffix = !prefix
		short = p.Exp.Op == syntax.RemSmallPrefix || p.Exp.Op == syntax.RemSmallSuffix
		// With S, # and % select a search direction, not an anchor.
		// The single forms minimize the span at that starting point.
		reverse = suffix && (short || flags.has("S"))
		if flags.has("S") {
			prefix, suffix = false, false
		}
	}
	before, after := "(?:", ")"
	if short && !suffix {
		before = "(?U:"
	}
	if prefix {
		before = "^" + before
	}
	if suffix {
		after += "$"
	}
	if reverse {
		before = "^.*(" + before
		after += ")"
	}
	m, err := compilePatternExpr(expr, env.opts.extendedGlob, false, before, after)
	if err != nil {
		return nil, err
	}
	// Exclusions test the matched text, not the surrounding subject.
	// Alternation can defeat ungreedy repetition in shortest matches.
	exact := m.negate || len(m.exclude) > 0 || short && !suffix && strings.Contains(expr, "|")
	if exact {
		m, err = compileZPattern(expr, env.opts.extendedGlob)
		if err != nil {
			return nil, err
		}
	}
	// Only capture-dependent patterns delay expansion until a match.
	// Ordinary replacements run once even for a miss or an array.
	capturing := !m.negate && (m.whole || m.captures > 0)
	var replacement string
	if p.Repl != nil && !capturing {
		replacement, err = arrayLiteral(cfg, p.Repl.With)
		if err != nil {
			return nil, err
		}
	}
	report := p.Repl == nil && strings.ContainsAny(flags.opts, "MBEN")
	out := make([]string, len(list))
	remaining := 16 << 20
	work := 64 << 20
	for i, original := range list {
		subject := original
		if bytes {
			subject = matchBytes(original)
		}
		base := 0
		var b strings.Builder
		for {
			var bounds []int
			// With both anchors, S tries the empty suffix first.
			if short && prefix && suffix && (m.include.MatchString("") != m.negate) && m.allowed("") {
				bounds = m.include.FindStringSubmatchIndex("")
				if m.negate {
					bounds = []int{0, 0}
				}
				offsetGlobBounds(bounds, len(subject))
			} else if exact {
				bounds, err = m.globSpan(subject, prefix, suffix, short, reverse, &work)
				if err != nil {
					return nil, err
				}
			} else {
				bounds = m.include.FindStringSubmatchIndex(subject)
				if bounds != nil && reverse {
					bounds = bounds[2:]
				}
			}
			found := bounds != nil
			if !found {
				if !report {
					break
				}
				bounds = []int{0, 0}
			}
			scanned := bounds[1]
			if len(subject) != len(original) {
				runeOffsets(subject, bounds)
			}
			start, end := bounds[0], bounds[1]
			if found && capturing {
				for len(bounds) < 2*(1+m.captures) {
					bounds = append(bounds, -1, -1)
				}
				if _, err := storeCapturesAt(env, original, bounds, m.whole, false, base); err != nil {
					return nil, err
				}
			}
			if report {
				out[i] = flags.trimReport(original, start, end, bytes)
				remaining -= len(out[i])
				original = ""
				break
			}
			if p.Repl != nil && capturing {
				replacement, err = arrayLiteral(cfg, p.Repl.With)
				if err != nil {
					return nil, err
				}
			}
			remaining -= start + len(replacement)
			if remaining < 0 {
				return nil, errors.New("substitution result too large")
			}
			b.WriteString(original[:start])
			b.WriteString(replacement)
			// Resume on the original text. Empty matches consume no
			// bytes, so copy one character before trying again.
			if all && start == end && scanned < len(subject) {
				_, size := utf8.DecodeRuneInString(subject[scanned:])
				scanned += size
				if bytes {
					size = 1
				}
				b.WriteString(original[end : end+size])
				remaining -= size
				end += size
			}
			if bytes {
				base += end
			} else {
				base += utf8.RuneCountInString(original[:end])
			}
			original = original[end:]
			subject = subject[scanned:]
			if !all || len(subject) == 0 {
				break
			}
		}
		remaining -= len(original)
		if remaining < 0 {
			return nil, errors.New("substitution result too large")
		}
		if !report {
			b.WriteString(original)
			out[i] = b.String()
		}
	}
	return out, nil
}

// Zsh prints requested fields in MRBEN order regardless of flag order.
// B and E are one-based positions with E just beyond the match. A miss
// reports an empty match at the start and the complete original remainder.
func (f paramFlags) trimReport(s string, start, end int, bytes bool) string {
	var fields []string
	if f.has("M") {
		fields = append(fields, s[start:end])
	}
	if f.has("R") {
		fields = append(fields, s[:start]+s[end:])
	}
	if !bytes {
		end = utf8.RuneCountInString(s[:end])
		start = utf8.RuneCountInString(s[:start])
	}
	if f.has("B") {
		fields = append(fields, strconv.Itoa(start+1))
	}
	if f.has("E") {
		fields = append(fields, strconv.Itoa(end+1))
	}
	if f.has("N") {
		fields = append(fields, strconv.Itoa(end-start))
	}
	return strings.Join(fields, " ")
}

// Try complete spans only when a single regex cannot express the
// priority rule. Bound total input scanned across the entire expansion.
func (m zMatcher) globSpan(s string, prefix, suffix, short, reverse bool, work *int) ([]int, error) {
	start := 0
	if reverse {
		start = len(s)
	}
	for {
		end := len(s)
		if short && !suffix {
			end = start
		}
		for {
			*work -= end - start + 1
			if *work < 0 {
				return nil, errors.New("pattern search too large")
			}
			piece := s[start:end]
			hit := m.include.FindStringSubmatchIndex(piece)
			if (hit != nil) != m.negate && m.allowed(piece) {
				if m.negate {
					return []int{start, end}, nil
				}
				offsetGlobBounds(hit, start)
				return hit, nil
			}
			if suffix {
				break
			}
			if short {
				if end == len(s) {
					break
				}
				_, n := utf8.DecodeRuneInString(s[end:])
				end += n
			} else {
				if end == start {
					break
				}
				_, n := utf8.DecodeLastRuneInString(s[:end])
				end -= n
			}
		}
		if prefix {
			break
		}
		if reverse {
			if start == 0 {
				break
			}
			_, n := utf8.DecodeLastRuneInString(s[:start])
			start -= n
		} else {
			if start == len(s) {
				break
			}
			_, n := utf8.DecodeRuneInString(s[start:])
			start += n
		}
	}
	return nil, nil
}

func offsetGlobBounds(hit []int, start int) {
	for i, pos := range hit {
		if pos >= 0 {
			hit[i] += start
		}
	}
}
