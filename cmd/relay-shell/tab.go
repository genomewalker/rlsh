package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A run reference exists before execution. The evidence ID remains a digest
// of the completed journal entry. Neither belongs in a portable checkpoint.
type runLink struct {
	Goal string `json:"goal,omitempty"`
	Run  string `json:"run,omitempty"`
}

func newRef() (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("rlsh-%x", nonce), nil
}

type tabJob struct {
	runLink
	ID, Tab, Host, Directory, At string
	Key                          string `json:"checkpoint,omitempty"`
}

type relayRPC func(string, any) ([]byte, error)

func target(rpc relayRPC, tab, dir string) (string, error) {
	if !panePattern.MatchString(tab) || !filepath.IsAbs(dir) || clean(dir) != dir {
		return "", errors.New("use @TAB_UUID and an absolute directory")
	}
	ctx, err := rpc("relay_workspace_context", map[string]string{"tab_id": tab})
	if err != nil {
		return "", err
	}
	var w struct {
		Host, Directory string
		Tab             string `json:"tab_id"`
	}
	if json.Unmarshal(ctx, &w) != nil || !strings.EqualFold(w.Tab, tab) || w.Host == "" || clean(w.Host) != w.Host || w.Directory != filepath.Clean(dir) {
		return "", errors.New("tab or directory mismatch, inspect workspace context")
	}
	return w.Host, nil
}

func (j tabJob) request(rpc relayRPC, req map[string]any) ([]byte, error) {
	req["job_id"] = j.ID
	return rpc("relay_workspace_request", map[string]any{"tab_id": j.Tab, "request": req})
}

func (j tabJob) uncertain(err error) error {
	return fmt.Errorf("job %s outcome unknown (%w). Use work recover %s, do not resubmit", j.ID, err, j.ID)
}

func tabExec(root string, link runLink, tab, dir string, argv []string, rpc relayRPC) ([]byte, error) {
	host, err := target(rpc, tab, dir)
	if err != nil {
		return nil, err
	}
	id, err := newRef()
	if err != nil {
		return nil, err
	}
	if link.Run == "" {
		link.Run = id
	}
	j := tabJob{runLink: link, ID: id, Tab: tab, Host: host, Directory: filepath.Clean(dir), At: time.Now().UTC().Format(time.RFC3339Nano)}
	if len(argv) == 3 && argv[0] == "rlsh" && argv[1] == "export" {
		j.Key = argv[2]
	}
	base := filepath.Join(root, "tab-jobs")
	if err = private(base); err != nil {
		return nil, err
	}
	data, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	if err = atomic(filepath.Join(base, id), data, true); err != nil {
		return nil, err
	}
	fmt.Fprintln(os.Stderr, "Relay", host, tab, id)
	b, err := j.request(rpc, map[string]any{"operation": "exec", "argv": argv, "cwd": j.Directory, "timeout_seconds": 45})
	if err != nil {
		return nil, j.uncertain(err)
	}
	var start struct {
		Result struct {
			ID string `json:"job_id"`
		}
	}
	if json.Unmarshal(b, &start) != nil || start.Result.ID != id {
		return nil, j.uncertain(errors.New("invalid execution receipt"))
	}
	return j.status(root, rpc, 30000)
}

func (j tabJob) status(root string, rpc relayRPC, wait int) ([]byte, error) {
	const chunk = 256 << 10
	const limit = 2 << 20
	deadline := time.Now().Add(50 * time.Second)
	var out, diag []byte
	for {
		if time.Now().After(deadline) {
			return nil, j.uncertain(errors.New("output deadline reached"))
		}
		reply, err := j.page(root, rpc, wait, len(out), len(diag))
		if err != nil {
			return nil, err
		}
		v := reply.Result
		if v.Job.State == "failed" {
			return nil, fmt.Errorf("job %s failed to start: %s", j.ID, clean(v.Job.Error))
		}
		if v.Expired {
			return nil, fmt.Errorf("job %s output expired", j.ID)
		}
		if len(out)+len(diag)+len(v.Stdout)+len(v.Stderr) > limit {
			return nil, fmt.Errorf("job %s output exceeds 2 MiB", j.ID)
		}
		out = append(out, v.Stdout...)
		diag = append(diag, v.Stderr...)
		if (v.OO != nil && *v.OO != len(out)) || (v.EO != nil && *v.EO != len(diag)) {
			return nil, j.uncertain(errors.New("invalid output offset"))
		}
		r := v.Job
		if r.Exit == nil {
			if wait > 0 {
				if len(v.Stdout)+len(v.Stderr) == 0 {
					time.Sleep(100 * time.Millisecond)
				}
				continue
			}
			return nil, fmt.Errorf("job %s still running. Use work recover %s", j.ID, j.ID)
		}
		if len(v.Stdout) >= chunk || len(v.Stderr) >= chunk {
			continue
		}
		if *r.Exit != 0 {
			return nil, fmt.Errorf("job %s failed (exit %d): %s", j.ID, *r.Exit, clean(string(diag)))
		}
		return out, nil
	}
}

type jobReply struct {
	Result struct {
		Stdout, Stderr []byte
		Expired        bool `json:"output_expired"`
		OO             *int `json:"stdout_offset"`
		EO             *int `json:"stderr_offset"`
		Job            struct {
			ID    string `json:"job_id"`
			State string
			Error string
			Exit  *int `json:"exit_code"`
		}
	}
}

func (j tabJob) lookup(root string, rpc relayRPC, wait int) (jobReply, error) {
	return j.page(root, rpc, wait, 0, 0)
}
func (j tabJob) page(root string, rpc relayRPC, wait, oo, eo int) (jobReply, error) {
	var reply jobReply
	b, err := j.request(rpc, map[string]any{"operation": "status", "wait_millis": min(wait, 15000), "stdout_offset": oo, "stderr_offset": eo})
	if err != nil {
		return reply, j.uncertain(err)
	}
	if json.Unmarshal(b, &reply) != nil || reply.Result.Job.ID != j.ID {
		return reply, j.uncertain(errors.New("invalid job receipt"))
	}
	r := reply.Result.Job

	state := "running"
	if r.State == "exited" && r.Exit != nil {
		state = fmt.Sprintf("exit %d", *r.Exit)
	} else if r.State == "failed" && r.Exit == nil {
		state = "failed"
	} else if r.State != "running" || r.Exit != nil {
		return reply, j.uncertain(fmt.Errorf("state %q", clean(r.State)))
	}
	if err = j.note(root, state); err != nil {
		return reply, fmt.Errorf("saving job observation: %w", err)
	}
	return reply, nil
}

func readJob(base, id string) (tabJob, error) {
	var j tabJob
	if !keyPattern.MatchString(id) {
		return j, errors.New("invalid job ID")
	}
	if err := read(filepath.Join(base, id), &j); err != nil {
		return j, err
	}
	if j.ID != id || !keyPattern.MatchString(j.Run) || !panePattern.MatchString(j.Tab) || j.Host == "" || !filepath.IsAbs(j.Directory) || filepath.Clean(j.Directory) != j.Directory || (j.Key != "" && !keyPattern.MatchString(j.Key)) || (j.Goal != "" && !valid.MatchString(j.Goal)) {
		return j, errors.New("invalid local job record")
	}
	return j, nil
}

// Recovery has no argv and can only issue a status request. A successful
// checkpoint read prints the verified packet, never applies or imports it.
func tabWork(root, goal string, args []string, rpc relayRPC) error {
	base := filepath.Join(root, "tab-jobs")
	if err := private(base); err != nil {
		return err
	}
	if len(args) == 1 && args[0] == "jobs" {
		entries, err := os.ReadDir(base)
		if err != nil {
			return err
		}
		for _, f := range entries {
			if !keyPattern.MatchString(f.Name()) {
				continue
			}
			j, err := readJob(base, f.Name())
			if err != nil {
				return err
			}
			if goal != "" && j.Goal != goal {
				continue
			}
			fmt.Println(clean(strings.Join([]string{j.At, j.ID, j.Goal, j.Host, "@" + j.Tab, j.Directory, "run", j.Run, j.Key}, " ")))
		}
		return nil
	}
	if len(args) != 2 || args[0] != "recover" {
		return errors.New("use work jobs or work recover JOB_ID")
	}
	j, err := readJob(base, args[1])
	if err != nil {
		return err
	}
	if goal != "" && j.Goal != goal {
		return errors.New("job belongs to a different goal")
	}
	host, err := target(rpc, j.Tab, j.Directory)
	if err != nil {
		return err
	}
	if host != j.Host {
		return errors.New("Relay host changed, refusing recovery")
	}
	out, err := j.status(root, rpc, 0)
	if err != nil {
		return err
	}
	if j.Key != "" {
		out = []byte(strings.TrimSuffix(string(out), "\n"))
		if _, err = validate(j.Key, out); err != nil {
			return err
		}
	} else if !json.Valid(out) {
		return errors.New("expected structured Relay output")
	}
	fmt.Println(string(out))
	return nil
}
