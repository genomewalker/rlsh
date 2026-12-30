package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

// Trusted local programs. The digest selects a reviewed plan, not a sandbox.
type recipe struct {
	Owner     string   `json:"owner"`
	Directory string   `json:"cwd"`
	Attempts  int      `json:"attempts"`
	Seconds   int      `json:"seconds"`
	Progress  string   `json:"progress"`
	Check     []string `json:"check"`
	Correct   []string `json:"correct"`
	Confirm   []string `json:"confirm"`
}

type allowance struct {
	Goal          Goal
	DecisionAt    string
	Host          string
	UID           int
	Device, Inode uint64
	Plan          recipe
}

func (a allowance) id() string {
	b, _ := json.Marshal(a)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type stepResult struct {
	Action string
	At     time.Time
	Exit   *int
}
type boundedRun struct {
	Allowed   allowance
	Remaining int
	Deadline  time.Time
	State     string
	Steps     []stepResult
}

func parseRecipe(b []byte) (recipe, error) {
	var p recipe
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if !utf8.Valid(b) || d.Decode(&p) != nil || d.Decode(new(any)) != io.EOF {
		return p, errors.New("expected one UTF-8 plan, see work manual")
	}
	if !valid.MatchString(p.Owner) || !filepath.IsAbs(p.Directory) || !valid.MatchString(p.Progress) || p.Seconds < 1 || p.Seconds > 3600 || p.Attempts < 1 || p.Attempts > 100 {
		return p, errors.New("need owner, absolute cwd, progress filename, 1–3600 seconds and 1–100 corrections")
	}
	for _, args := range [][]string{p.Check, p.Correct, p.Confirm} {
		if len(args) == 0 || !filepath.IsAbs(args[0]) {
			return p, errors.New("use absolute program paths")
		}
		for _, arg := range args {
			if strings.ContainsRune(arg, 0) {
				return p, errors.New("invalid program argument")
			}
		}
	}
	if slices.Equal(p.Check, p.Confirm) || slices.Equal(p.Check, p.Correct) || slices.Equal(p.Correct, p.Confirm) {
		return p, errors.New("supply separate check, correction and confirmation commands")
	}
	return p, nil
}

func captureAllowance(dir string, g Goal, p recipe) (allowance, error) {
	d, err := loadDecision(dir)
	if err != nil {
		return allowance{}, err
	}
	if err = d.active(); err != nil {
		return allowance{}, err
	}
	host, err := os.Hostname()
	if err != nil {
		return allowance{}, err
	}
	cwd, err := os.Getwd()
	if err != nil || cwd != p.Directory {
		return allowance{}, errors.New("plan must use the current directory")
	}
	info, err := os.Stat(".")
	if err != nil {
		return allowance{}, err
	}
	st := info.Sys().(*syscall.Stat_t)
	return allowance{g, d.At, host, os.Getuid(), uint64(st.Dev), uint64(st.Ino), p}, nil
}

func (r boundedRun) save(path string, create bool) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return atomic(path, b, create)
}

func (r boundedRun) show() {
	b, _ := json.Marshal(r.Allowed.Plan)
	fmt.Printf("%s · %s · %d corrections left · %s\n%s\n", r.Allowed.Goal.Name, clean(r.State), r.Remaining, r.Allowed.id(), b)
	if !r.Deadline.IsZero() {
		fmt.Println("  deadline", r.Deadline.Format(time.RFC3339Nano))
	}
	for _, s := range r.Steps {
		result := "unknown"
		if s.Exit != nil {
			result = fmt.Sprintf("exit %d", *s.Exit)
		}
		fmt.Println(" ", s.At.Format(time.RFC3339Nano), clean(s.Action), result)
	}
}

func limitedWork(dir string, g Goal, op string, args []string) error {
	path := filepath.Join(dir, "limits")
	var r boundedRun
	switch {
	case op == "plan" && len(args) == 1:
		b, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		p, err := parseRecipe(b)
		if err != nil {
			return err
		}
		a, err := captureAllowance(dir, g, p)
		if err != nil {
			return err
		}
		r = boundedRun{Allowed: a, Remaining: p.Attempts, State: "ready"}
		if err = r.save(path, true); err != nil {
			return err
		}
		r.show()
		return nil
	case op == "limits" && len(args) == 0:
		if err := read(path, &r); err != nil {
			return err
		}
		r.show()
		return nil
	case op == "advance" && len(args) == 1:
		// Do not hold the goal edit lock. An operator can stop between steps.
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return err
		}
		if err = read(path, &r); err != nil {
			return err
		}
		if args[0] != r.Allowed.id() {
			return errors.New("digest mismatch, inspect work limits")
		}
		if r.State != "ready" || !r.Deadline.IsZero() || len(r.Steps) != 0 || r.Remaining != r.Allowed.Plan.Attempts {
			return errors.New("plan already started, inspect work limits")
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer cancel()
		err = r.advance(ctx, path, g)
		r.show()
		return err
	}
	return errors.New("use work plan FILE, work limits or work advance DIGEST")
}

func fingerprint(name string) ([32]byte, error) {
	var zero [32]byte
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return zero, errors.New("progress must be a regular file")
	}
	const max = 8 << 20
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return zero, err
	}
	if len(b) > max {
		return zero, errors.New("progress file exceeds 8 MiB")
	}
	return sha256.Sum256(b), nil
}

func (r *boundedRun) advance(parent context.Context, path string, g Goal) error {
	p := r.Allowed.Plan
	ctx, cancel := context.WithTimeout(parent, time.Duration(p.Seconds)*time.Second)
	defer cancel()
	end, _ := ctx.Deadline()
	r.Deadline = end.UTC()
	stop := func(reason string) error {
		r.State = reason
		if err := r.save(path, false); err != nil {
			return err
		}
		if reason == "confirmed" {
			return nil
		}
		return errors.New(reason)
	}
	authorized := func() bool {
		a, err := captureAllowance(filepath.Dir(path), g, p)
		return err == nil && a.id() == r.Allowed.id()
	}
	seen := map[[32]byte]bool{}
	action, args := "check", p.Check
	for {
		if !authorized() {
			return stop("authority changed")
		}
		if ctx.Err() != nil {
			return stop("deadline or cancellation")
		}
		if action == "correct" {
			if r.Remaining <= 0 {
				return stop("attempt limit")
			}
			before, err := fingerprint(p.Progress)
			if err != nil {
				return stop("progress unavailable")
			}
			if seen[before] {
				return stop("no progress")
			}
			seen[before] = true
			r.Remaining--
		}
		// Persist the debit and intent before launch. A lost completion is never retried.
		r.State = "in flight or interrupted"
		r.Steps = append(r.Steps, stepResult{Action: action, At: time.Now().UTC()})
		if err := r.save(path, false); err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		err := cmd.Run()
		if ctx.Err() != nil || time.Now().After(end) {
			return stop("deadline or cancellation, outcome uncertain")
		}
		if cmd.ProcessState == nil || !cmd.ProcessState.Exited() {
			return stop("execution uncertain")
		}
		code := cmd.ProcessState.ExitCode()
		r.Steps[len(r.Steps)-1].Exit = &code
		if !authorized() {
			return stop("authority changed")
		}
		switch action {
		case "check":
			switch code {
			case 0:
				action, args = "confirm", p.Confirm
			case 1:
				action, args = "correct", p.Correct
			default:
				return stop("check error")
			}
		case "correct":
			if err != nil {
				return stop("correction failed")
			}
			after, e := fingerprint(p.Progress)
			if e != nil {
				return stop("progress unavailable")
			}
			if seen[after] {
				return stop("no progress")
			}
			action, args = "check", p.Check
		case "confirm":
			if err != nil {
				return stop("confirmation failed")
			}
			return stop("confirmed")
		}
	}
}
