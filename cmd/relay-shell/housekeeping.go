package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/genomewalker/rlsh/internal/housekeeping"
)

func newScratch(home, source, goal, ref string) (*housekeeping.Scratch, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	pane := os.Getenv("RELAY_PANE_ID")
	if !panePattern.MatchString(pane) {
		pane = ""
	}
	owner := housekeeping.Owner{Source: source, Goal: goal, Job: ref, Pane: pane, CWD: cwd}
	if home != "" {
		return housekeeping.StartAt(home, owner)
	}
	return housekeeping.Start(owner)
}

func inventoryCommand(args []string) error {
	switch args[0] {
	case "leftovers":
		if len(args) == 1 || len(args) == 2 && args[1] == "--json" {
			return housekeeping.List(os.Stdout, len(args) == 2)
		}
		return errors.New("use rlsh leftovers [--json]")
	case "_scratch-start":
		if len(args) == 3 {
			s, e := newScratch("", "rlsh-zsh", args[1], args[2])
			if e != nil {
				return e
			}
			fmt.Println(s.Ticket())
			return nil
		}
	case "_scratch-end":
		if len(args) == 2 {
			return housekeeping.CloseInteractive(args[1])
		}
	}
	return errors.New("invalid scratch helper arguments")
}
