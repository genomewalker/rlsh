package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecoverWatchAndReview(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".local/state/relay-shell")
	m, r := sampleReceipt(t)
	m.Key = "rlsh-" + strings.Repeat("a", 32)
	dir := filepath.Join(root, "agents", m.ID)
	bin := filepath.Join(home, ".local/bin")
	for _, path := range []string{dir, bin} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	marshal := func(v any) []byte {
		b, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	refuses := func(e error) {
		t.Helper()
		if e == nil {
			t.Fatal("unexpected success")
		}
	}
	ref := func(c string) string { return "rlsh-" + strings.Repeat(c, 32) }
	a := assignment{m, runLink{"test", ref("b")}}
	check(atomic(filepath.Join(dir, "mission"), marshal(a), true))
	interrupted := errors.New("interrupted")
	calls := 0
	lookup := func(name string, args any) ([]byte, error) {
		if name != "relay_launch_receipt" || args.(map[string]string)["request_id"] != m.ID {
			t.Fatal("replayed or retargeted", name)
		}
		calls++
		if calls == 1 {
			return nil, interrupted
		}
		return marshal(r), nil
	}
	if !errors.Is(m.observe(dir, nil, true, lookup), interrupted) {
		t.Fatal("watch not interrupted")
	}
	var restored assignment
	check(read(filepath.Join(dir, "mission"), &restored))
	write := func(request, key, summary string) {
		result := marshal(map[string]string{"request": request, "checkpoint": key, "summary": summary, "evidence": "run 123"})
		ledger := marshal(map[string]string{"key": "result-" + m.ID + ":rlsh", "snapshot": string(result)})
		check(os.WriteFile(filepath.Join(bin, "chitta"), []byte("#!/bin/sh\nprintf '%s' '"+string(ledger)+"'\n"), 0700))
	}
	write("unrelated", m.Key, "wrong request")
	_, err := m.result(dir)
	refuses(err)
	write(m.ID, "wrong", "wrong checkpoint")
	_, err = m.result(dir)
	refuses(err)
	if _, err = os.Stat(filepath.Join(dir, "result")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("early result")
	}
	write(m.ID, m.Key, "first")
	check(restored.observe(dir, nil, true, lookup))
	if calls != 2 {
		t.Fatal(calls)
	}
	write(m.ID, m.Key, "changed")
	_, err = m.result(dir)
	refuses(err)
	b, err := os.ReadFile(filepath.Join(dir, "result"))
	check(err)
	if !strings.Contains(string(b), "first") {
		t.Fatal("lost original")
	}
	check(run([]string{"goal", "test", "test"}))
	check(run([]string{"goal", "other", "other"}))
	check(run([]string{"agent", "show", m.ID}))
	record := func(goal, label, tag string, exit int) {
		check(run([]string{"begin", goal}))
		e := Attempt{Label: label, At: time.Now().UTC().Format(time.RFC3339Nano), Run: ref(tag), Exit: exit, Pipeline: "0"}
		check(atomic(filepath.Join(root, goal+".runs", label+".json"), marshal(e), true))
	}
	record("test", "pass", "c", 0)
	record("other", "pass", "d", 0)
	record("test", "fail", "e", 1)
	record("test", "lookup", "f", 0)
	check(run([]string{"linked", "test", ref("f"), "agent", "show", m.ID}))
	verify := func(goal, label string) error {
		return run([]string{"verify", goal, m.ID, "accept", label, "operator", "matched fixture"})
	}
	refuses(verify("other", "pass"))
	refuses(verify("test", "lookup"))
	refuses(run([]string{"stop", "test", "done", "lookup only", "lookup"}))
	refuses(verify("test", "fail"))
	r.Provider.Admitted = false
	check(atomic(filepath.Join(dir, "receipt"), marshal(r), false))
	refuses(verify("test", "pass"))
	ag := a
	ag.Provider = "antigravity"
	old := r
	r.Request.Provider = ag.Provider
	r.Bound.Provider = ag.Provider
	check(atomic(filepath.Join(dir, "mission"), marshal(ag), false))
	check(atomic(filepath.Join(dir, "receipt"), marshal(r), false))
	check(run([]string{"agent", "show", m.ID}))
	refuses(verify("test", "pass"))
	check(atomic(filepath.Join(dir, "mission"), marshal(a), false))
	old.Provider.Admitted = true
	check(atomic(filepath.Join(dir, "receipt"), marshal(old), false))
	check(verify("test", "pass"))
	refuses(verify("test", "pass"))
	check(run([]string{"status", "test"}))
	check(run([]string{"check-active", "test"}))
	d, err := savedReview(root, a, b)
	check(err)
	if d.Decision != "accept" || d.Verifier != "operator" || d.Reason != "matched fixture" || d.Evidence == "" || d.ReportSHA256 != reportDigest(b) {
		t.Fatal(d)
	}
	check(atomic(filepath.Join(dir, "result"), []byte(strings.Replace(string(b), "first", "other", 1)), false))
	refuses(run([]string{"status", "test"}))
	refuses(run([]string{"agent", "show", m.ID}))
}
