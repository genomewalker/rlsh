package main

import (
	"fmt"
	"strings"
)

type optionState struct {
	noShortLoops, shortRepeat                                                                            bool
	noBareGlobQual, markDirs, ignoreBraces, globStarShort, noBadPattern                                  bool
	disabledPatterns                                                                                     patternMask
	bashRematch, bsdEcho, noCaseMatch                                                                    bool
	allExport, noFunctionArgZero, noHashCmds                                                             bool
	rcExpandParam, kshAutoload, shGlob                                                                   bool
	autoPushd, pushdMinus, pushdIgnoreDups, pushdSilent, pushdToHome                                     bool
	noCaseGlob, casePaths, numericGlobSort, noClobber, chaseDots, chaseLinks                             bool
	login, extendedGlob, noPromptPercent, promptBang, noMultios                                          bool
	allowUnmatched, nullGlob, noGlob, errexit, nounset, pipefail                                         bool
	localOptions, localTraps, localPatterns, globDots, noEquals, magicEqualSubst, shWordSplit, noAliases bool
}

func (m *machine) options() optionState {
	o := m.extra
	o.allowUnmatched, o.nullGlob, o.noGlob = m.allowUnmatched, m.nullGlob, m.noGlob
	o.errexit, o.nounset, o.pipefail = m.errexit, m.nounset, m.pipefail
	return o
}
func (m *machine) applyOptions(o optionState) {
	m.allowUnmatched, m.nullGlob, m.noGlob = o.allowUnmatched, o.nullGlob, o.noGlob
	m.errexit, m.nounset, m.pipefail = o.errexit, o.nounset, o.pipefail
	m.extra = o
}

var optionNames = strings.Fields("aliases allexport autopushd badpattern bareglobqual bashrematch bsdecho caseglob casematch casepaths chasedots chaselinks clobber equals errexit extendedglob functionargzero glob globdots globstarshort hashcmds hashdirs ignorebraces kshautoload localoptions localpatterns localtraps login magicequalsubst markdirs multios nomatch nullglob numericglobsort pipefail promptbang promptpercent pushdignoredups pushdminus pushdsilent pushdtohome rcexpandparam rcs shglob shortloops shortrepeat shwordsplit unset")

func optionKey(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "_", "")
}

func (o *optionState) lookup(name string) (*bool, bool) {
	name = optionKey(name)
	neg := strings.HasPrefix(name, "no") && name != "nomatch"
	if neg {
		name = name[2:]
	}
	switch name {
	case "hashcmds", "hashall", "trackall":
		return &o.noHashCmds, !neg
	case "allexport":
		return &o.allExport, neg
	case "aliases":
		return &o.noAliases, !neg
	case "autopushd":
		return &o.autoPushd, neg
	case "pushdminus":
		return &o.pushdMinus, neg
	case "pushdignoredups":
		return &o.pushdIgnoreDups, neg
	case "pushdsilent":
		return &o.pushdSilent, neg
	case "pushdtohome":
		return &o.pushdToHome, neg
	case "badpattern":
		return &o.noBadPattern, !neg
	case "bareglobqual":
		return &o.noBareGlobQual, !neg
	case "braceexpand":
		return &o.ignoreBraces, !neg
	case "ignorebraces":
		return &o.ignoreBraces, neg
	case "markdirs":
		return &o.markDirs, neg
	case "bashrematch":
		return &o.bashRematch, neg
	case "bsdecho":
		return &o.bsdEcho, neg
	case "casematch":
		return &o.noCaseMatch, !neg
	case "caseglob":
		return &o.noCaseGlob, !neg
	case "casepaths":
		return &o.casePaths, neg
	case "chasedots":
		return &o.chaseDots, neg
	case "chaselinks", "physical":
		return &o.chaseLinks, neg
	case "clobber":
		return &o.noClobber, !neg
	case "magicequalsubst":
		return &o.magicEqualSubst, neg
	case "equals":
		return &o.noEquals, !neg
	case "errexit":
		return &o.errexit, neg
	case "extendedglob":
		return &o.extendedGlob, neg
	case "glob":
		return &o.noGlob, !neg
	case "globstarshort":
		return &o.globStarShort, neg
	case "globdots", "dotglob":
		return &o.globDots, neg
	case "functionargzero":
		return &o.noFunctionArgZero, !neg
	case "kshautoload":
		return &o.kshAutoload, neg
	case "login":
		return &o.login, neg
	case "localoptions":
		return &o.localOptions, neg
	case "localpatterns":
		return &o.localPatterns, neg
	case "localtraps":
		return &o.localTraps, neg
	case "multios":
		return &o.noMultios, !neg
	case "nomatch":
		return &o.allowUnmatched, !neg
	case "nullglob":
		return &o.nullGlob, neg
	case "numericglobsort":
		return &o.numericGlobSort, neg
	case "pipefail":
		return &o.pipefail, neg
	case "promptpercent":
		return &o.noPromptPercent, !neg
	case "promptbang":
		return &o.promptBang, neg
	case "rcexpandparam":
		return &o.rcExpandParam, neg
	case "shglob":
		return &o.shGlob, neg
	case "shortloops":
		return &o.noShortLoops, !neg
	case "shortrepeat":
		return &o.shortRepeat, neg
	case "shwordsplit":
		return &o.shWordSplit, neg
	case "unset":
		return &o.nounset, !neg
	}
	return nil, false
}
func (o optionState) enabled(name string) bool {
	if value, ok := nativeMode(optionKey(name)); ok {
		return value
	}
	switch optionKey(name) {
	case "nohashdirs", "norcs":
		return true
	}
	p, invert := o.lookup(name)
	return p != nil && *p != invert
}

// These option names are available for inspection only. Keep the
// writable flags in optionLetters so unsupported settings still fail.
var fixedOptionLetters = map[byte]string{
	'd': "noglobalrcs", 'g': "histignorespace", 'h': "histignoredups",
	'i': "interactive", 'k': "interactivecomments", 'm': "monitor", 'n': "noexec",
	'p': "privileged", 'r': "restricted", 's': "shinstdin", 't': "singlecommand",
	'v': "verbose", 'x': "xtrace", 'B': "nobeep", 'H': "rmstarsilent",
	'J': "autocd", 'K': "nobanghist", 'L': "sunkeyboardhack", 'M': "singlelinezle",
	'O': "correctall", 'Q': "pathdirs", 'R': "longlistjobs", 'S': "recexact", 'T': "cdablevars",
	'U': "mailwarning", 'V': "nopromptcr", 'W': "autoresume", 'X': "listtypes", 'Y': "menucomplete",
	'Z': "zle", '0': "correct", '1': "printexitvalue", '5': "notify",
	'6': "bgnice", '7': "ignoreeof", '9': "autolist",
}

func optionBase(key string) (string, bool) {
	if strings.HasPrefix(key, "no") && key != "notify" && key != "nomatch" {
		return key[2:], true
	}
	return key, false
}

// These are native modes without a switch to an alternate dialect.
// Accept explicit restoration of a default (e.g. by completion functions),
// but report attempts to change it. This describes the mode, not the
// coverage of individual syntax features such as Unicode identifiers.
var nativeModes = map[string]bool{
	"multibyte": true, "multifuncdef": true,
	"cshjunkiequotes": false, "cshnullglob": false, "errreturn": false,
	"globassign": false, "globsubst": false, "histsubstpattern": false,
	"ignoreclosebraces": false, "ksharrays": false, "kshglob": false,
	"kshtypeset": false, "octalzeroes": false, "posixbuiltins": false,
	"posixidentifiers": false, "typesettounset": false,
	"warncreateglobal": false, "warnnestedvar": false,
}

func nativeMode(key string) (bool, bool) {
	base, neg := optionBase(key)
	value, ok := nativeModes[base]
	return value != neg, ok
}

var inspectedOptions = func() map[string]bool {
	defaults := map[string]bool{"hashdirs": false, "rcs": false, "stdin": false}
	for name, value := range nativeModes {
		defaults[name] = value
	}
	for _, name := range fixedOptionLetters {
		key, neg := optionBase(name)
		defaults[key] = neg
	}
	for _, name := range []string{"listtypes", "notify", "bgnice", "autolist"} {
		defaults[name] = true
	}
	return defaults
}()

func (e wordEnv) optionValue(name string) (bool, bool) {
	if len(name) == 1 {
		if opt := optionLetters[rune(name[0])]; opt != "" {
			name = opt
		} else if opt := fixedOptionLetters[name[0]]; opt != "" {
			name = opt
		} else {
			return false, false
		}
	}
	if p, invert := e.opts.lookup(name); p != nil {
		return *p != invert, true
	}
	key, neg := optionBase(optionKey(name))
	on, known := inspectedOptions[key]
	switch key {
	case "interactive", "monitor", "zle":
		on = e.machine != nil && e.machine.tty
	case "shinstdin", "stdin":
		on = e.machine != nil && (e.machine.tty || e.machine.stdinScript)
	}
	return on != neg, known
}

// Zsh prints enabled flags in ASCII order, including inverted letters.
func (e wordEnv) optionFlags() string {
	var flags strings.Builder
	for _, c := range "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz" {
		if on, ok := e.optionValue(string(c)); ok && on {
			flags.WriteRune(c)
		}
	}
	return flags.String()
}

func (e wordEnv) optionParameters() map[string]string {
	result := map[string]string{}
	add := func(name string) {
		on, _ := e.optionValue(name)
		if on {
			result[name], result["no"+name] = "on", "off"
		} else {
			result[name], result["no"+name] = "off", "on"
		}
	}
	for _, name := range optionNames {
		add(name)
	}
	// Aliases are valid subscripts but setopt listings and -m patterns
	// use only the canonical names in optionNames.
	for _, name := range []string{"braceexpand", "dotglob", "hashall", "physical", "trackall"} {
		add(name)
	}
	for name := range inspectedOptions {
		add(name)
	}
	return result
}

// A clean native shell does not source Zsh startup files or cache directory
// names. These deviations from Zsh defaults need no child setup commands.
func (o optionState) listOptions(set, child bool) []string {
	var names []string
	for _, name := range optionNames {
		p, negative := o.lookup(name)
		if p == nil {
			if set && !child {
				names = append(names, "no"+name)
			}
			continue
		}
		if *p == set {
			if negative {
				name = "no" + name
			}
			names = append(names, name)
		}
	}
	return names
}

func (m *machine) emulate(args []string) error {
	if len(args) == 0 {
		fmt.Println("zsh")
		return nil
	}
	local := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		for _, ch := range args[0][1:] {
			switch ch {
			case 'L':
				local = true
			case 'R':
			default:
				return fmt.Errorf("unsupported emulate flag %c", ch)
			}
		}
		args = args[1:]
	}
	if len(args) != 1 || args[0] != "zsh" {
		return fmt.Errorf("use emulate [-LR] zsh")
	}
	m.applyOptions(optionState{login: m.extra.login, localOptions: local, localPatterns: local, localTraps: local})
	return nil
}
