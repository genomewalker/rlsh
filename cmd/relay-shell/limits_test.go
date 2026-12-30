package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testPlan(t *testing.T) (string, Goal, recipe) {
	t.Helper()
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile("value", []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	return t.TempDir(), Goal{Name: "sample", Intent: "repair value"}, recipe{
		Owner: "tester", Directory: cwd, Attempts: 2, Seconds: 10, Progress: "value",
		Check:   []string{"/bin/sh", "-c", "test \"$(cat value)\" = fixed"},
		Correct: []string{"/bin/sh", "-c", "echo fixed > value"},
		Confirm: []string{"/usr/bin/grep", "-qx", "fixed", "value"},
	}
}

func freezeRun(t *testing.T, dir string, g Goal, p recipe) boundedRun {
	t.Helper()
	b, _ := json.Marshal(p)
	if err := os.WriteFile("plan", b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := limitedWork(dir, g, "plan", []string{"plan"}); err != nil {
		t.Fatal(err)
	}
	var r boundedRun
	if err := read(filepath.Join(dir, "limits"), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBoundedOutcomes(t *testing.T) {
	for _, tc := range []struct {
		want             string
		change           func(*recipe)
		steps, remaining int
	}{
		{"confirmed", func(*recipe) {}, 4, 1},
		{"attempt limit", func(p *recipe) { p.Correct[2] = "echo x >> value" }, 5, 0},
		{"no progress", func(p *recipe) { p.Correct[2] = "true" }, 2, 1},
		{"confirmation failed", func(p *recipe) { p.Confirm = []string{"/bin/sh", "-c", "exit 1"} }, 4, 1},
		{"correction failed", func(p *recipe) { p.Correct[2] = "exit 2" }, 2, 1},
		{"execution uncertain", func(p *recipe) { p.Check = []string{"/missing-rlsh-check"} }, 1, 2},
		{"check error", func(p *recipe) { p.Check[2] = "exit 2" }, 1, 2},
		{"deadline or cancellation, outcome uncertain", func(p *recipe) { p.Check[2] = "sleep 20"; p.Seconds = 1 }, 1, 2},
	} {
		t.Run(tc.want, func(t *testing.T) {
			dir, g, p := testPlan(t)
			tc.change(&p)
			r := freezeRun(t, dir, g, p)
			args := []string{r.Allowed.id()}
			err := limitedWork(dir, g, "advance", args)
			if (err == nil) != (tc.want == "confirmed") {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "limits")
			if err = read(path, &r); err != nil {
				t.Fatal(err)
			}
			if r.State != tc.want || len(r.Steps) != tc.steps || r.Remaining != tc.remaining {
				t.Fatal(r)
			}
			before, _ := os.ReadFile(path)
			if limitedWork(dir, g, "advance", args) == nil || limitedWork(dir, g, "plan", []string{"plan"}) == nil {
				t.Fatal("replayed")
			}
			after, err := os.ReadFile(path)
			if err != nil || string(before) != string(after) {
				t.Fatal("changed terminal state")
			}
		})
	}
}

func TestBoundedAuthority(t *testing.T) {
	for _, test := range []string{"closed", "cwd", "interrupted", "digest", "cancelled", "symlink"} {
		t.Run(test, func(t *testing.T) {
			dir, g, p := testPlan(t)
			p.Check[2] = "touch ran; exit 1"
			r := freezeRun(t, dir, g, p)
			id := r.Allowed.id()
			path := filepath.Join(dir, "limits")
			switch test {
			case "closed":
				if err := decide(dir, g, nil, "stop", []string{"blocked", "wait"}); err != nil {
					t.Fatal(err)
				}
			case "cwd":
				t.Chdir(t.TempDir())
			case "interrupted":
				r.Deadline = time.Now().UTC()
				r.State = "in flight or interrupted"
				r.Remaining--
				if err := r.save(path, false); err != nil {
					t.Fatal(err)
				}
			case "digest":
				id += "0"
			case "cancelled":
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				if err := r.advance(ctx, path, g); err == nil {
					t.Fatal("ignored cancellation")
				}
			case "symlink":
				if err := os.Rename("value", "old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("old", "value"); err != nil {
					t.Fatal(err)
				}
			}
			if limitedWork(dir, g, "advance", []string{id}) == nil {
				t.Fatal("advanced")
			}
			if test == "symlink" {
				if err := read(path, &r); err != nil || r.State != "progress unavailable" || r.Remaining != 2 {
					t.Fatal(r)
				}
			} else {
				for _, f := range []string{"ran", filepath.Join(p.Directory, "ran")} {
					if _, err := os.Stat(f); !os.IsNotExist(err) {
						t.Fatal("unexpected launch")
					}
				}
			}
		})
	}
}
func TestBoundedPlanValidation(t *testing.T) {
	_, _, p := testPlan(t)
	b, _ := json.Marshal(p)
	for _, bad := range []string{string(b) + "{}", strings.Replace(string(b), "tester", "", 1), strings.Replace(string(b), "value", "../value", 1), strings.Replace(string(b), "/bin/sh", "sh", 1), strings.Replace(string(b), "attempts", "bogus", 1)} {
		if _, err := parseRecipe([]byte(bad)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	p.Confirm = p.Check
	b, _ = json.Marshal(p)
	if _, err := parseRecipe(b); err == nil {
		t.Fatal("same command")
	}
}
