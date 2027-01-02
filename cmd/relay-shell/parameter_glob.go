package main

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

type subjectMode uint8

const (
	partialMatch subjectMode = iota
	wholeScalar
	wholeElements
)

// A substitution takes the first successful alternative, even when a
// later alternative could match more characters. # and % instead choose
// the shortest matching prefix and suffix, respectively.
func transformGlob(cfg *expand.Config, env wordEnv, p *syntax.ParamExp, flags paramFlags, expr string, list []string, mode subjectMode) ([]string, error) {
	expr = env.opts.quotePattern(expr)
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
		if mode != partialMatch {
			prefix, suffix = true, true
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
	occurrence := flags.occurrence
	if occurrence <= 1 || prefix || suffix && !short {
		occurrence = 1
	}
	// Count right-to-left starts using a pattern pinned at each start.
	countBack := reverse && occurrence > 1
	if countBack {
		before = "^" + before
	} else if reverse {
		before = "^.*(" + before
		after += ")"
	}
	m, err := env.compilePatternExpr(expr, env.opts.extendedGlob, false, before, after)
	if err != nil {
		return nil, err
	}
	// Exclusions test the matched text, not the surrounding subject.
	// Alternation can defeat ungreedy repetition in shortest matches.
	exact := m.scoped != nil || m.negate || len(m.exclude) > 0 || short && !suffix && strings.Contains(expr, "|")
	if exact {
		m, err = env.compilePathPattern(expr, env.opts.extendedGlob, false)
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
	search := globSearch{zMatcher: m, prefix: prefix, suffix: suffix, short: short,
		reverse: reverse, all: all, exact: exact, replace: p.Repl != nil}
	report := p.Repl == nil && strings.ContainsAny(flags.opts, "MBEN")
	out := make([]string, 0, len(list))
	remaining := 16 << 20
	work := 64 << 20
elements:
	for _, original := range list {
		subject := original
		if bytes {
			subject = matchBytes(original)
		}
		nth := occurrence
		base := 0
		var b strings.Builder
		for {
			bounds, err := search.find(subject, nth, &work)
			if err != nil {
				return nil, err
			}
			nth = 1
			found := bounds != nil
			scanned := 0
			if found {
				scanned = bounds[1]
			} else {
				// Skipped matches update Zsh's captures even when the
				// requested occurrence never arrives. Never evaluate
				// the replacement or report the skipped span on a miss.
				bounds = search.skipped
			}
			if bounds != nil && len(subject) != len(original) {
				runeOffsets(subject, bounds)
			}
			// Captures convert bounds in place to character offsets.
			// Keep the byte span for slicing the original string.
			var start, end int
			if found {
				start, end = bounds[0], bounds[1]
			}
			if bounds != nil && capturing {
				for len(bounds) < 2*(1+m.captures) {
					bounds = append(bounds, -1, -1)
				}
				if _, err := storeCapturesAt(env, original, bounds, m.whole, false, base); err != nil {
					return nil, err
				}
			}
			if !found && !report {
				break
			}
			if report {
				value := flags.trimReport(original, start, end, bytes)
				out = append(out, value)
				remaining -= len(value)
				original = ""
				break
			}
			if p.Repl != nil && capturing {
				replacement, err = arrayLiteral(cfg, p.Repl.With)
				if err != nil {
					return nil, err
				}
			}
			// :/ removes matched elements on an empty replacement.
			// Keep unmatched empty elements and scalar results intact.
			if mode == wholeElements && replacement == "" {
				continue elements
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
			out = append(out, b.String())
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
			if m.scoped != nil {
				if m.scoped(piece) {
					return []int{start, end}, nil
				}
			} else {
				hit := m.include.FindStringSubmatchIndex(piece)
				if (hit != nil) != m.negate && m.allowed(piece) {
					if m.negate {
						return []int{start, end}, nil
					}
					offsetGlobBounds(hit, start)
					return hit, nil
				}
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

type globSearch struct {
	skipped []int
	zMatcher
	prefix, suffix, short, reverse bool
	all, exact, replace            bool
}

// A single replacement considers overlapping starts. A global replacement
// consumes the skipped matches before replacing the remaining occurrences.
func (m *globSearch) find(s string, nth int, work *int) ([]int, error) {
	m.skipped = nil
	prefix, suffix, short, reverse := m.prefix, m.suffix, m.short, m.reverse
	exact, all := m.exact, m.all
	if short && prefix && suffix && (m.include.MatchString("") != m.negate) && m.allowed("") {
		hit := m.include.FindStringSubmatchIndex("")
		if m.negate {
			hit = []int{0, 0}
		}
		offsetGlobBounds(hit, len(s))
		return hit, nil
	}
	if nth == 1 {
		if exact {
			return m.globSpan(s, prefix, suffix, short, reverse, work)
		}
		hit := m.include.FindStringSubmatchIndex(s)
		if hit != nil && reverse {
			hit = hit[2:]
		}
		return hit, nil
	}
	start := 0
	var fallback, emptyEnd []int
	if reverse {
		start = len(s)
	}
	for {
		*work -= len(s) - start + 1
		if *work < 0 {
			return nil, errors.New("pattern search too large")
		}
		var hit []int
		if exact {
			var err error
			hit, err = m.globSpan(s[start:], reverse, suffix, short, false, work)
			if err != nil {
				return nil, err
			}
		} else {
			hit = m.include.FindStringSubmatchIndex(s[start:])
		}
		if hit != nil {
			offsetGlobBounds(hit, start)
			if reverse {
				if start == len(s) {
					emptyEnd = hit
				} else if fallback == nil {
					fallback = hit
				}
				if suffix && start < len(s) {
					return hit, nil
				}
			} else {
				// Global substitution starts replacing at the first zero-width
				// match, except when the entire subject is empty.
				if all && hit[0] == hit[1] {
					if len(s) == 0 {
						return nil, nil
					}
					return hit, nil
				}
				// A shortest search tries an initial empty match separately.
				if short && hit[0] == 0 && hit[1] == 0 {
					nth--
				}
				start = hit[0]
			}
			nth--
			if nth <= 0 {
				return hit, nil
			}
			m.skipped = hit
			if all && hit[1] > start {
				start = hit[1]
				if start == len(s) {
					return nil, nil
				}
				continue
			}
		} else if !reverse {
			return nil, nil
		}
		if reverse {
			if start == 0 {
				if suffix && fallback == nil {
					return emptyEnd, nil
				}
				return fallback, nil
			}
			_, n := utf8.DecodeLastRuneInString(s[:start])
			start -= n
		} else {
			if start == len(s) {
				// A longest single replacement tests the initial empty
				// match last, after all candidate starts are exhausted.
				if m.replace && !short && nth == 1 && hit != nil && hit[0] == hit[1] {
					return m.find("", 1, work)
				}
				return nil, nil
			}
			_, n := utf8.DecodeRuneInString(s[start:])
			start += n
		}
	}
}
