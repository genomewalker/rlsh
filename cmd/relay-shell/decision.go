package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Local only. Keep the canonical rlsh/v1 goal and checkpoint unchanged.
type decision struct {
	State    string `json:"state"`
	Next     string `json:"next,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	Verdict  string `json:"verdict,omitempty"`
	Budget   int64  `json:"budget_ms"`
	At       string `json:"at"`
}

func loadDecision(dir string) (decision, error) {
	var d decision
	err := read(filepath.Join(dir, "decision"), &d)
	if errors.Is(err, os.ErrNotExist) {
		return decision{State: "active"}, nil
	}
	if err != nil {
		return d, err
	}
	switch d.State {
	case "active", "done", "blocked", "stopped":
	default:
		return d, errors.New("invalid goal state")
	}
	return d, nil
}

func checkActive(dir string) error {
	d, err := loadDecision(dir)
	if err != nil {
		return err
	}
	return d.active()
}

func (d decision) active() error {
	if d.State != "active" {
		return fmt.Errorf("goal is %s, use work reopen first", clean(d.State))
	}
	return nil
}

// Serialize only local edits, never a command or a remote call.
func editLock(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "edit.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func evidence(runs []Attempt, key string) (Attempt, error) {
	var match *Attempt
	for i := range runs {
		a := &runs[i]
		if "@"+a.ID == key || a.Label == key {
			if match != nil {
				return Attempt{}, errors.New("ambiguous label, use @ID from brief")
			}
			match = a
		}
	}
	if match == nil {
		return Attempt{}, errors.New("unknown attempt, see brief")
	}
	return *match, nil
}

func decide(dir string, g Goal, runs []Attempt, op string, args []string) error {
	d, err := loadDecision(dir)
	if err != nil {
		return err
	}
	if op != "status" {
		if op != "reopen" {
			if err = d.active(); err != nil {
				return err
			}
		}
		switch op {
		case "next":
			if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
				return errors.New("use work next 'action'")
			}
			d.Next = args[0]
		case "stop":
			if (len(args) != 2 && len(args) != 3) || (args[0] != "done" && args[0] != "blocked" && args[0] != "stopped") || strings.TrimSpace(args[1]) == "" {
				return errors.New("use work stop done|blocked|stopped 'reason' [LABEL|@ID]")
			}
			d = decision{State: args[0], Reason: args[1], Budget: g.Budget}
			if len(args) == 3 {
				a, e := evidence(runs, args[2])
				if e != nil {
					return e
				}
				if d.State == "done" {
					if err = independent(filepath.Dir(dir), a); err != nil {
						return err
					}
				}
				d.Evidence = a.ID
				d.Verdict = verdict(g, a)
			}
			if d.State == "done" && d.Verdict != "passed" {
				return errors.New("done requires a passing attempt, specify LABEL or @ID")
			}
		case "reopen":
			if len(args) != 0 || d.State == "active" {
				return errors.New("use work reopen on a closed goal")
			}
			d = decision{State: "active"}
		default:
			return errors.New("unknown decision")
		}
		d.At = time.Now().UTC().Format(time.RFC3339Nano)
		b, e := json.Marshal(d)
		if e != nil {
			return e
		}
		if e = atomic(filepath.Join(dir, "decision"), b, false); e != nil {
			return e
		}
	} else if len(args) != 0 {
		return errors.New("use work status")
	}
	picked, err := selectedEvidence(d, runs)
	if err != nil {
		return err
	}
	fmt.Printf("%s · %s · %s\n", g.Name, clean(d.State), clean(g.Intent))
	fmt.Printf("  budget %d ms · %d attempts\n", g.Budget, len(runs))
	if n := len(runs); n > 0 {
		a := runs[n-1]
		fmt.Printf("  latest %s @%s · %s · %d ms\n", clean(a.Label), a.ID, verdict(g, a), a.Millis)
	}
	if d.Next != "" {
		fmt.Println("  next", clean(d.Next))
	}
	if d.Reason != "" {
		fmt.Println("  reason", clean(d.Reason), "·", clean(d.At))
	}
	if d.Evidence != "" {
		fmt.Printf("  evidence %s @%s · %s · decision budget %d ms\n", clean(picked.Label), picked.ID, clean(d.Verdict), d.Budget)
	}
	if op == "status" {
		return goalReviews(dir, g, runs)
	}
	return nil
}

func selectedEvidence(d decision, runs []Attempt) (Attempt, error) {
	var err error
	var picked Attempt
	if d.Evidence != "" {
		picked, err = evidence(runs, "@"+d.Evidence)
		if err != nil || verdict(Goal{Budget: d.Budget}, picked) != d.Verdict {
			return picked, errors.New("decision evidence missing or changed")
		}
	} else if d.State == "done" {
		return picked, errors.New("missing decision evidence")
	}
	return picked, nil
}
