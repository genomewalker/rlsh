package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func sampleReceipt(t *testing.T) (mission, receipt) {
	t.Helper()
	m := mission{"24c5a824-d354-4d48-9357-74cf745cb738", "key", "codex", "primary", "sol", "This Mac", "/tmp", "sha"}
	var r receipt
	raw := `{"request_id":"24c5a824-d354-4d48-9357-74cf745cb738","launch_state":"observed","request":{"provider":"codex","account":"primary","model":"sol","host":"This Mac","cwd":"/tmp","brief_sha256":"sha","permission_mode":"read_only"},"created":{"status":"created","pane_id":"9284817d-ac6f-4efb-88be-58438bd37b25"},"bound":{"status":"bound","provider":"codex","account":"primary","account_matches":true,"session_id":"x"},"provider":{"status":"admitted","admitted":true,"observed_model":"sol"},"first_turn":{"brief_match":true,"session_id":"x","assistant_output":true}}`
	if e := json.Unmarshal([]byte(raw), &r); e != nil {
		t.Fatal(e)
	}
	return m, r
}
func TestReceipt(t *testing.T) {
	m, r := sampleReceipt(t)
	if s, e := m.inspect(r); s != "admitted" || e != nil {
		t.Fatal(s, e)
	}
	for i, mutate := range []func(*receipt){
		func(a *receipt) { a.ID = "other" }, func(a *receipt) { a.Request.Mode = "yolo" }, func(a *receipt) { a.Request.Cwd = "/" },
		func(a *receipt) { a.Request.Digest = "other" }, func(a *receipt) { a.Bound.Matches = false }, func(a *receipt) { a.Bound.Session = "y" },
		func(a *receipt) { a.Latest.Model = "other" }, func(a *receipt) { a.Provider.Status = "refused" }, func(a *receipt) { a.First.Match = nil },
		func(a *receipt) { a.Bound.Status = "pending" }, func(a *receipt) { a.First.Output = false; a.Provider.Admitted = false },
	} {
		a := r
		mutate(&a)
		if s, _ := m.inspect(a); s == "admitted" {
			t.Fatal(i)
		}
	}
	a := r
	a.Request.Provider = "antigravity"
	a.Bound.Provider = "antigravity"
	ag := m
	ag.Provider = "antigravity"
	if s, e := ag.inspect(a); s != "bound-only" || e != nil {
		t.Fatal(s, e)
	}
	if pinnedHost("other", "node") || pinnedHost("node", "") || pinnedHost("", "") || pinnedHost("a b", "a b") || !pinnedHost("node.example.org", "node.example.org") {
		t.Fatal("host mapping")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if ok, _ := m.result(dir); ok {
		t.Fatal("missing report")
	}
	bin := filepath.Join(dir, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(bin, "chitta")
	for i, v := range []string{"wrong", "key", "key"} {
		report, _ := json.Marshal(map[string]string{"request": m.ID, "checkpoint": v, "summary": "test", "evidence": string(rune('a' + i))})
		ledger, _ := json.Marshal(map[string]string{"key": "result-" + m.ID + ":rlsh", "snapshot": string(report)})
		if e := os.WriteFile(fake, []byte("#!/bin/sh\necho '"+string(ledger)+"'\n"), 0700); e != nil {
			t.Fatal(e)
		}
		if ok, e := m.result(dir); ok != (i == 1) {
			t.Fatal(i, e)
		}
	}
}

func TestRefreshRetainedLaunch(t *testing.T) {
	m, r := sampleReceipt(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "brief")
	brief := []byte("bounded task")
	if err := os.WriteFile(file, brief, 0600); err != nil {
		t.Fatal(err)
	}
	m.Digest = reportDigest(brief)
	r.Request.Digest = m.Digest
	r.Request.Brief = file
	r.Endpoint = launchEndpoint{"00000000-0000-4000-8000-000000000001", "mac-local"}
	r.Launch = r.Endpoint
	r.State = "started"
	r.Provider.Admitted = false
	r.First.Output = false
	calls := 0
	rpc := func(name string, args any) ([]byte, error) {
		calls++
		p := args.(map[string]string)
		if name != "relay_launch_agent" || p["request_id"] != m.ID || p["instance"] != r.Endpoint.Instance || p["brief_path"] != file || p["permission_mode"] != "read_only" {
			t.Fatal(name, p)
		}
		a := r
		a.State = "observed"
		a.Provider.Admitted = true
		a.First.Output = true
		if calls == 2 {
			a.Created.Pane = m.ID
		}
		return json.Marshal(a)
	}
	if _, err := m.refresh(dir, r, rpc); err != nil {
		t.Fatal(err)
	}
	if _, err := m.refresh(dir, r, rpc); err == nil {
		t.Fatal("changed pane")
	}
	for _, change := range []func(*receipt){
		func(a *receipt) { a.State = "not_found" }, func(a *receipt) { a.State = "unknown" }, func(a *receipt) { a.State = "admitted" },
		func(a *receipt) { a.Endpoint.Instance = m.ID }, func(a *receipt) { a.Endpoint.Store = "memory"; a.Launch = a.Endpoint },
		func(a *receipt) { a.Request.Mode = "account" }, func(a *receipt) { a.Request.Brief = "/other" }, func(a *receipt) { a.ID = "other" },
	} {
		a := r
		change(&a)
		if _, err := m.refresh(dir, a, rpc); err == nil {
			t.Fatal("unsafe refresh")
		}
	}
	if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.refresh(dir, r, rpc); err == nil || calls != 2 {
		t.Fatal("unsafe call", calls)
	}
}

func TestWatchRecordsRefusal(t *testing.T) {
	for _, provider := range []string{"codex", "antigravity"} {
		m, r := sampleReceipt(t)
		dir := t.TempDir()
		m.Provider, r.Request.Provider, r.Bound.Provider = provider, provider, provider
		brief := []byte("bounded task")
		m.Digest = reportDigest(brief)
		r.Request.Digest = m.Digest
		r.Request.Brief = filepath.Join(dir, "brief")
		if err := os.WriteFile(r.Request.Brief, brief, 0600); err != nil {
			t.Fatal(err)
		}
		r.Endpoint = launchEndpoint{m.ID, "mac-local"}
		r.Launch = r.Endpoint
		r.State, r.Provider.Status, r.Bound.Status = "started", "unknown", "pending"
		r.Provider.Admitted, r.First.Output = false, false
		calls := 0
		rpc := func(name string, args any) ([]byte, error) {
			calls++
			if calls == 1 && name == "relay_launch_receipt" {
				return json.Marshal(r)
			}
			if calls != 2 || name != "relay_launch_agent" || args.(map[string]string)["request_id"] != m.ID {
				t.Fatal(name, args)
			}
			a := r
			a.Provider.Status = "refused"
			return json.Marshal(a)
		}
		if err := m.observe(dir, nil, true, rpc); err == nil || calls != 2 {
			t.Fatal(err, calls)
		}
		got, state, err := localReceipt(dir, m)
		if err == nil || confirmed(state) || got.Provider.Status != "refused" {
			t.Fatal(got, state, err)
		}
	}
}
