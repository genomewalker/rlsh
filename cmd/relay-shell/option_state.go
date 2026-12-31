package main

import (
	"fmt"
	"strings"
)

type optionState struct {
	noFunctionArgZero                                                                   bool
	rcExpandParam                                                                       bool
	autoPushd, pushdMinus, pushdIgnoreDups, pushdSilent, pushdToHome                    bool
	noCaseGlob, casePaths, numericGlobSort, noClobber, chaseDots, chaseLinks            bool
	extendedGlob, noPromptPercent, promptBang, noMultios                                bool
	allowUnmatched, nullGlob, noGlob, errexit, nounset, pipefail                        bool
	localOptions, localTraps, localPatterns, globDots, noEquals, shWordSplit, noAliases bool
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

var optionNames = strings.Fields("aliases autopushd caseglob casepaths chasedots chaselinks clobber equals errexit extendedglob functionargzero glob globdots hashdirs localoptions localpatterns localtraps multios nomatch nullglob numericglobsort pipefail promptbang promptpercent pushdignoredups pushdminus pushdsilent pushdtohome rcexpandparam rcs shwordsplit unset")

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
	case "caseglob":
		return &o.noCaseGlob, !neg
	case "casepaths":
		return &o.casePaths, neg
	case "chasedots":
		return &o.chaseDots, neg
	case "chaselinks":
		return &o.chaseLinks, neg
	case "clobber":
		return &o.noClobber, !neg
	case "equals":
		return &o.noEquals, !neg
	case "errexit":
		return &o.errexit, neg
	case "extendedglob":
		return &o.extendedGlob, neg
	case "glob":
		return &o.noGlob, !neg
	case "globdots", "dotglob":
		return &o.globDots, neg
	case "functionargzero":
		return &o.noFunctionArgZero, !neg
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
	case "shwordsplit":
		return &o.shWordSplit, neg
	case "unset":
		return &o.nounset, !neg
	}
	return nil, false
}
func (o optionState) enabled(name string) bool {
	switch optionKey(name) {
	case "nohashdirs", "norcs":
		return true
	}
	p, invert := o.lookup(name)
	return p != nil && *p != invert
}
func (o optionState) parameters() map[string]string {
	result := map[string]string{}
	for _, name := range optionNames {
		for _, key := range []string{name, "no" + name} {
			result[key] = "off"
			if o.enabled(key) {
				result[key] = "on"
			}
		}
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
	m.applyOptions(optionState{localOptions: local, localPatterns: local, localTraps: local})
	return nil
}
