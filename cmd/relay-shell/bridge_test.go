package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckpoint(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "state")
	if e := private(root); e != nil {
		t.Fatal(e)
	}
	g := Goal{"alpha", "one", 30}
	runs := make([]Attempt, 10)
	for i := range runs {
		runs[i] = Attempt{Label: fmt.Sprint(i), Command: "secret", Dir: "privateDir", Pipeline: "1,0"}
	}
	b, e := snapshot(g, runs, "$(touch BAD)")
	if e != nil {
		t.Fatal(e)
	}
	key := token(b)
	c, e := validate(key, b)
	if !keyPattern.MatchString(key) || e != nil || len(c.Recent) != 8 || c.Recent[0].Label != "2" || c.Recent[0].Verdict != "partial" || strings.Contains(string(b), "secret") || strings.Contains(string(b), "privateDir") {
		t.Fatal(string(b), key, e)
	}
	if _, e = validate(key, append(b, ' ')); e == nil {
		t.Fatal("altered checkpoint accepted")
	}
	if _, e = snapshot(g, nil, strings.Repeat("x", 6001)); e == nil {
		t.Fatal("oversize accepted")
	}
	for _, bad := range []string{string(b) + "x", string(b) + "\n\n", strings.Repeat("x", maxSnapshot+3)} {
		if importPacket(root, key, strings.NewReader(bad)) == nil {
			t.Fatal("import accepted malformed data")
		}
	}
	if _, err := os.Stat(filepath.Join(root, "saved", key)); !os.IsNotExist(err) {
		t.Fatal("unexpected cache write")
	}
	if e = importPacket(root, key, strings.NewReader(string(b)+"\n")); e != nil {
		t.Fatal(e)
	}
	if _, err := os.Stat(filepath.Join(root, "alpha.json")); !os.IsNotExist(err) {
		t.Fatal("import selected a goal")
	}
	if e = remember(root, key, b); e != nil {
		t.Fatal(e)
	}
	if e = bridge(root, []string{"resume", key}); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "alpha.json")
	other, _ := json.Marshal(Goal{"alpha", "two", 0})
	if e = atomic(path, other, false); e != nil {
		t.Fatal(e)
	}
	if bridge(root, []string{"resume", key}) == nil {
		t.Fatal("conflicting goal accepted")
	}
	got, _ := os.ReadFile(path)
	if string(got) != string(other) {
		t.Fatal("overwritten")
	}
	if e = bridge(root, []string{"resume", "../../bad"}); e == nil {
		t.Fatal("path traversal")
	}
}

func TestRetainReference(t *testing.T) {
	g := Goal{Name: "example", Intent: "review"}
	r := &retainedResult{"report.json", "done", "018a47d9fe109278", "pass"}
	b, err := snapshotWithResult(g, nil, "read", r)
	if err != nil {
		t.Fatal(err)
	}
	c, err := validate(token(b), b)
	if err != nil || c.Result == nil || *c.Result != *r {
		t.Fatal(c, err)
	}
	r.Reference = "\x1b[31m"
	if _, err = snapshotWithResult(g, nil, "read", r); err == nil {
		t.Fatal("control byte accepted")
	}
}
