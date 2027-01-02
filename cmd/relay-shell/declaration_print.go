package main

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Keep inspection distinct from declaration. In particular, typeset -p
// inside a function must not introduce a local binding.
type declQuery struct {
	floatMode                 byte
	justify                   justifyMode
	caseFlag                  string
	readonly, tied, hideValue bool
	variant                   string
	names                     []string
	match                     bool
}

// Clean Zsh 5.9 lists parameters in hash bucket order. Its usual
// parameter table has 151 buckets before resizing. Break ties deterministically as Go
// maps do not retain insertion order.
func parameterBucket(s string) uint32 {
	return parameterHash(s) % 151
}

func parameterHash(s string) uint32 {
	var h uint32
	for i := 0; i < len(s); i++ {
		// Zsh hashes the internal representation. A byte reserved
		// for a token is escaped with Meta and its bit 5 flipped.
		c := s[i]
		if c == 0 || c >= 0x83 && c <= 0xa2 {
			h = h*33 + 0x83
			c ^= 0x20
		}
		h = h*33 + uint32(c)
	}
	return h
}

func (m *machine) declarationNames() []string {
	set := map[string]bool{}
	for _, name := range identityNames {
		set[name] = true
	}
	for k := range m.arrays {
		set[k] = true
	}
	for k := range m.assoc {
		set[k] = true
	}
	for k := range m.vars {
		set[k] = true
	}
	for k := range m.pending {
		set[k] = true
	}
	for _, entry := range os.Environ() {
		k, _, _ := strings.Cut(entry, "=")
		if namePattern.MatchString(k) && k != shellVarsKey {
			set[k] = true
		}
	}
	for k := range set {
		if peer := pathPeer(k); peer != "" {
			set[peer] = true
		}
	}
	names := sortedKeys(set)
	sort.SliceStable(names, func(i, j int) bool { return parameterBucket(names[i]) < parameterBucket(names[j]) })
	return names
}

func (m *machine) declarationKind(k string) string {
	for _, name := range identityNames {
		if k == name {
			return integerKind(10)
		}
	}
	return m.types[k]
}

// A scalar assignment invalidates the cached array. Inspect its live
// view without materializing it in the scope saved for restoration.
func (m *machine) declarationState(k string) varState {
	if value, ok := processIdentity(k); ok {
		return varState{value: value, set: true}
	}
	if k == "argv" {
		return varState{indexed: true, array: m.args}
	}
	st := m.varState(k)
	if k == "TTYIDLE" {
		st.value = m.ttyIdle()
	}
	if k == "RANDOM" && st.set {
		st.value = m.randomValue()
	}
	if k == "SECONDS" && st.set {
		st.value = m.secondsValue(st.value)
	}
	if scalar := pathScalar(k); scalar != "" && !st.indexed {
		if value, ok := m.lookupVar(scalar); ok {
			return varState{indexed: true, array: strings.Split(value, ":")}
		}
	}
	return st
}

func (m *machine) printDeclarations(q declQuery) int {
	names := q.names
	if len(names) == 0 {
		all := m.declarationNames()
		if q.tied || q.floatMode != 0 {
			sort.Strings(all)
		}
		for _, k := range all {
			if q.floatMode != 0 && !strings.HasPrefix(m.types[k], floatPrefix+string(q.floatMode)) {
				continue
			}
			if q.hideValue && !m.hideValue[k] {
				continue
			}
			if q.tied && m.tiedPeer(k) == "" {
				continue
			}
			if m.justifications[k].Mode&q.justify == q.justify && (!q.readonly || m.readonly[k]) && (q.caseFlag == "" || m.caseFlags[k] == q.caseFlag) {
				names = append(names, k)
			}
		}
	} else if q.match {
		all := m.declarationNames()
		names = nil
		for _, pat := range q.names {
			matcher, err := m.options().compilePattern(pat)
			if err != nil {
				m.fail(err)
				return 1
			}
			for _, k := range all {
				if matcher.matches(k) {
					names = append(names, k)
				}
			}
		}
	}
	status := 0
	for _, k := range names {
		// Zsh suppresses the dynamic context in replayable declarations.
		if m.skipReplay(k) || m.dynamicArrayParameter(k) && k != "keymaps" && k != "zsh_scheduled_events" {
			continue
		}
		if m.watchParameter(k) && m.lazyParams[k] != paramLoaded {
			continue
		}
		st := m.declarationState(k)
		if (localeParameter(k) || tiedScalars[k] != "") && !m.attributes[k].Plain && !st.set {
			continue
		}
		if !namePattern.MatchString(k) || (!st.indexed && st.assoc == nil && !st.set && !st.pending) {
			// Unset special parameters still exist, with nothing to print.
			if k == "SECONDS" || pathPeer(k) != "" {
				continue
			}
			source := m.sourceName
			if source == "" {
				source = "rlsh"
			}
			prefix := clean(source) + ":" + q.variant + ":"
			if m.sourceLine > 0 && !m.tty {
				prefix += strconv.Itoa(m.sourceLine) + ":"
			}
			fmt.Fprintln(os.Stderr, prefix, "no such variable:", clean(k))
			status = 1
			continue
		}
		fmt.Println(m.formatDeclaration(k, st))
	}
	return status
}

func declarationQuote(v string) string {
	if strings.IndexFunc(v, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return quoteParameter(v, 4)
	}
	if v != "" && !strings.ContainsAny(v, " \"#$&'()*;<>?[\\]^`{|}~=") {
		return v
	}
	return quoteParameter(v, 2)
}

func (m *machine) listAttribute(flag string) {
	for _, k := range m.declarationNames() {
		if flag[1] == 'H' {
			if !m.hideValue[k] {
				continue
			}
		} else if bit := justifyBit(flag[1]); bit != 0 {
			if m.justifications[k].Mode&bit == 0 {
				continue
			}
		} else if flag[1:] == "r" && !m.readonly[k] || flag[1:] != "r" && m.caseFlags[k] != flag[1:] {
			continue
		}
		if flag[0] == '+' {
			fmt.Println(k)
			continue
		}
		fmt.Println(m.declarationValue(k, m.declarationState(k)))
	}
}
func (m *machine) declarationValue(k string, st varState) string {
	if m.hideValue[k] {
		return k
	}
	_, value := m.declarationParts(k, st)
	return k + "=" + value
}
func (m *machine) formatDeclaration(k string, st varState) string {
	prefix, value := m.declarationParts(k, st)
	hide := m.hideValue[k]
	if peer := m.tiedPeer(k); peer != "" && !watchName(k) {
		scalar, array := k, peer
		if m.tiedScalar(k) != "" {
			scalar, array = peer, k
		} else {
			_, value = m.declarationParts(array, m.declarationState(array))
		}
		if t, ok := m.ties[k]; ok {
			sep := t.Sep
			if m.ties[scalar] != t {
				sep = ""
			}
			if sep == "\x00" {
				sep = ""
			}
			if sep != ":" {
				value += " " + declarationQuote(sep)
			}
		}
		hide = m.hideValue[array]
		k = scalar + " " + array
	}
	if hide {
		return prefix + " " + k
	}
	return prefix + " " + k + "=" + value
}
func (m *machine) declarationParts(k string, st varState) (string, string) {
	local := m.localParameter(k)
	prefix, flags := "typeset", ""
	exported := st.exported || st.pending
	array := st.indexed || st.assoc != nil
	if exported && !array && !local {
		prefix = "export"
	} else if (m.frame != nil || len(m.inheritedLocals) > 0) && !local {
		prefix += " -g"
	}
	var value string
	switch {
	case st.indexed:
		flags = "a"
		words := make([]string, len(st.array))
		for i, s := range st.array {
			words[i] = declarationQuote(s)
		}
		value = "( " + strings.Join(words, " ") + " )"
	case st.assoc != nil:
		flags = "A"
		keys := make([]string, 0, len(st.assoc))
		for key := range st.assoc {
			keys = append(keys, key)
		}
		if jobParameterName(k) && m.readonlyModuleParameter(k) {
			sortJobNumbers(keys)
		} else if m.readonlyModuleParameter(k) {
			keys = m.groupOrder
			if k == "userdirs" {
				keys = nil
			}
		} else {
			sort.Strings(keys)
		}
		var b strings.Builder
		b.WriteString("( ")
		for _, key := range keys {
			fmt.Fprintf(&b, "[%s]=%s ", declarationQuote(key), declarationQuote(st.assoc[key]))
		}
		b.WriteByte(')')
		value = b.String()
	case isFloatKind(m.types[k]):
		flags = string(m.types[k][len(floatPrefix)])
		value = floatDisplay(m.types[k], st.value)
	case isIntegerKind(m.declarationKind(k)):
		flags = "i"
		if base := integerBase(m.declarationKind(k)); base != 0 {
			flags += strconv.Itoa(base)
		}
		value = declarationQuote(st.value)
		if n, err := integerNumber(st.value); err == nil {
			value = strconv.Itoa(n)
		}
	default:
		value = declarationQuote(st.value)
	}
	flag := m.caseFlags[k]
	if w := m.justifications[k].flags(); w != "" {
		if strings.HasPrefix(flags, "i") && len(flags) > 1 {
			flags += " -"
		}
		flags += w
		if flag != "" || m.readonly[k] || exported && (local || array) || m.unique[k] || m.tiedPeer(k) != "" {
			flags += " -"
		}
	}
	if m.readonly[k] {
		flag += "r"
	}
	if flag != "" {
		if strings.HasPrefix(flags, "i") && len(flags) > 1 && m.justifications[k].Mode == 0 {
			flags += " -"
		}
		flags += flag
	}
	if exported && (local || array) {
		flags += "x"
	}
	if m.unique[k] {
		flags += "U"
	}
	if m.tiedPeer(k) != "" && !watchName(k) {
		flags += "T"
	}
	if flags != "" {
		prefix += " -" + flags
	}
	return prefix, value
}

// private is an ordinary builtin. With no operands it lists visible
// parameters, including the caller's ordinary locals. Only replayable
// declarations (-p) suppress private bindings.
func (m *machine) inspectPrivate(flags, args []string) error {
	var attrs strings.Builder
	namesOnly, replay := false, false
	if len(args) == 1 && (args[0] == "+" || args[0] == "-") {
		namesOnly = args[0] == "+"
		args = nil
	}
	for _, flag := range flags {
		if err := invalidDeclOption("private", flag); err != nil {
			return err
		}
		namesOnly = namesOnly || flag[0] == '+'
		for _, c := range flag[1:] {
			if c == 'p' {
				replay = true
			} else {
				attrs.WriteRune(c)
			}
		}
	}
	if replay && len(args) > 0 {
		m.status = m.printDeclarations(declQuery{variant: "private", names: args})
		return nil
	}
	names := m.declarationNames()
	sort.Strings(names)
	for _, k := range names {
		st := m.declarationState(k)
		if !st.indexed && st.assoc == nil && !st.set && !st.pending {
			continue
		}
		labels, ok := m.declarationAttributes(k, st, attrs.String())
		if !ok {
			continue
		}
		if replay {
			if !m.skipReplay(k) {
				fmt.Println(m.formatDeclaration(k, st))
			}
			continue
		}
		if attrs.Len() == 0 {
			if labels != "" {
				fmt.Print(labels, " ")
			}
			if peer := m.tiedPeer(k); peer != "" && !watchName(k) {
				fmt.Print(peer, " ")
			}
		}
		if namesOnly {
			fmt.Println(k)
		} else {
			fmt.Println(m.declarationValue(k, st))
		}
	}
	m.status = 0
	return nil
}

func (m *machine) declarationAttributes(k string, st varState, filter string) (string, bool) {
	var labels []string
	var flags strings.Builder
	add := func(flag byte, label string) {
		flags.WriteByte(flag)
		if label != "" {
			labels = append(labels, label)
		}
	}
	switch {
	case st.indexed:
		add('a', "array")
	case st.assoc != nil:
		add('A', "association")
	case isIntegerKind(m.declarationKind(k)):
		add('i', "integer")
	case isFloatKind(m.types[k]):
		add(m.types[k][len(floatPrefix)], "float")
	}
	if m.localParameter(k) {
		labels = append(labels, "local")
	}
	j := m.justifications[k]
	if j.Mode&justifyLeft != 0 {
		add('L', fmt.Sprintf("left justified %d", j.Width))
	}
	if j.Mode&justifyRight != 0 {
		add('R', fmt.Sprintf("right justified %d", j.Width))
	}
	if j.Mode&justifyZeros != 0 {
		add('Z', fmt.Sprintf("zero filled %d", j.Width))
	}
	if m.caseFlags[k] == "u" {
		add('u', "uppercase")
	}
	if m.caseFlags[k] == "l" {
		add('l', "lowercase")
	}
	if m.readonly[k] {
		add('r', "readonly")
	}
	if m.tiedPeer(k) != "" && !watchName(k) {
		add('T', "tied")
	}
	if st.exported || st.pending {
		if m.tiedPeer(k) != "" && !watchName(k) {
			add('x', "")
		} else {
			add('x', "exported")
		}
	}
	if m.unique[k] {
		add('U', "unique")
	}
	if m.privateParameter(k) {
		add('h', "")
	}
	if m.hideValue[k] {
		add('H', "")
	}
	for _, c := range filter {
		if !strings.ContainsRune(flags.String(), c) {
			return "", false
		}
	}
	return strings.Join(labels, " "), true
}

func (m *machine) skipReplay(k string) bool {
	return processInteger(k) || m.readonlyModuleParameter(k) || m.privateParameter(k) || k == contextScalar || k == contextArray || k == subshellLevel || (k == "HISTCMD" || k == "history") && !m.localParameter(k)
}
