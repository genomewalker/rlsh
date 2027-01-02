package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/user"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// Restrict parser recovery to a trailing qualifier on an existing word.
const (
	qualifierParam = `\$\{[a-zA-Z_][a-zA-Z0-9_]*\}`
	qualifierID    = `[ug](?:[0-9]+|:[a-zA-Z0-9_.-]+:)`
	// Include incomplete numbers so the parser can diagnose a missing
	// operand before a later unknown attribute.
	qualifierCount = `(?:L[pPkKmMgGtT]?|l|[amc][smhdwM]?)[+-]?[0-9]*|d[0-9]*|Y[+-]?[0-9]*`
	qualifierTest  = qualifierCount + "|" + `[NDMn./@*,^prwxAIERWXsSt=UGF-]|%[bc]?|[oO][nmLacNdl]|\[-?[0-9]{1,9}(?:,-?[0-9]{1,9})?\]|` + qualifierID
	// Recognize a complete mode before ownership substitutions. The
	// broader qualifierWord below also admits incomplete modes for diagnostics.
	qualifierMode = `f(?:[+=-]?[0-7?]+|:[a-zA-Z0-9+,=?-]+:|\[[a-zA-Z0-9+,=?-]+\]|/[a-zA-Z0-9+,=?-]+/)`
	qualifierItem = `(?:` + qualifierMode + "|" + qualifierTest + `|` + qualifierParam + `|[ug](?:` + qualifierParam + `|:` + qualifierParam + `:))`
	// Leave quotes, expansions and shell control operators to the parser.
	// After P, f, u or g, exact word boundaries depend on the chosen delimiter.
	qualifierWord   = `(?:f[a-zA-Z0-9_.,+:!#=/@%{}\[\]^*?-]*|[Pug][a-zA-Z0-9_ .,+:!#=/@%{}\[\]^*?-]*)`
	qualifierPath   = `:[a-zA-Z0-9:^_./\[\],=-]*`
	qualifierSyntax = `\((?:#q|` + qualifierPath + `|(?:#q)?(?:` + qualifierItem + `*(?:` + qualifierWord + `)|` + qualifierItem + `+(?:` + qualifierPath + `)?))\)`
)

var qualifierReference = regexp.MustCompile(qualifierParam)
var qualifierData = regexp.MustCompile(`^(?:[ug][0-9]+)+$`)
var qualifierLabel = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)
var qualifierToken = regexp.MustCompile("^(?:" + qualifierTest + ")")

// Only simple scalar references written in a qualifier can supply IDs,
// account names or a list of ownership tests. Never reparse them as shell.
func resolveQualifier(q string, env wordEnv) (string, error) {
	var b strings.Builder
	for {
		pos := qualifierReference.FindStringIndex(q)
		if pos == nil {
			break
		}
		i, j := pos[0], pos[1]
		v := env.Get(q[i+2 : j-1]).Str
		switch {
		case i > 0 && q[i-1] == ':':
			if !qualifierLabel.MatchString(v) {
				return "", fmt.Errorf("invalid account name")
			}
		case i > 0 && (q[i-1] == 'u' || q[i-1] == 'g'):
			if _, err := strconv.ParseUint(v, 10, 32); err != nil {
				return "", fmt.Errorf("invalid account ID")
			}
		default:
			if !qualifierData.MatchString(v) {
				return "", fmt.Errorf("invalid ownership qualifier")
			}
		}
		b.WriteString(q[:i])
		b.WriteString(v)
		q = q[j:]
	}
	return b.String() + q, nil
}

var qualifierPrefix = regexp.MustCompile("^" + qualifierSyntax)
var qualifierSuffix = regexp.MustCompile(qualifierSyntax + "$")

const unknownAttributes = "bhijkqvyzBCHJKQVZ0123456789?<> ;_"

// A plain suffix may start with a valid test and fail later. Preserve
// only literal text for the expansion-time diagnostic. Never consume a
// substitution, a redirect or a control operator during parser recovery.
var diagnosticSuffix = regexp.MustCompile(`^\([a-zA-Z0-9_.*?#/! -]+\)`)

func qualifierAt(src string, at int, afterRange bool) string {
	if group := diagnosticSuffix.FindString(src[at:]); group != "" {
		end := at + len(group)
		trailing := end == len(src) || strings.ContainsRune(" \t\n;|&<>)", rune(src[end]))
		if trailing && at > 0 && !strings.ContainsRune("$;|&(<>{", rune(src[at-1])) {
			attached := !strings.ContainsRune(" \t\n", rune(src[at-1]))
			if !attached && strings.Contains(group, " ") {
				return ""
			}
			if attached && strings.HasPrefix(group, "(#") || (attached || strings.Contains(group, "/")) && unknownAttributeBody(group[1:len(group)-1]) != nil {
				return group
			}
		}
	}
	if at == 0 || !afterRange && strings.ContainsRune(" \t\n;|&(<>{", rune(src[at-1])) {
		return ""
	}
	q := qualifierPrefix.FindString(src[at:])
	// Keep an otherwise invalid attribute as syntax until expansion:
	// with NO_BARE_GLOB_QUAL, x(y) is a pattern matching xy.
	if q == "" && len(src) > at+1 && (strings.ContainsRune(unknownAttributes, rune(src[at+1])) || strings.HasPrefix(src[at:], "(#q")) {
		group := globGroup(src[at:], patternGroup)
		if !strings.ContainsAny(group, "|") && strings.Count(group, "(") == 1 {
			q = group
		}
	}
	if end := at + len(q); end < len(src) && !strings.ContainsRune(" \t\n;|&<>)", rune(src[end])) {
		return ""
	}
	return q
}

// The Bash parser represents *(.) and ?(/) as extended globs. Other
// suffixes, e.g. *.go(N.), arrive as literals after parser recovery.
// Only inspect unquoted syntax. Values from substitutions stay data.
func splitQualifier(w *syntax.Word) (*syntax.Word, string) {
	if len(w.Parts) == 0 {
		return w, ""
	}
	last := len(w.Parts) - 1
	var prefix, suffix string
	switch p := w.Parts[last].(type) {
	case *syntax.ExtGlob:
		if p.Op != syntax.GlobZeroOrMore && p.Op != syntax.GlobZeroOrOne {
			return w, ""
		}
		prefix = p.Op.String()[:1]
		suffix = "(" + p.Pattern.Value + ")"
		if qualifierPrefix.FindString(suffix) != suffix {
			return w, ""
		}
	case *syntax.Lit:
		suffix = qualifierSuffix.FindString(p.Value)
		if suffix == "" {
			return w, ""
		}
		prefix = strings.TrimSuffix(p.Value, suffix)
	default:
		return w, ""
	}
	parts := append([]syntax.WordPart(nil), w.Parts[:last]...)
	if prefix != "" {
		parts = append(parts, &syntax.Lit{Value: prefix})
	}
	return &syntax.Word{Parts: parts}, suffix
}

type qualifierError struct{ error }

type fileTest struct {
	kind           byte
	follow, negate bool
	id             uint32
	permissions    globPermissions
	count          globCount
	device         byte
}

type globCount struct {
	unit      int64
	op        byte
	value     int64
	reference int64
}

// Zsh ages use fixed intervals, including a 30-day month.
var globAgeUnits = map[byte]int64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 7 * 86400, 'M': 30 * 86400}

func parseGlobCount(token string) (globCount, error) {
	c := globCount{unit: 1}
	digits := token[1:]
	if token[0] == 'L' && len(digits) > 0 {
		switch digits[0] {
		case 'p', 'P':
			c.unit = 512
		case 'k', 'K':
			c.unit = 1 << 10
		case 'm', 'M':
			c.unit = 1 << 20
		case 'g', 'G':
			c.unit = 1 << 30
		case 't', 'T':
			c.unit = 1 << 40
		}
		if c.unit > 1 {
			digits = digits[1:]
		}
	}
	if strings.IndexByte("amc", token[0]) >= 0 {
		c.unit = 86400
		if len(digits) > 0 {
			if scale, ok := globAgeUnits[digits[0]]; ok {
				c.unit = scale
				digits = digits[1:]
			}
		}
	}
	if len(digits) > 0 && (digits[0] == '+' || digits[0] == '-') {
		c.op = digits[0]
		digits = digits[1:]
	}
	if digits == "" {
		return c, fmt.Errorf("number expected")
	}
	// Zsh accumulates decimal digits in a signed machine integer.
	for i := 0; i < len(digits); i++ {
		c.value = c.value*10 + int64(digits[i]-'0')
	}
	return c, nil
}

func (c globCount) matches(n int64) bool {
	// Count partial units as a full unit without overflowing at MaxInt64.
	rounded := n / c.unit
	if n%c.unit > 0 {
		rounded++
	}
	return c.compare(rounded)
}

func (c globCount) compare(rounded int64) bool {
	switch c.op {
	case '+':
		return rounded > c.value
	case '-':
		return rounded < c.value
	}
	return rounded == c.value
}

type globModifiers struct {
	before, after       []string
	clauses             [][]fileTest
	dots, null, numeric bool
	mark, markFollow    bool
	limit               int
	order               []globSortKey
	span                string
	paths               []parameterModifier
}

// A bare decimal number is an ID. Delimited text always names an
// account, even when it contains only digits.
func parseGlobAccount(s string) (uint32, string, error) {
	end := 1
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	id, tail := s[1:end], s[end:]
	if id == "" {
		name, rest, err := globWordArgument(s)
		if err != nil {
			return 0, "", fmt.Errorf("missing delimiter for '%c' glob qualifier", s[0])
		}
		tail = rest
		if s[0] == 'u' {
			u, err := user.Lookup(name)
			if err != nil {
				return 0, "", fmt.Errorf("unknown username '%s'", name)
			}
			id = u.Uid
		} else {
			g, err := user.LookupGroup(name)
			if err != nil {
				return 0, "", fmt.Errorf("unknown group")
			}
			id = g.Gid
		}
	}
	n, err := strconv.ParseUint(id, 10, 32)
	return uint32(n), tail, err
}

// Use Unix mode bits here so a fourth octal digit can select setuid,
// setgid and sticky along with the ordinary permissions.
type globPermissions struct {
	required, forbidden uint16
}

func (p *globPermissions) add(op byte, mask, bits uint16) {
	switch op {
	case '+':
		p.required |= bits
	case '-':
		p.forbidden |= bits
	default:
		p.required |= bits
		p.forbidden |= mask &^ bits
	}
}

func globOctalDigit(c byte) bool {
	return c >= '0' && c <= '7' || c == '?'
}

func parseGlobPermissions(s string) (globPermissions, string, error) {
	var p globPermissions
	invalid := fmt.Errorf("invalid mode specification")
	if len(s) < 2 {
		return p, "", invalid
	}
	var spec, tail string
	if globOctalDigit(s[1]) || strings.IndexByte("+-=", s[1]) >= 0 {
		end := 1
		if !globOctalDigit(s[end]) {
			end++
		}
		for end < len(s) && globOctalDigit(s[end]) {
			end++
		}
		spec, tail = s[1:end], s[end:]
	} else {
		var err error
		spec, tail, err = globWordArgument(s)
		if err != nil {
			return p, "", invalid
		}
	}
	for {
		var classes uint16
		for len(spec) > 0 {
			switch spec[0] {
			case 'u':
				classes |= 04700
			case 'g':
				classes |= 02070
			case 'o':
				classes |= 01007
			case 'a':
				classes |= 07777
			default:
				goto operator
			}
			spec = spec[1:]
		}
	operator:
		op := byte('=')
		explicit := len(spec) > 0 && strings.IndexByte("+-=", spec[0]) >= 0
		if explicit {
			op, spec = spec[0], spec[1:]
		}
		var bits uint16
		if classes == 0 {
			// Each supplied digit selects a triplet. Omitted leading
			// digits and ? positions impose no constraint.
			if spec == "" && !explicit {
				return p, "", invalid
			}
			var mask uint16
			for i := 0; i < len(spec); i++ {
				bits, mask = bits<<3, mask<<3
				if spec[i] == '?' {
					continue
				}
				if !globOctalDigit(spec[i]) {
					return p, "", invalid
				}
				bits |= uint16(spec[i] - '0')
				mask |= 7
			}
			mask &= 07777
			p.add(op, mask, bits&mask)
			// An exact numeric suffix limits comparison to its selected
			// triplets. Preserve any contradiction with earlier clauses.
			if op == '=' && p.required&p.forbidden == 0 {
				p.required &= mask
				p.forbidden &= mask
			}
			return p, tail, nil
		}
		// Symbolic clauses are simultaneous requirements, not chmod
		// operations. Contradictions must never match.
		word, rest, more := strings.Cut(spec, ",")
		for _, c := range word {
			switch c {
			case 'r':
				bits |= 0444
			case 'w':
				bits |= 0222
			case 'x':
				bits |= 0111
			case 's':
				bits |= 06000
			case 't':
				bits |= 01000
			default:
				if c < '0' || c > '7' {
					return p, "", invalid
				}
				bits |= uint16(c-'0') * 0111
			}
		}
		p.add(op, classes, bits&classes)
		if !more {
			return p, tail, nil
		}
		spec = rest
	}
}

// P, f, u and g accept delimited arguments. Brackets close with
// their partner, while other delimiters close with themselves.
func globWordArgument(s string) (string, string, error) {
	if len(s) >= 2 {
		end := s[1]
		switch end {
		case '[':
			end = ']'
		case '{':
			end = '}'
		case '<':
			end = '>'
		}
		if arg, tail, ok := strings.Cut(s[2:], string(end)); ok {
			return arg, tail, nil
		}
	}
	return "", "", fmt.Errorf("missing end of string")
}

// Commas start alternative lists of tests. Negation and symlink
// following apply to subsequent tests in the same list.
func parseGlobModifiers(q string, mods globModifiers) (globModifiers, error) {
	var keys []globSortKey
	var clause []fileTest
	var negate, follow bool
	var reference int64
	for rest := strings.TrimPrefix(q[1:len(q)-1], "#q"); rest != ""; {
		if rest[0] == ':' {
			// Zsh applies the recognized prefix, stopping at the first
			// unrecognized modifier or trailing non-modifier text.
			var used int
			mods.paths, used = scanModifiers(rest, true)
			tail := rest[used:]
			if strings.HasPrefix(tail, ":s") || strings.HasPrefix(tail, ":gs") {
				return mods, fmt.Errorf("bad substitution")
			}
			if strings.HasPrefix(tail, ":P") {
				mods.paths = append(mods.paths, parameterModifier{kind: 'A'})
			}
			break
		}
		if rest[0] == 'P' {
			arg, tail, err := globWordArgument(rest)
			if err != nil {
				return mods, err
			}
			if negate {
				mods.after = append(mods.after, arg)
			} else {
				mods.before = append(mods.before, arg)
			}
			rest = tail
			continue
		}
		if rest[0] == 'f' {
			permissions, tail, err := parseGlobPermissions(rest)
			if err != nil {
				return mods, err
			}
			clause = append(clause, fileTest{kind: 'f', negate: negate, follow: follow, permissions: permissions})
			rest = tail
			continue
		}
		if rest[0] == 'u' || rest[0] == 'g' {
			id, tail, err := parseGlobAccount(rest)
			if err != nil {
				return mods, err
			}
			clause = append(clause, fileTest{kind: rest[0], negate: negate, follow: follow, id: id})
			rest = tail
			continue
		}
		token := qualifierToken.FindString(rest)
		if token == "" {
			if strings.ContainsRune(unknownAttributes, rune(rest[0])) || rest[0] == '#' {
				return mods, fmt.Errorf("unknown file attribute: %c", rest[0])
			}
			return mods, fmt.Errorf("invalid glob qualifier")
		}
		rest = rest[len(token):]
		switch token[0] {
		case 'Y':
			if negate {
				mods.limit = 0
				if len(token) > 1 {
					return mods, fmt.Errorf("unknown file attribute: %c", token[1])
				}
				continue
			}
			if len(token) == 1 || token[1] == '+' || token[1] == '-' {
				return mods, fmt.Errorf("number expected")
			}
			n, err := strconv.ParseUint(token[1:], 10, 31)
			if err != nil {
				return mods, fmt.Errorf("value too big: %s%s", token, rest)
			}
			mods.limit = int(n)
		case 'M':
			mods.mark, mods.markFollow = !negate, follow
		case 'n':
			mods.numeric = !negate
		case 'N':
			mods.null = !negate
		case 'D':
			mods.dots = !negate
		case '[':
			mods.span = token[1 : len(token)-1]
		case 'o', 'O':
			for _, key := range keys {
				if key.kind == token[1] {
					return mods, fmt.Errorf("doubled sort specifier")
				}
			}
			keys = append(keys, globSortKey{kind: token[1], reverse: (token[0] == 'O') != negate, follow: follow})
		case '^':
			negate = !negate
		case '-':
			follow = !follow
		case ',':
			if len(clause) > 0 {
				mods.clauses = append(mods.clauses, clause)
			}
			clause = nil
			negate, follow = false, false
		default:
			t := fileTest{kind: token[0], negate: negate, follow: follow}
			switch t.kind {
			case 'l', 'L', 'a', 'm', 'c', 'd':
				count, err := parseGlobCount(token)
				if err != nil {
					return mods, err
				}
				if strings.IndexByte("amc", t.kind) >= 0 {
					// Use the same timestamp for every test and entry in this glob.
					if reference == 0 {
						reference = time.Now().Unix()
					}
					count.reference = reference
				}
				t.count = count
			case '%':
				if len(token) == 2 {
					t.device = token[1]
				}
			case 'U':
				t.kind, t.id = 'u', uint32(os.Geteuid())
			case 'G':
				t.kind, t.id = 'g', uint32(os.Getegid())
			}
			clause = append(clause, t)
		}
	}
	if len(clause) > 0 {
		mods.clauses = append(mods.clauses, clause)
	} else {
		// A trailing alternative with only modifiers leaves the glob
		// unfiltered. Empty alternatives before a test are ignored.
		mods.clauses = nil
	}
	// Y selects from the unsorted stream. Explicit sort keys order
	// only those selected names. Zero restores normal expansion.
	if mods.limit > 0 && len(keys) == 0 {
		keys = []globSortKey{{kind: 'N'}}
	}
	mods.order = keys
	return mods, nil
}

// File.ReadDir preserves filesystem order for oN and for equal sort keys.
func readDirectoryOrder(path string) ([]os.DirEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.ReadDir(-1)
}

type globSortKey struct {
	kind            byte
	reverse, follow bool
}

// Compare nesting at the first differing path component. Different
// subtrees tie here, leaving their order to the next key.
func compareGlobDepth(a, b string) int {
	// MARK_DIRS appends a slash without adding a component.
	a, b = strings.TrimSuffix(a, "/"), strings.TrimSuffix(b, "/")
	for {
		ax, ar, ad := strings.Cut(a, "/")
		bx, br, bd := strings.Cut(b, "/")
		if ad != bd {
			if ad {
				return -1
			}
			return 1
		}
		if !ad || ax != bx {
			return 0
		}
		a, b = ar, br
	}
}

type globMetadata struct {
	size, links, modified, accessed, changed int64
}

func globSortMetadata(fi os.FileInfo) globMetadata {
	st := fi.Sys().(*syscall.Stat_t)
	access, change := globTimes(st)
	return globMetadata{size: fi.Size(), links: int64(st.Nlink), modified: fi.ModTime().UnixNano(), accessed: access.Nano(), changed: change.Nano()}
}

func orderGlob(values []string, order []globSortKey, span string, numeric bool, names map[string]string, locale string) []string {
	unsorted := len(order) > 0 && order[0].kind == 'N'
	if !unsorted && len(order) > 0 && len(values) > 1 {
		var meta, targets map[string]globMetadata
		for _, key := range order {
			if strings.IndexByte("macLl", key.kind) < 0 {
				continue
			}
			if meta == nil {
				meta = make(map[string]globMetadata, len(values))
			}
			if key.follow && targets == nil {
				targets = make(map[string]globMetadata)
			}
		}
		if meta != nil {
			for _, name := range values {
				if fi, err := os.Lstat(name); err == nil {
					meta[name] = globSortMetadata(fi)
					if targets != nil && fi.Mode()&os.ModeSymlink != 0 {
						if target, err := os.Stat(name); err == nil {
							targets[name] = globSortMetadata(target)
						}
					}
				}
			}
		}
		byName := slices.ContainsFunc(order, func(k globSortKey) bool { return k.kind == 'n' })
		// Different names can share a locale key. Preserve the directory
		// stream until after filtering and use the platform sort for ties.
		var keys map[string]string
		if byName && locale != "C" && locale != "POSIX" {
			fields := make([]sortField, len(values))
			for i, path := range values {
				name := path
				if names != nil {
					name = names[path]
				}
				fields[i] = sortField{name, name, path}
			}
			collateFields(locale, fields)
			keys = make(map[string]string, len(values))
			for _, field := range fields {
				keys[field.key] = field.order
			}
		}
		// Zsh sorts the directory stream and emits it backwards. The
		// direction matters when a key compares several entries equal.
		compare := func(a, b string) int {
			aName, bName := a, b
			if names != nil {
				aName, bName = names[a], names[b]
			}
			for _, key := range order {
				x, y := meta[a], meta[b]
				if key.follow {
					if target, ok := targets[a]; ok {
						x = target
					}
					if target, ok := targets[b]; ok {
						y = target
					}
				}
				var c int
				switch key.kind {
				case 'n':
					ak, bk := aName, bName
					if keys != nil {
						ak, bk = keys[aName], keys[bName]
					}
					if numeric {
						c = compareDigits(aName, bName, false, ak, bk)
					} else {
						c = strings.Compare(ak, bk)
					}
				case 'd':
					c = compareGlobDepth(aName, bName)
				case 'l':
					c = cmp.Compare(x.links, y.links)
				case 'L':
					c = cmp.Compare(x.size, y.size)
				case 'm':
					c = cmp.Compare(y.modified, x.modified)
				case 'a':
					c = cmp.Compare(y.accessed, x.accessed)
				case 'c':
					c = cmp.Compare(y.changed, x.changed)
				}
				if c != 0 {
					if key.reverse {
						return c
					}
					return -c
				}
			}
			return 0
		}
		// An unmodified path is a unique tie breaker, so the common
		// name sort can stay entirely in Go.
		if names == nil && keys == nil && byName {
			slices.SortStableFunc(values, compare)
		} else {
			sortWithTies(values, compare)
		}
		slices.Reverse(values)
	}
	if span == "" {
		return values
	}
	index := func(s string) int {
		n, _ := strconv.Atoi(s)
		if n < 0 {
			n += len(values) + 1
		}
		return n
	}
	left, right, pair := strings.Cut(span, ",")
	if !pair {
		right = left
	}
	start, stop := max(1, index(left)), min(len(values), index(right))
	if start > stop {
		return nil
	}
	// Zsh counts unsorted ranges from the end of the directory stream.
	if unsorted {
		return values[len(values)-stop : len(values)-start+1]
	}
	return values[start-1 : stop]
}

// These qualifiers test the stored mode, independent of access by
// the current process. The middle triplet is Zsh's group spelling.
var globModeBits = map[byte]os.FileMode{
	'r': 0400, 'w': 0200, 'x': 0100,
	'A': 0040, 'I': 0020, 'E': 0010,
	'R': 0004, 'W': 0002, 'X': 0001,
	's': os.ModeSetuid, 'S': os.ModeSetgid, 't': os.ModeSticky,
}

func nonemptyDirectory(path string) bool {
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return false
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(1)
	return len(names) > 0
}

func (t fileTest) matches(path string, info os.FileInfo) bool {
	mode := info.Mode()
	switch t.kind {
	case '.':
		return mode.IsRegular()
	case '/':
		return mode.IsDir()
	case '@':
		return mode&os.ModeSymlink != 0
	case '*':
		return mode.IsRegular() && mode.Perm()&0111 != 0
	case 'd':
		return int64(info.Sys().(*syscall.Stat_t).Dev) == t.count.value
	case 'L':
		return t.count.matches(info.Size())
	case 'l':
		return t.count.matches(int64(info.Sys().(*syscall.Stat_t).Nlink))
	case 'F':
		return mode.IsDir() && nonemptyDirectory(path)
	case 'p':
		return mode&os.ModeNamedPipe != 0
	case '=':
		return mode&os.ModeSocket != 0
	case '%':
		switch t.device {
		case 'c':
			return mode&os.ModeCharDevice != 0
		case 'b':
			return mode&(os.ModeDevice|os.ModeCharDevice) == os.ModeDevice
		}
		return mode&os.ModeDevice != 0
	case 'a', 'c', 'm':
		stamp := info.ModTime().Unix()
		if t.kind != 'm' {
			access, change := globTimes(info.Sys().(*syscall.Stat_t))
			if t.kind == 'a' {
				stamp = int64(access.Sec)
			} else {
				stamp = int64(change.Sec)
			}
		}
		// Truncate even future ages toward zero, unlike size units.
		return t.count.compare((t.count.reference - stamp) / t.count.unit)
	case 'f':
		bits := uint16(info.Sys().(*syscall.Stat_t).Mode)
		p := t.permissions
		return bits&p.required == p.required && bits&p.forbidden == 0
	case 'u':
		return info.Sys().(*syscall.Stat_t).Uid == t.id
	case 'g':
		return info.Sys().(*syscall.Stat_t).Gid == t.id
	}
	return mode&globModeBits[t.kind] != 0
}

func (m globModifiers) qualifies(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	var target os.FileInfo
clauses:
	for _, clause := range m.clauses {
		for _, t := range clause {
			entry := info
			if t.follow && info.Mode()&os.ModeSymlink != 0 {
				if target == nil {
					target, err = os.Stat(path)
					if err != nil {
						target = info
					}
				}
				entry = target
			}
			if t.matches(path, entry) == t.negate {
				continue clauses
			}
		}
		return true
	}
	return len(m.clauses) == 0
}

// A trailing simple group in a filename is a bare qualifier even if
// its first attribute is invalid. Groups with alternation or nested
// parentheses are patterns. Leave valid, unsupported tests to their
// existing handling rather than misidentifying them as unknown.
func unknownGlobAttribute(w *syntax.Word, opts optionState) error {
	if len(w.Parts) == 0 {
		return nil
	}
	lit, ok := w.Parts[len(w.Parts)-1].(*syntax.Lit)
	if !ok || !strings.HasSuffix(lit.Value, ")") {
		return nil
	}
	i := strings.LastIndexByte(lit.Value, '(')
	if i < 0 || i > 0 && lit.Value[i-1] == '\\' {
		return nil
	}
	body := lit.Value[i+1 : len(lit.Value)-1]
	if strings.ContainsAny(body, "|)~\\") {
		return nil
	}
	// A leading # can introduce an extended pattern flag. A # after
	// a qualifier has already been consumed is always out of place.
	if strings.HasPrefix(body, "#q") && opts.extendedGlob {
		body = body[2:]
	} else if opts.noBareGlobQual {
		return nil
	} else if strings.HasPrefix(body, "#") && !opts.extendedGlob {
		return qualifierError{fmt.Errorf("unknown file attribute: #")}
	}
	return unknownAttributeBody(body)
}

func unknownAttributeBody(body string) error {
	initial := len(body)
	for body != "" {
		if strings.ContainsRune(unknownAttributes, rune(body[0])) || body[0] == '#' && len(body) < initial {
			return qualifierError{fmt.Errorf("unknown file attribute: %c", body[0])}
		}
		if token := qualifierToken.FindString(body); token != "" {
			if token[0] == 'Y' && (len(token) == 1 || token[1] == '+' || token[1] == '-') {
				return qualifierError{fmt.Errorf("number expected")}
			}
			if strings.IndexByte("Llamcd", token[0]) >= 0 {
				if _, err := parseGlobCount(token); err != nil {
					return qualifierError{err}
				}
			}
			body = body[len(token):]
			continue
		}
		if body[0] == 'o' || body[0] == 'O' {
			switch {
			case len(body) == 2 && body[1] == '+':
				return qualifierError{fmt.Errorf("missing identifier after `+'")}
			case len(body) == 2 && body[1] == 'e':
				return qualifierError{fmt.Errorf("missing end of string")}
			case len(body) == 1 || body[1] != '+' && body[1] != 'e':
				return qualifierError{fmt.Errorf("unknown sort specifier")}
			}
		}
		if body[0] == 'P' {
			_, tail, err := globWordArgument(body)
			if err != nil {
				return qualifierError{err}
			}
			body = tail
			continue
		}
		break
	}
	return nil
}

// With NO_BARE_GLOB_QUAL the parser's *(...) and ?(...) nodes
// are ordinary wildcards followed by a pattern group.
func groupedGlob(w *syntax.Word) *syntax.Word {
	var parts []syntax.WordPart
	for i, p := range w.Parts {
		if g, ok := p.(*syntax.ExtGlob); ok && (g.Op == syntax.GlobZeroOrMore || g.Op == syntax.GlobZeroOrOne) {
			if parts == nil {
				parts = slices.Clone(w.Parts)
			}
			parts[i] = &syntax.Lit{Value: g.Op.String() + g.Pattern.Value + ")"}
		}
	}
	if parts == nil {
		return w
	}
	return &syntax.Word{Parts: parts}
}

// Use the already expanded spelling. Evaluating the word again could
// repeat substitutions, and quoting escapes are not part of the name.
type literalBadGlob string

func (e literalBadGlob) Error() string { return string(e) }

func (o optionState) badGlob(expr, qualifier string) ([]string, error) {
	name := caseUnescape(expr) + qualifier
	if o.noBadPattern {
		return nil, literalBadGlob(name)
	}
	return nil, qualifierError{fmt.Errorf("bad pattern: %s", name)}
}

func globFields(cfg *expand.Config, w *syntax.Word) ([]string, error) {
	opts := *cfg
	env, _ := cfg.Env.(wordEnv)
	// Without its reserved-word meaning, [[ opens an incomplete
	// character class. The single [ test builtin remains a literal.
	if w.Lit() == "[" {
		return []string{"["}, nil
	}
	if cfg.ReadDir2 != nil && env.opts.quotePattern(w.Lit()) == "[[" {
		if env.opts.noBadPattern {
			return []string{"[["}, nil
		}
		return env.opts.badGlob("[[", "")
	}
	pattern, q := splitQualifier(w)
	if cfg.ReadDir2 != nil && env.opts.noBareGlobQual {
		if q != "" && !(env.opts.extendedGlob && strings.HasPrefix(q, "(#q")) {
			pattern, q = w, ""
		}
		pattern = groupedGlob(pattern)
	}
	if cfg.ReadDir2 != nil && q == "" && !env.opts.shGlob {
		if err := unknownGlobAttribute(groupedGlob(w), env.opts); err != nil {
			return nil, err
		}
	}
	if strings.Contains(q, "$") {
		resolved, err := resolveQualifier(q, env)
		if err != nil {
			return nil, qualifierError{err}
		}
		q = resolved
	}
	if cfg.ReadDir2 == nil && q != "" {
		literal, err := expand.Literal(&opts, pattern)
		return []string{literal + q}, err
	}
	// Distinguish zero matches from a file literally named like the pattern.
	opts.NullGlob = true
	original := pattern
	if (env.opts.disabledPatterns != 0 || env.opts.shGlob) && cfg.ReadDir2 != nil {
		pattern = env.opts.globWord(pattern)
		// A word with no remaining operators is data, except when an
		// explicit qualifier requests a filesystem lookup even for a literal.
		if q == "" {
			expr, err := expand.Pattern(&opts, pattern)
			if err != nil {
				return nil, err
			}
			if !patternHasOperators(expr, env.opts.extendedGlob) {
				literal, err := expand.Literal(&opts, original)
				return []string{literal}, err
			}
		}
	}
	mods := globModifiers{numeric: env.opts.numericGlobSort, dots: env.opts.globDots}
	if q == "" && cfg.ReadDir2 != nil && env.opts.markDirs {
		// Mark only generated names. A literal directory stays unchanged.
		for _, part := range pattern.Parts {
			switch v := part.(type) {
			case *syntax.Lit:
				mods.mark = mods.mark || patternHasOperators(v.Value, env.opts.extendedGlob)
			case *syntax.ExtGlob:
				mods.mark = true
			}
		}
	}
	if q != "" {
		var err error
		mods.mark = env.opts.markDirs
		mods, err = parseGlobModifiers(q, mods)
		if err != nil {
			return nil, qualifierError{err}
		}
	}
	locale := shellLocale(env, "LC_COLLATE")
	if opts.ReadDir2 != nil {
		if len(mods.order) == 0 && locale != "C" && locale != "POSIX" {
			mods.order = []globSortKey{{kind: 'n'}}
		}
		if len(mods.order) != 0 {
			opts.ReadDir2 = readDirectoryOrder
		}
	}
	values, err := expandGlob(&opts, pattern, q, mods)
	if name, ok := err.(literalBadGlob); ok {
		return []string{string(name)}, nil
	}
	if err != nil {
		return nil, err
	}
	// Sort a single expansion before applying qualifier spans and
	// reverse order. Equal numeric runs use their original spelling.
	if len(mods.order) == 0 && mods.numeric && len(values) > 1 {
		slices.SortFunc(values, func(a, b string) int { return compareNumbered(a, b, false) })
	}
	if q != "" || mods.mark || len(mods.order) != 0 {
		if strings.HasPrefix(q, "(#q") && !env.opts.extendedGlob {
			return nil, fmt.Errorf("unknown file attribute: #")
		}
		kept := values[:0]
		for _, name := range values {
			if q == "" || mods.limit > 0 || mods.qualifies(name) {
				kept = append(kept, name)
			}
		}
		if len(kept) > 0 {
			// Sort by the modified name, but keep the original path
			// for metadata tests and preserve duplicate basenames.
			var names map[string]string
			if mods.mark || len(mods.paths) != 0 {
				names = make(map[string]string, len(kept))
				for _, path := range kept {
					name := path
					if mods.mark {
						stat := os.Lstat
						if mods.markFollow {
							stat = os.Stat
						}
						if info, e := stat(path); e == nil && info.IsDir() {
							name += "/"
						}
					}
					for _, mod := range mods.paths {
						name, err = mod.apply(name, byteLocale(env))
						if err != nil {
							return nil, err
						}
					}
					names[path] = name
				}
				if len(mods.order) == 0 {
					mods.order = []globSortKey{{kind: 'n'}}
				}
			}
			kept = orderGlob(kept, mods.order, mods.span, mods.numeric, names, locale)
			if names != nil {
				for i, path := range kept {
					kept[i] = names[path]
				}
			}
			// P inserts separate words for each selected filename, after
			// ordering, range selection and filename transformations.
			if width := 1 + len(mods.before) + len(mods.after); width > 1 {
				if len(kept) > maxArraySize/width {
					return nil, fmt.Errorf("too many glob words")
				}
				words := make([]string, 0, width*len(kept))
				for _, name := range kept {
					words = append(words, mods.before...)
					words = append(words, name)
					words = append(words, mods.after...)
				}
				return words, nil
			}
			return kept, nil
		}
		values = kept
	}
	if len(values) > 0 || cfg.NullGlob || mods.null {
		return values, nil
	}
	// The matcher already validated any *(...) or ?(...) group. Keep
	// its original spelling for a non-match or a literal fallback.
	literal, err := expand.Literal(&opts, groupedGlob(original))
	if err != nil {
		return nil, err
	}
	if env.allowUnmatched {
		return []string{literal + q}, nil
	}
	return nil, noMatch(literal + q)
}

// The library globstar walker enters hidden directories and follows
// directory symlinks. Zsh **/ does neither. Keep the written prefix
// (including ./) and follow directory links for ***/ or explicit names.
type globComponent struct {
	pathFilter   string
	pathSwitched bool
	expr         string
	repeat       bool
	requireOne   bool
}

// GLOB_STAR_SHORT shares the last star with the next component.
// **x means **/*x and ***x means ***/*x. Keep an explicit **/ or ***/.
func shortGlobPrefix(parts *[]globComponent, part string, more bool) string {
	for strings.HasPrefix(part, "**") && !(more && (part == "**" || part == "***")) {
		n := 2
		if strings.HasPrefix(part, "***") {
			n = 3
		}
		*parts = append(*parts, globComponent{expr: part[:n]})
		part = part[n-1:]
	}
	return part
}

// A group cannot span directories. With EXTENDED_GLOB, (pattern/)#
// repeats one component, and a second # requires at least one match.
// Validate separators even if an earlier directory will have no matches.
func splitGlobPath(expr string, extended, short bool) ([]globComponent, bool) {
	var parts []globComponent
	start, depth, opening := 0, 0, 0
	exclusion := false
	// Top-level case switches survive a path separator. Keep the
	// recursive ** operator and direct lookups for . and .. intact.
	var inherited, current, inner string
	leadingEnd, switched := 0, false
	component := func(part string, more, repeat bool) string {
		prefix := inherited
		inherited = current
		if !repeat {
			// A flag at the start of the entire pattern does not
			// prevent recognition of the recursive directory operator.
			if extended && start == 0 {
				n := globCasePrefix(part)
				if n > 0 && strings.HasPrefix(part[n:], "**") {
					prefix, part = part[:n], part[n:]
				}
			}
			if short {
				part = shortGlobPrefix(&parts, part, more)
			}
		}
		switch part {
		case "", ".", "..":
			return part
		}
		if more && (part == "**" || part == "***") {
			return part
		}
		return prefix + part
	}
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '\\':
			i++
		case '[':
			if n := globClassEnd(expr[i:]); n >= 0 {
				i += n
			} else {
				return nil, false
			}
		case '(':
			if depth == 0 {
				opening = i
				inner = current
			}
			if extended {
				if n := globCasePrefix(expr[i:]); n > 0 {
					flag := "(#" + expr[i+n-2:i+n]
					switch depth {
					case 0:
						if i == leadingEnd {
							leadingEnd += n
						} else if flag != current {
							switched = true
						}
						current = flag
					case 1:
						// Only a repeated directory exports its inner mode.
						inner = flag
					}
				}
			}
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case '*':
			if extended && strings.HasPrefix(expr[i:], "*#") {
				return nil, false
			}
		case '#':
			// A third repetition marker is invalid except immediately
			// after a directory repetition, handled in the slash case.
			if extended && strings.HasPrefix(expr[i:], "###") {
				return nil, false
			}
		case '~':
			// Outside a group the exclusion consumes the remaining
			// pattern, including slashes. It filters complete pathnames
			// and never selects directories to visit.
			if extended && depth == 0 && i > start && i+1 < len(expr) && (start > 0 || short && strings.HasPrefix(expr[leadingEnd:i], "**") || strings.Contains(expr[i+1:], "/")) {
				part := component(expr[start:i], false, false)
				filter := current + "*" + expr[i:]
				return append(parts, globComponent{expr: part, pathFilter: filter, pathSwitched: switched}), true
			}
			if depth == 1 && i > start+1 {
				exclusion = true
			}
		case '/':
			if depth == 0 {
				part := component(expr[start:i], true, false)
				parts = append(parts, globComponent{expr: part})
			} else {
				if !extended || depth != 1 || opening != start || exclusion || !strings.HasPrefix(expr[i:], "/)#") {
					return nil, false
				}
				current = inner
				part := component(expr[start+1:i], false, true)
				// A third # ends the path at the group body in Zsh.
				if strings.HasPrefix(expr[i:], "/)###") {
					return append(parts, globComponent{expr: part}), true
				}
				one := strings.HasPrefix(expr[i:], "/)##")
				parts = append(parts, globComponent{expr: part, repeat: true, requireOne: one})
				i += 2
				if one {
					i++
				}
				depth = 0
			}
			start = i + 1
			leadingEnd, switched = start, false
			exclusion = false
		}
	}
	part := component(expr[start:], false, false)
	return append(parts, globComponent{expr: part}), true
}

// For a leading dot, only alternatives starting with a literal dot
// can match. Prefix the other branches with NUL (absent from filenames)
// so their wildcards cannot claim a hidden entry via a sibling branch.
func explicitDotPattern(expr string) string {
	var b strings.Builder
	leading := true
	depth := 0
	for i := 0; i < len(expr); i++ {
		c := expr[i]
		// A case flag does not consume the leading character.
		if n := globCasePrefix(expr[i:]); leading && n > 0 {
			b.WriteString(expr[i : i+n])
			i += n - 1
			continue
		}
		if leading && c != '(' {
			if c != '.' && !strings.HasPrefix(expr[i:], `\.`) {
				b.WriteByte(0)
			}
			leading = false
		}
		b.WriteByte(c)
		switch c {
		case '\\':
			if i+1 < len(expr) {
				i++
				b.WriteByte(expr[i])
			}
		case '[':
			if n := globClassEnd(expr[i:]); n > 0 {
				b.WriteString(expr[i+1 : i+n+1])
				i += n
			}
		case '(':
			if !leading {
				depth++
			}
		case ')':
			if depth > 0 {
				depth--
			}
			leading = false
		case '|':
			leading = depth == 0
		}
	}
	return b.String()
}

// A consumer returns false to stop the entire walk. This lets Y finish
// without scanning later subtrees, even across nested repetitions.
type globStream func(yield func(string) bool) error

// Visit each subtree before its next sibling. Preserve both the directory
// stream order for oN and duplicate results from consecutive repetitions.
func recursiveGlobDirs(cfg *expand.Config, roots globStream, part globComponent, dots, fold bool) (globStream, error) {
	follow := !part.repeat && part.expr == "***"
	if !part.repeat {
		part.expr = "*"
	}
	var match, hidden func(string) bool
	env, _ := cfg.Env.(wordEnv)
	literal := (!fold || env.opts.casePaths) && !patternHasOperators(part.expr, true) && !strings.Contains(part.expr, "\\")
	if name, ok := exactCaseLiteral(part.expr, fold); ok {
		part.expr, literal = name, true
	}
	if !literal && part.expr != "*" {
		m, err := env.compileFilenamePattern(part.expr, true, fold)
		if err != nil {
			return nil, err
		}
		match = m
		if !dots && strings.Contains(part.expr, ".") {
			dot, err := env.compileFilenamePattern(explicitDotPattern(part.expr), true, fold)
			if err != nil {
				return nil, err
			}
			hidden = dot
		}
	}
	return func(yield func(string) bool) error {
		var count int
		var overflow bool
		first := true
		// Zsh consumes the extra # on first use of this component.
		// Subsequent roots encounter the ordinary zero-or-more form.
		err := roots(func(root string) bool {
			skipRoot := part.requireOne && first
			first = false
			var links []os.FileInfo
			type visit struct {
				path  string
				depth int
			}
			var ancestors []os.FileInfo
			pending := []visit{{path: root}}
			for len(pending) > 0 {
				last := len(pending) - 1
				v := pending[last]
				dir := v.path
				pending = pending[:last]
				if follow {
					// Check only this DFS branch. Sibling aliases of the
					// same directory must each contribute their own paths.
					info, err := os.Stat(dirName(dir))
					ancestors = ancestors[:v.depth]
					if err != nil || !info.IsDir() || slices.ContainsFunc(ancestors, func(a os.FileInfo) bool { return os.SameFile(a, info) }) {
						continue
					}
					ancestors = append(ancestors, info)
				}
				if !skipRoot || dir != root {
					if count >= maxArraySize {
						overflow = true
						return false
					}
					count++
					if !yield(dir) {
						return false
					}
				}
				// A literal uses pathname lookup (including symlinks). A
				// wildcard does so only for the ***/ operator.
				if literal {
					if part.expr == "" || part.expr == "." || part.expr == ".." {
						continue
					}
					child := dir + part.expr
					info, err := os.Lstat(child)
					if err != nil {
						continue
					}
					if info.Mode()&os.ModeSymlink != 0 {
						if slices.ContainsFunc(links, func(prev os.FileInfo) bool { return os.SameFile(prev, info) }) {
							continue
						}
						links = append(links, info)
						info, err = os.Stat(child)
					}
					if err == nil && info.IsDir() {
						pending = append(pending, visit{path: child + "/"})
					}
					continue
				}
				entries, _ := cfg.ReadDir2(dirName(dir))
				for j := len(entries) - 1; j >= 0; j-- {
					e := entries[j]
					if !e.IsDir() && !(follow && e.Type()&os.ModeSymlink != 0) {
						continue
					}
					if !dots && e.Name()[0] == '.' {
						if hidden == nil || !hidden(e.Name()) {
							continue
						}
					} else if match != nil && !match(e.Name()) {
						continue
					}
					if count+len(pending) >= maxArraySize {
						overflow = true
						return false
					}
					pending = append(pending, visit{dir + e.Name() + "/", v.depth + 1})
				}
			}
			return true
		})
		if overflow {
			return fmt.Errorf("too many recursive glob paths")
		}
		return err
	}, nil
}

func walkGlob(cfg *expand.Config, parts []globComponent, zsh, extended bool, mods globModifiers) ([]string, error) {
	dots := mods.dots
	env, _ := cfg.Env.(wordEnv)
	fold := env.opts.noCaseGlob
	// Standalone expansion uses the caller's PWD, just like expand.Fields.
	// A running shell uses its actual directory even if PWD was reassigned.
	base := ""
	if cfg.Env != nil && env.machine == nil && parts[0].expr != "" {
		if pwd := env.Get("PWD").String(); strings.HasPrefix(pwd, "/") {
			base = strings.TrimSuffix(pwd, "/") + "/"
		}
	}
	dirs := globStream(func(yield func(string) bool) error { yield(base); return nil })
	for i, component := range parts {
		part := component.expr
		more := i+1 < len(parts)
		if component.repeat || (part == "**" || part == "***") && more {
			var err error
			dirs, err = recursiveGlobDirs(cfg, dirs, component, dots, fold)
			if err != nil {
				return nil, err
			}
			continue
		}
		// With CASE_PATHS, only components containing a pattern are folded.
		literal := (!fold || env.opts.casePaths) && component.pathFilter == "" || part == "" || part == "." || part == ".."
		if zsh && extended {
			if name, ok := exactCaseLiteral(part, fold); ok {
				part, literal = name, true
			}
		}
		if literal && !(zsh && (strings.ContainsAny(part, "(^#~|") || hasNumericPattern(part))) && !pattern.HasMeta(part, 0) && !strings.Contains(part, "\\") {
			if more {
				part += "/"
			}
			parents := dirs
			dirs = func(yield func(string) bool) error {
				return parents(func(dir string) bool { return yield(dir + part) })
			}
			continue
		}
		var matches, hidden func(string) bool
		if zsh {
			m, err := env.compileFilenamePattern(part, extended, fold)
			if err != nil {
				return nil, err
			}
			matches = m
			if !dots && strings.HasPrefix(part, "(") && strings.Contains(part, ".") {
				hidden, err = env.compileFilenamePattern(explicitDotPattern(part), extended, fold)
				if err != nil {
					return nil, err
				}
			}
		} else {
			re, err := pattern.Regexp(part, pattern.EntireString|pattern.NoGlobStar)
			if err != nil {
				return nil, err
			}
			rx, err := regexp.Compile(re)
			if err != nil {
				return nil, err
			}
			matches = rx.MatchString
		}
		parents := dirs
		dirs = func(yield func(string) bool) error {
			return parents(func(dir string) bool {
				entries, _ := cfg.ReadDir2(dirName(dir))
				for _, e := range entries {
					match := matches
					if !dots && e.Name()[0] == '.' && !strings.HasPrefix(part, ".") && !strings.HasPrefix(part, `\.`) {
						match = hidden
					}
					if match == nil || !match(e.Name()) {
						continue
					}
					name := dir + e.Name()
					if more {
						if !e.IsDir() && e.Type()&os.ModeSymlink == 0 {
							continue
						}
						name += "/"
					}
					if !yield(name) {
						return false
					}
				}
				return true
			})
		}
	}
	var allow func(string) bool
	if last := parts[len(parts)-1]; last.pathFilter != "" {
		// NO_CASE_GLOB overrides leading flags. A switch within
		// the component sets the exclusion's initial mode directly.
		var err error
		allow, err = env.compileFilenamePattern(last.pathFilter, true, fold && !last.pathSwitched)
		if err != nil {
			return nil, err
		}
	}
	var out []string
	err := dirs(func(path string) bool {
		name := strings.TrimPrefix(path, base)
		if name == "" {
			return true
		}
		if allow != nil && !allow(name) {
			return true
		}
		if mods.limit > 0 {
			if mods.qualifies(path) {
				out = append(out, name)
			}
			return len(out) < mods.limit
		}
		if _, err := os.Lstat(path); err == nil {
			out = append(out, name)
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if len(mods.order) == 0 {
		slices.Sort(out)
	}
	return out, nil
}

func dirName(prefix string) string {
	if prefix == "" {
		return "."
	}
	return prefix
}

func expandGlob(cfg *expand.Config, w *syntax.Word, qualifier string, mods globModifiers) ([]string, error) {
	dots := mods.dots
	if cfg.ReadDir2 != nil {
		env, _ := cfg.Env.(wordEnv)
		if expr, active, err := zPattern(cfg, w, env.opts.extendedGlob, qualifier != "", true); active {
			if err != nil {
				return nil, err
			}
			parts, ok := splitGlobPath(expr, env.opts.extendedGlob, env.opts.globStarShort)
			if !ok {
				return env.opts.badGlob(expr, qualifier)
			}
			values, err := walkGlob(cfg, parts, true, env.opts.extendedGlob, mods)
			var flag invalidGlobFlag
			if errors.As(err, &flag) {
				return env.opts.badGlob(expr, qualifier)
			}
			return values, err
		}
		if mods.limit > 0 || slices.ContainsFunc(w.Parts, func(p syntax.WordPart) bool {
			lit, ok := p.(*syntax.Lit)
			return ok && (dots || pattern.HasMeta(lit.Value, 0))
		}) {
			expr, err := expand.Pattern(cfg, w)
			if err != nil {
				return nil, err
			}
			// Keep leading-dot checks at the component boundary. A
			// question mark or bracket class cannot consume the dot
			// even if its regular expression would otherwise match.
			if mods.limit > 0 || pattern.HasMeta(expr, 0) {
				var parts []globComponent
				fields := strings.Split(expr, "/")
				for i, part := range fields {
					if env.opts.globStarShort {
						part = shortGlobPrefix(&parts, part, i+1 < len(fields))
					}
					parts = append(parts, globComponent{expr: part})
				}
				values, err := walkGlob(cfg, parts, false, false, mods)
				if err != nil {
					var invalid *pattern.SyntaxError
					if errors.As(err, &invalid) {
						return env.opts.badGlob(expr, qualifier)
					}
				}
				return values, err
			}
		}
	}
	cfg.GlobStar = false // a terminal ** is equivalent to *
	return expand.Fields(cfg, w)
}
