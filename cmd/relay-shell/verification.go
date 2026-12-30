package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Agent control commands can succeed even when a report is missing. Mark
// the whole labelled pipeline, including status piped to a successful filter.
func markControl(root, ref string) error {
	if ref == "" {
		return nil
	}
	if !keyPattern.MatchString(ref) {
		return errors.New("invalid control reference")
	}
	err := atomic(filepath.Join(root, "agents", "control-"+ref), nil, true)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	return err
}

func independent(root string, a Attempt) error {
	if a.Run == "" {
		return nil
	} // older goal journals, never eligible for report review
	if !keyPattern.MatchString(a.Run) {
		return errors.New("invalid evidence reference")
	}
	_, err := os.Lstat(filepath.Join(root, "agents", "control-"+a.Run))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("agent control is not independent evidence, run a separate check")
}

type assignment struct {
	mission
	runLink
}

type review struct {
	Request, Checkpoint, Goal, Pane, Session, Admission             string
	ReportSHA256, Evidence, Verdict, Verifier, Decision, Reason, At string
	Budget                                                          int64
}

func (m mission) validateReport(data []byte) error {
	var r struct{ Request, Checkpoint, Summary, Evidence string }
	if len(data) > 6000 || json.Unmarshal(data, &r) != nil || r.Request != m.ID || r.Checkpoint != m.Key || strings.TrimSpace(r.Summary) == "" || strings.TrimSpace(r.Evidence) == "" {
		return errors.New("invalid result envelope")
	}
	return nil
}

func confirmed(state string) bool { return state == "admitted" || state == "admitted-local" }

func localReceipt(dir string, m mission) (receipt, string, error) {
	var r receipt
	if err := read(filepath.Join(dir, "receipt"), &r); err != nil {
		return r, "unknown", err
	}
	state, err := m.inspect(r)
	if err != nil {
		return r, "unconfirmed", err
	}
	if state == "unconfirmed" {
		state, err = m.savedTurn(dir, r)
	}
	return r, state, err
}

func reportDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

func verifyReport(root, dir string, g Goal, runs []Attempt, args []string) error {
	if len(args) != 5 || !panePattern.MatchString(args[0]) || (args[1] != "accept" && args[1] != "reject") || !valid.MatchString(args[3]) || strings.TrimSpace(args[4]) == "" {
		return errors.New("use work verify REQUEST_ID accept|reject LABEL|@ID VERIFIER 'reason'")
	}
	if err := checkActive(dir); err != nil {
		return err
	}
	path := filepath.Join(root, "agents", args[0])
	var m assignment
	if err := read(filepath.Join(path, "mission"), &m); err != nil {
		return err
	}
	if m.ID != args[0] || m.Goal != g.Name || m.Run == "" || !keyPattern.MatchString(m.Key) {
		return errors.New("request does not belong to this goal")
	}
	r, state, err := localReceipt(path, m.mission)
	if err != nil {
		return err
	}
	if !confirmed(state) && (args[1] == "accept" || state == "pending") {
		return errors.New("provider admission unconfirmed")
	}
	file := filepath.Join(path, "result")
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err = m.validateReport(b); err != nil {
		return err
	}
	a, err := evidence(runs, args[2])
	if err != nil {
		return err
	}
	if err = independent(root, a); err != nil {
		return err
	}
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	at, err := time.Parse(time.RFC3339Nano, a.At)
	if err != nil || at.Before(info.ModTime()) || a.Run == "" || a.Run == m.Run || args[3] == r.Bound.Session {
		return errors.New("use a separate verifier and a new labelled check after report arrival")
	}
	v := verdict(g, a)
	if args[1] == "accept" && v != "passed" {
		return errors.New("accept requires a passing check")
	}
	d := review{Request: m.ID, Checkpoint: m.Key, Goal: g.Name, Pane: r.Created.Pane, Session: r.Bound.Session, Admission: state, ReportSHA256: reportDigest(b), Evidence: a.ID, Verdict: v, Budget: g.Budget, Verifier: args[3], Decision: args[1], Reason: args[4], At: time.Now().UTC().Format(time.RFC3339Nano)}
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	if err = atomic(filepath.Join(dir, "review-"+m.ID), data, true); errors.Is(err, os.ErrExist) {
		return errors.New("request already reviewed")
	} else if err != nil {
		return err
	}
	d.print()
	return nil
}

func (d review) print() {
	fmt.Println(clean(fmt.Sprintf("  verification %s · %s by %s · %s @%s · %s · %s", d.Request, d.Decision, d.Verifier, d.Verdict, d.Evidence, d.Reason, d.At)))
}

func savedReview(root string, m assignment, b []byte) (review, error) {
	var d review
	if !valid.MatchString(m.Goal) {
		return d, os.ErrNotExist
	}
	err := read(filepath.Join(root, m.Goal+".runs", "review-"+m.ID), &d)
	if err != nil {
		return d, err
	}
	if d.Request != m.ID || d.Goal != m.Goal || d.Checkpoint != m.Key || d.ReportSHA256 != reportDigest(b) || (d.Decision != "accept" && d.Decision != "reject") || (d.Decision == "accept" && (!confirmed(d.Admission) || d.Verdict != "passed")) {
		return d, errors.New("report or verification changed")
	}
	return d, nil
}

func showAssignment(root, dir string, m assignment) error {
	r, state, err := localReceipt(dir, m.mission)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	fmt.Println(clean(fmt.Sprintf("binding %s · pane %s · admission %s", r.Bound.Status, r.Created.Pane, state)))
	for _, name := range []string{"mission", "receipt", "local-turn"} {
		if data, e := os.ReadFile(filepath.Join(dir, name)); e == nil {
			fmt.Println(name, clean(string(data)))
		}
	}
	b, e := os.ReadFile(filepath.Join(dir, "result"))
	if errors.Is(e, os.ErrNotExist) {
		fmt.Println("report missing")
	} else if e != nil {
		return e
	} else {
		if e = m.validateReport(b); e != nil {
			return e
		}
		fmt.Println("report saved", reportDigest(b), clean(string(b)))
	}
	d, e := savedReview(root, m, b)
	if errors.Is(e, os.ErrNotExist) {
		fmt.Println("verification pending")
	} else if e != nil {
		return e
	} else {
		d.print()
	}
	return err
}

func goalReviews(dir string, g Goal, runs []Attempt) error {
	return eachReview(dir, g, runs, func(d review) { d.print() })
}
func eachReview(dir string, g Goal, runs []Attempt, add func(review)) error {
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	root := filepath.Dir(dir)
	for _, f := range files {
		id, ok := strings.CutPrefix(f.Name(), "review-")
		if !ok {
			continue
		}
		path := filepath.Join(root, "agents", id)
		var m assignment
		if !panePattern.MatchString(id) || read(filepath.Join(path, "mission"), &m) != nil || m.ID != id || m.Goal != g.Name {
			return errors.New("missing or changed reviewed mission")
		}
		b, err := os.ReadFile(filepath.Join(path, "result"))
		if err != nil {
			return err
		}
		d, err := savedReview(root, m, b)
		if err != nil {
			return err
		}
		a, err := evidence(runs, "@"+d.Evidence)
		if err != nil || verdict(Goal{Budget: d.Budget}, a) != d.Verdict {
			return errors.New("verification evidence missing or changed")
		}
		add(d)
	}
	return nil
}
