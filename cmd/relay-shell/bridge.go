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
	"path/filepath"
	"regexp"
	"time"
)

// A checkpoint is a bounded summary. Never serialize Attempt directly here:
// commands, output, environment and per-attempt directories stay local.
type summary struct {
	Label    string `json:"label"`
	At       string `json:"at"`
	Exit     int    `json:"exit"`
	Pipeline string `json:"pipeline"`
	Millis   int64  `json:"elapsed_ms"`
	Verdict  string `json:"verdict"`
}
type retainedResult struct {
	Reference string `json:"reference"`
	State     string `json:"state"`
	Evidence  string `json:"attempt,omitempty"`
	Verdict   string `json:"verdict,omitempty"`
}
type checkpoint struct {
	Schema string          `json:"schema"`
	Goal   Goal            `json:"goal"`
	Host   string          `json:"host"`
	Dir    string          `json:"cwd"`
	Pane   string          `json:"relay_pane,omitempty"`
	Count  int             `json:"attempts"`
	Recent []summary       `json:"recent"`
	Next   string          `json:"next"`
	Result *retainedResult `json:"keep,omitempty"`
}

const schema = "rlsh/v1"
const maxSnapshot = 6000

var keyPattern = regexp.MustCompile("^rlsh-[0-9a-f]{32}$")
var panePattern = regexp.MustCompile("(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$")

func token(b []byte) string { return fmt.Sprintf("rlsh-%.16x", sha256.Sum256(b)) }

func snapshot(g Goal, runs []Attempt, next string) ([]byte, error) {
	return snapshotWithResult(g, runs, next, nil)
}
func snapshotWithResult(g Goal, runs []Attempt, next string, result *retainedResult) ([]byte, error) {
	host, e := os.Hostname()
	if e != nil {
		return nil, e
	}
	dir, e := os.Getwd()
	if e != nil {
		return nil, e
	}
	pane := os.Getenv("RELAY_PANE_ID")
	if !panePattern.MatchString(pane) {
		pane = ""
	}
	c := checkpoint{schema, g, host, dir, pane, len(runs), []summary{}, next, result}
	if len(runs) > 8 {
		runs = runs[len(runs)-8:]
	}
	for _, r := range runs {
		c.Recent = append(c.Recent, summary{r.Label, r.At, r.Exit, r.Pipeline, r.Millis, verdict(g, r)})
	}
	b, e := json.Marshal(c)
	if e != nil {
		return nil, e
	}
	_, e = validate(token(b), b)
	return b, e
}
func validate(key string, b []byte) (checkpoint, error) {
	var c checkpoint
	if len(b) > maxSnapshot {
		return c, errors.New("checkpoint exceeds 6000 bytes, shorten the note or goal")
	}
	if token(b) != key || json.Unmarshal(b, &c) != nil || c.Schema != schema || !valid.MatchString(c.Goal.Name) || c.Next == "" || c.Count < 0 || len(c.Recent) != min(8, c.Count) || c.Goal.Budget < 0 || !filepath.IsAbs(c.Dir) {
		return c, errors.New("invalid or mismatched rlsh checkpoint")
	}
	if r := c.Result; r != nil {
		if len(r.Reference) == 0 || len(r.Reference) > 512 || clean(r.Reference) != r.Reference || (r.State != "active" && r.State != "done" && r.State != "stopped" && r.State != "blocked") || (r.Evidence != "" && !regexp.MustCompile("^[0-9a-f]{16}$").MatchString(r.Evidence)) {
			return c, errors.New("invalid result reference or decision")
		}
	}
	// Reject unknown fields, duplicate keys and noncanonical encodings.
	canonical, _ := json.Marshal(c)
	if !bytes.Equal(b, canonical) {
		return c, errors.New("unexpected checkpoint fields or encoding")
	}
	return c, nil
}

// Use the trusted per-user install, even in a project with an altered PATH.
func helper(name string, limit int64, args ...string) ([]byte, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(home, ".local", "bin", name), args...)
	if name == "relay-workspace" {
		cmd.Stderr = os.Stderr
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	b, e := io.ReadAll(io.LimitReader(out, limit+1))
	if int64(len(b)) > limit {
		cancel()
		e = errors.New(name + " output too large")
	}
	if e != nil {
		cancel()
	}
	wait := cmd.Wait()
	if e != nil {
		return nil, e
	}
	if wait != nil {
		return nil, fmt.Errorf("%s failed, check the service and job before retrying: %w", name, wait)
	}
	return bytes.TrimSpace(b), nil
}
func ledger(key string) ([]byte, error) {
	b, e := helper("chitta", 65536, "ledger_get", "--session_id", key, "--project", "rlsh", "--exact_snapshot", "true", "--json")
	if e != nil {
		return nil, e
	}
	var result struct {
		Key       string `json:"key"`
		Snapshot  string `json:"snapshot"`
		Truncated bool   `json:"snapshot_truncated"`
	}
	if json.Unmarshal(b, &result) != nil || result.Key != key+":rlsh" || result.Truncated {
		return nil, errors.New("exact Chitta checkpoint unavailable on this host")
	}
	value := []byte(result.Snapshot)
	_, e = validate(key, value)
	return value, e
}
func remember(root, key string, b []byte) error {
	dir := filepath.Join(root, "saved")
	if e := private(dir); e != nil {
		return e
	}
	return atomic(filepath.Join(dir, key), b, false)
}
func saved(root string) error {
	dir := filepath.Join(root, "saved")
	if e := private(dir); e != nil {
		return e
	}
	files, e := os.ReadDir(dir)
	if e != nil {
		return e
	}
	for _, f := range files {
		key := f.Name()
		if !keyPattern.MatchString(key) {
			continue
		}
		b, e := os.ReadFile(filepath.Join(dir, key))
		if e != nil {
			return e
		}
		c, e := validate(key, b)
		if e != nil {
			return e
		}
		fmt.Printf("%s  %s  %s  %s\n", key, c.Goal.Name, clean(c.Host), clean(c.Next))
	}
	return nil
}
func publish(root string, b []byte) error {
	key := token(b)
	fmt.Fprintln(os.Stderr, "Chitta key", key+":rlsh")
	_, e := helper("chitta", 65536, "ledger_save", "--session_id", key, "--project", "rlsh", "--snapshot", string(b), "--json")
	if e != nil {
		return e
	}
	got, e := ledger(key)
	if e != nil {
		return e
	}
	if !bytes.Equal(got, b) {
		return errors.New("Chitta readback mismatch")
	}
	if e = remember(root, key, b); e != nil {
		return e
	}
	fmt.Println(key)
	return nil
}

func remote(root string, link runLink, host, dir string, argv ...string) ([]byte, error) {
	if host == "" || !filepath.IsAbs(dir) || clean(host) != host || clean(dir) != dir {
		return nil, errors.New("use a Relay host and absolute directory")
	}
	if host[0] == '@' {
		return tabExec(root, link, host[1:], dir, argv, relayCall)
	}
	return helper("relay-workspace", 2<<20, append([]string{"--host", host, "--directory", dir, "exec", "--"}, argv...)...)
}

// Import only a packet that matches a separately supplied content key.
// Read at most one optional newline beyond the packet size.
func importPacket(root, key string, r io.Reader) error {
	if !keyPattern.MatchString(key) {
		return errors.New("expected an rlsh checkpoint key")
	}
	b, err := io.ReadAll(io.LimitReader(r, maxSnapshot+2))
	if err != nil {
		return err
	}
	b = bytes.TrimSuffix(b, []byte("\n"))
	if _, err = validate(key, b); err != nil {
		return err
	}
	return remember(root, key, b)
}

func bridge(root string, args []string) error { return linkedBridge(root, args, runLink{}) }
func linkedBridge(root string, args []string, link runLink) error {
	op := args[0]
	if op == "import" && len(args) == 2 {
		if info, err := os.Stdin.Stat(); err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return errors.New("use rlsh import KEY < packet.json")
		}
		if err := importPacket(root, args[1], os.Stdin); err != nil {
			return err
		}
		fmt.Println(args[1])
		return nil
	}
	if op == "saved" && len(args) == 1 {
		return saved(root)
	}
	if op == "here" && len(args) == 1 {
		pane := os.Getenv("RELAY_PANE_ID")
		if !panePattern.MatchString(pane) {
			return errors.New("no Relay pane identity in this shell")
		}
		b, e := relayCall("relay_workspace_context", map[string]string{"pane_id": pane})
		if e != nil {
			return e
		}
		var ctx struct{ Host, Directory string }
		if json.Unmarshal(b, &ctx) != nil || ctx.Host == "" {
			return errors.New("invalid Relay context")
		}
		fmt.Printf("pane %s · tab workspace %s %s\n", pane, clean(ctx.Host), clean(ctx.Directory))
		return nil
	}
	if op == "on" && len(args) == 4 {
		b, e := remote(root, link, args[1], args[2], "relay-sh", "--json", args[3])
		if e != nil {
			return e
		}
		if !json.Valid(b) {
			return errors.New("expected structured Relay output")
		}
		fmt.Println(string(b))
		return nil
	}
	if (op != "inspect" && op != "resume" && op != "export") || (len(args) != 2 && len(args) != 4) || !keyPattern.MatchString(args[1]) {
		return errors.New("see work help for checkpoint and Relay syntax")
	}
	key := args[1]
	var b []byte
	var e error
	if len(args) == 4 {
		b, e = remote(root, link, args[2], args[3], "rlsh", "export", key)
		b = bytes.TrimSuffix(b, []byte("\n"))
	} else {
		b, e = os.ReadFile(filepath.Join(root, "saved", key))
		if errors.Is(e, os.ErrNotExist) {
			b, e = ledger(key)
		}
	}
	if e != nil {
		return e
	}
	c, e := validate(key, b)
	if e != nil {
		return e
	}
	if op == "export" {
		fmt.Println(string(b))
		return nil
	}
	w := io.Writer(os.Stdout)
	if op == "resume" {
		// The only stdout consumed by Zsh is a validated identifier. Never
		// replay a command, change directory, or merge foreign timings.
		w = os.Stderr
		path := filepath.Join(root, c.Goal.Name+".json")
		var local Goal
		e = read(path, &local)
		if !errors.Is(e, os.ErrNotExist) {
			if e != nil {
				return e
			}
			if local.Name != c.Goal.Name || local.Intent != c.Goal.Intent {
				return errors.New("local goal conflicts with checkpoint, inspect it instead")
			}
			if local.Budget != c.Goal.Budget {
				fmt.Fprintf(w, "Keeping local budget %d ms\n", local.Budget)
			}
		} else {
			data, _ := json.Marshal(c.Goal)
			if e = atomic(path, data, true); e != nil {
				return e
			}
		}
		if e = remember(root, key, b); e != nil {
			return e
		}
		fmt.Println(c.Goal.Name)
	}
	unit := "attempts"
	if c.Count == 1 {
		unit = "attempt"
	}
	fmt.Fprintf(w, "%s · %s\nSource %s %s · %d %s · budget %d ms\n", c.Goal.Name, clean(c.Goal.Intent), clean(c.Host), clean(c.Dir), c.Count, unit, c.Goal.Budget)
	for _, r := range c.Recent {
		fmt.Fprintf(w, "  %s · %s · %d ms · exit %d · pipe %s\n", clean(r.Label), clean(r.Verdict), r.Millis, r.Exit, clean(r.Pipeline))
	}
	if r := c.Result; r != nil {
		fmt.Fprintln(w, "Keep ·", clean(r.Reference), "·", r.State, clean(r.Evidence), clean(r.Verdict))
	}
	fmt.Fprintln(w, "Suggested next step (text only) ·", clean(c.Next))
	return nil
}
