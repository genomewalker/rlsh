package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLostReplyRecovery(t *testing.T) {
	root := t.TempDir()
	const tab = "12345678-1234-1234-1234-123456789012"
	host, dir, actual := "mac", "/tmp", tab
	ref, err := newRef()
	if err != nil {
		t.Fatal(err)
	}
	link := runLink{"demo", ref}
	var id, reply string
	var execs, statuses int
	rpc := func(tool string, args any) ([]byte, error) {
		if tool == "relay_workspace_context" {
			if args.(map[string]string)["tab_id"] != tab {
				t.Fatal("wrong context target")
			}
			return json.Marshal(map[string]string{"tab_id": actual, "host": host, "directory": dir})
		}
		if tool != "relay_workspace_request" {
			t.Fatal(tool)
		}
		a := args.(map[string]any)
		if a["tab_id"] != tab {
			t.Fatal("wrong tab")
		}
		req := a["request"].(map[string]any)
		switch req["operation"] {
		case "exec":
			execs++
			id = req["job_id"].(string)
			base := filepath.Join(root, "tab-jobs")
			j, e := readJob(base, id)
			if e != nil || j.runLink != link || j.Host != host || j.Tab != tab || j.Directory != dir {
				t.Fatal("no durable link before exec", j, e)
			}
			data, e := os.ReadFile(filepath.Join(base, id))
			if e != nil || strings.Contains(string(data), "SECRET") {
				t.Fatal("unsafe job record", e)
			}
			return nil, errors.New("lost reply")
		case "status":
			statuses++
			if req["job_id"] != id || req["argv"] != nil {
				t.Fatal("bad recovery", req)
			}
			return []byte(reply), nil
		default:
			t.Fatal("unexpected operation")
		}
		return nil, nil
	}
	_, err = tabExec(root, link, tab, dir, []string{"relay-sh", "--json", "SECRET"}, rpc)
	if err == nil || !strings.Contains(err.Error(), "outcome unknown") {
		t.Fatal(err)
	}
	// Reopen from disk with only the goal and job ID.
	check := func(goal, key, want string) {
		t.Helper()
		err := tabWork(root, goal, []string{"recover", key}, rpc)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatal(want, err)
		}
	}
	check("other", id, "different goal")
	check("demo", "../bad", "invalid job")
	host = "remote"
	check("demo", id, "host changed")
	host = "mac"
	dir = "/var"
	check("demo", id, "directory mismatch")
	dir = "/tmp"
	actual = "different"
	check("demo", id, "tab or directory")
	actual = tab
	if statuses != 0 {
		t.Fatal("contacted wrong target")
	}
	for _, tc := range []struct{ id, state, code, want string }{
		{"other", "exited", "0", "invalid job receipt"}, {id, "running", "null", "still running"}, {id, "exited", "null", "unknown"}, {id, "exited", "17", "failed (exit 17)"}, {id, "exited", "0", ""},
	} {
		reply = fmt.Sprintf(`{"result":{"job":{"job_id":%q,"state":%q,"exit_code":%s},"stdout":"e30="}}`, tc.id, tc.state, tc.code)
		check("demo", id, tc.want)
	}
	if execs != 1 || statuses != 5 {
		t.Fatal(execs, statuses)
	}
}

func TestRefuseUnrecordedTabExec(t *testing.T) {
	root := t.TempDir()
	if e := os.WriteFile(filepath.Join(root, "tab-jobs"), nil, 0600); e != nil {
		t.Fatal(e)
	}
	const tab = "12345678-1234-1234-1234-123456789012"
	_, e := tabExec(root, runLink{}, tab, "/tmp", nil, func(tool string, _ any) ([]byte, error) {
		if tool != "relay_workspace_context" {
			t.Fatal("submitted despite journal failure")
		}
		return json.Marshal(map[string]string{"tab_id": tab, "host": "mac", "directory": "/tmp"})
	})
	if e == nil {
		t.Fatal("expected journal error")
	}
}

func TestTabOutputPages(t *testing.T) {
	root := t.TempDir()
	j := tabJob{ID: "test"}
	const chunk = 256 << 10
	for _, mode := range []string{"normal", "expired", "wrong offset", "too large", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			rpc := func(tool string, args any) ([]byte, error) {
				req := args.(map[string]any)["request"].(map[string]any)
				if req["operation"] != "status" || req["stdout_offset"] != calls*chunk || calls > 8 {
					t.Fatal(req)
				}
				calls++
				job := map[string]any{"job_id": j.ID, "state": "exited", "exit_code": 0}
				payload := strings.Repeat("x", chunk)
				if calls == 1 {
					job["state"] = "running"
					delete(job, "exit_code")
				}
				if calls == 3 && mode != "too large" {
					payload = "end"
				}
				end := (calls-1)*chunk + len(payload)
				if mode == "wrong offset" {
					end++
				}
				if mode == "unknown" {
					job["state"] = "unknown_after_daemon_restart"
				}
				return json.Marshal(map[string]any{"result": map[string]any{"job": job, "stdout": []byte(payload), "stdout_offset": end, "output_expired": mode == "expired"}})
			}
			got, err := j.status(root, rpc, 30000)
			if mode == "normal" {
				if err != nil || string(got) != strings.Repeat("x", chunk*2)+"end" || calls != 3 {
					t.Fatal(err, len(got), calls)
				}
			} else if err == nil || got != nil {
				t.Fatal("accepted invalid output")
			}
		})
	}
}

func TestTabTerminalFailure(t *testing.T) {
	root := t.TempDir()
	j := tabJob{ID: "test", Tab: "ABCDEF12-ABCD-4000-8000-ABCDEF123456", Directory: "/tmp", Host: "test"}
	rpc := func(tool string, args any) ([]byte, error) {
		if tool == "relay_workspace_context" {
			return json.Marshal(map[string]string{"tab_id": strings.ToLower(j.Tab), "host": j.Host, "directory": j.Directory})
		}
		if args.(map[string]any)["request"].(map[string]any)["operation"] != "status" {
			t.Fatal(args)
		}
		return []byte(`{"result":{"job":{"job_id":"test","state":"failed","error":"missing program"}}}`), nil
	}
	if _, err := j.status(root, rpc, 0); err == nil || !strings.Contains(err.Error(), "failed to start: missing program") || strings.Contains(err.Error(), "unknown") {
		t.Fatal(err)
	}
	if state, err := j.snapshotStatus(root, true, rpc); err != nil || !strings.Contains(state, "checked · failed") {
		t.Fatal(state, err)
	}
}
