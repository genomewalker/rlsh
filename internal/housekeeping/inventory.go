package housekeeping

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Item struct {
	LastUse  *Use      `json:"last_use,omitempty"`
	Kind     string    `json:"kind"`
	Path     string    `json:"path"`
	Owner    *Owner    `json:"owner,omitempty"`
	Modified time.Time `json:"modified"`
	Blockers []string  `json:"blockers"`
}
type Report struct {
	Host     string    `json:"host"`
	At       time.Time `json:"at"`
	Items    []Item    `json:"items"`
	Warnings []string  `json:"warnings,omitempty"`
}

func entries(r *Report, dir string) []os.DirEntry {
	files, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		r.Warnings = append(r.Warnings, err.Error())
	}
	return files
}
func metadata(path string) []byte {
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() || st.Size() > 16384 {
		return nil
	}
	f, e := os.Open(path)
	if e != nil {
		return nil
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, 16385))
	if e != nil || len(b) > 16384 {
		return nil
	}
	return b
}
func (r *Report) add(kind, path string, owner *Owner, reasons ...string) {
	i := Item{Kind: kind, Path: path, Owner: owner, Blockers: reasons}
	if owner == nil {
		i.Blockers = append(i.Blockers, "owner unknown")
	}
	if st, e := os.Lstat(path); e == nil && st.IsDir() {
		i.Modified = st.ModTime()
	} else {
		i.Blockers = append(i.Blockers, "missing or unexpected path")
	}
	r.Items = append(r.Items, i)
}

// Only the bridge manages this runtime namespace. A Git registration may
// point anywhere, including through an alias or to a now missing child.
var bridgePath = regexp.MustCompile(`^/run/user/[0-9]+/relay-bridge(/|$)`)

func inventoryPath(path string, excluded func(string) bool) (string, bool) {
	original := path
	for {
		if excluded(path) {
			return "", false
		}
		real, err := filepath.EvalSymlinks(path)
		if err == nil {
			if excluded(real) {
				return "", false
			}
			suffix, err := filepath.Rel(path, original)
			if err != nil {
				return "", false
			}
			resolved := filepath.Join(real, suffix)
			return resolved, !excluded(resolved)
		}
		// An unresolved symlink, permission failure or loop is not a trusted
		// location. For a missing leaf, check the nearest existing parent.
		if !os.IsNotExist(err) {
			return "", false
		}
		if _, e := os.Lstat(path); !os.IsNotExist(e) {
			return "", false
		}
		parent := filepath.Dir(path)
		if parent == path {
			return "", false
		}
		path = parent
	}
}

// Read Git's administrative records, never run programs from a discovered
// checkout. A linked checkout is not evidence that Relay created it.
func (r *Report) repo(base, dir string, seen map[string]bool, excluded func(string) bool) {
	git := filepath.Join(dir, ".git")
	if st, e := os.Lstat(git); e != nil || !st.IsDir() {
		return
	}
	for _, d := range entries(r, filepath.Join(git, "worktrees")) {
		if !d.IsDir() {
			continue
		}
		admin := filepath.Join(git, "worktrees", d.Name())
		pointer := strings.TrimSuffix(string(metadata(filepath.Join(admin, "gitdir"))), "\n")
		if filepath.Base(pointer) != ".git" {
			r.Warnings = append(r.Warnings, "unreadable worktree record "+admin)
			continue
		}
		if !filepath.IsAbs(pointer) {
			pointer = filepath.Join(admin, pointer)
		}
		path, allowed := inventoryPath(filepath.Dir(pointer), excluded)
		if !allowed {
			r.Warnings = append(r.Warnings, "skipped protected or unresolved worktree registration "+admin)
			continue
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		reasons := []string{"Git changes, commits and live users require review"}
		for _, name := range []string{"locked", "rebase-apply", "rebase-merge", "MERGE_HEAD", "CHERRY_PICK_HEAD", "BISECT_LOG"} {
			if _, e := os.Lstat(filepath.Join(admin, name)); !os.IsNotExist(e) {
				reasons = append(reasons, name)
			}
		}
		if !strings.HasPrefix(string(metadata(filepath.Join(admin, "HEAD"))), "ref: refs/heads/") {
			reasons = append(reasons, "detached or unknown HEAD")
		}
		r.add("worktree", path, nil, reasons...)
		var u Use
		if json.Unmarshal(metadata(usagePath(base, path)), &u) == nil && u.Path == path && u.Source != "" {
			r.Items[len(r.Items)-1].LastUse = &u
		}
	}
}

func Scan(home, tmp string) Report {
	host, _ := os.Hostname()
	r := Report{Host: host, At: time.Now().UTC(), Items: []Item{}}
	base := root(home)
	for _, d := range entries(&r, base) {
		if !d.IsDir() || !strings.HasPrefix(d.Name(), "run-") {
			continue
		}
		path := filepath.Join(base, d.Name())
		var s Scratch
		var owner *Owner
		if json.Unmarshal(metadata(path+".json"), &s) == nil && s.Path == path && s.Source != "" {
			owner = &s.Owner
		}
		reason := "empty or unreadable, activity unknown"
		if len(entries(&r, path)) > 0 {
			reason = "contains files, keep until reviewed"
		}
		r.add("scratch", path, owner, reason)
	}
	seen := map[string]bool{}
	dev := filepath.Join(home, "dev")
	for _, d := range entries(&r, dev) {
		if d.IsDir() {
			r.repo(base, filepath.Join(dev, d.Name()), seen, bridgePath.MatchString)
		}
	}
	for _, d := range entries(&r, tmp) {
		if !d.IsDir() {
			continue
		}
		name := d.Name()
		switch {
		case strings.HasPrefix(name, fmt.Sprintf("relay-ssh-%d-", os.Getuid())):
			r.add("connection", filepath.Join(tmp, name), nil, "connection may be shared")
		case strings.HasPrefix(name, "relay-before-restart-") && strings.HasSuffix(name, ".app"):
			r.add("rollback", filepath.Join(tmp, name), nil, "rollback or running process may need this copy")
		}
	}
	return r
}

func List(out io.Writer, jsonMode bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	r := Scan(home, "/tmp")
	if jsonMode {
		return json.NewEncoder(out).Encode(r)
	}
	fmt.Fprintf(out, "%q · %d items · read only · linked worktrees under ~/dev, scratch and Relay temporary folders\n", r.Host, len(r.Items))
	for _, i := range r.Items {
		owner := ""
		if u := i.LastUse; u != nil {
			owner = fmt.Sprintf(" observed %q job=%q pane=%q goal=%q at %s", u.Source, u.Job, u.Pane, u.Goal, u.At.Format(time.RFC3339))
		}
		if i.Owner != nil {
			owner = fmt.Sprintf(" %q job=%q pane=%q goal=%q", i.Owner.Source, i.Owner.Job, i.Owner.Pane, i.Owner.Goal)
		}
		fmt.Fprintf(out, "%-11s %q%s · %s\n", i.Kind, i.Path, owner, strings.Join(i.Blockers, ", "))
	}
	for _, w := range r.Warnings {
		fmt.Fprintf(out, "warning: %q\n", w)
	}
	return nil
}
