package housekeeping

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProtectedInventory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	tree := filepath.Join(home, "dev", "linked")
	admin := filepath.Join(home, "dev", "repo", ".git", "worktrees", "linked")
	for _, dir := range []string{tree, admin} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(admin, "gitdir"), tree+"/.git\n")
	write(filepath.Join(admin, "locked"), "live")
	write(filepath.Join(tree, ".git"), "gitdir: "+admin)
	write(filepath.Join(tree, "dirty"), "untracked")
	s, err := Start(Owner{Source: "test", Goal: "goal", CWD: tree})
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(s.Path, "result"), "keep")
	s.Finish()
	r := Scan(home, t.TempDir())
	if len(r.Items) != 2 || r.Items[0].Owner == nil || r.Items[0].Owner.Goal != "goal" {
		t.Fatal(r)
	}
	i := r.Items[1]
	if i.Owner != nil || i.LastUse == nil || i.LastUse.Goal != "goal" || !strings.Contains(strings.Join(i.Blockers, ","), "locked") {
		t.Fatal(i)
	}
	for _, path := range []string{filepath.Join(tree, "dirty"), filepath.Join(s.Path, "result")} {
		if _, e := os.Stat(path); e != nil {
			t.Fatal(e)
		}
	}
	alias := filepath.Join(home, "alias")
	if err := os.Symlink(filepath.Dir(tree), alias); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(admin, "gitdir"), filepath.Join(alias, "linked", ".git")+"\n")
	if err := os.Rename(tree, tree+"-moved"); err != nil {
		t.Fatal(err)
	}
	missing := Scan(home, t.TempDir())
	if len(missing.Items) != 2 || missing.Items[1].LastUse == nil || missing.Items[1].LastUse.Goal != "goal" {
		t.Fatal(missing)
	}
	write(s.Path+".json", "{}")
	if Scan(home, t.TempDir()).Items[0].Owner != nil {
		t.Fatal("guessed owner")
	}
}
func TestRejectSharedOrReplacedScratch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s, err := Start(Owner{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(s.Path, s.Path+"-old"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(s.Path, 0700); err != nil {
		t.Fatal(err)
	}
	s.Finish()
	if _, err = os.Stat(s.Path); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(root(home), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = Start(Owner{}); err == nil {
		t.Fatal("shared scratch root accepted")
	}
}

func TestBridgeNotInventory(t *testing.T) {
	for path, want := range map[string]bool{
		"/run/user/501/relay-bridge":                true,
		"/run/user/1000/relay-bridge/bridge-x.sock": true,
		"/run/user/501/relay-bridge-tools":          false,
		"/home/me/relay-bridge":                     false,
	} {
		if bridgePath.MatchString(path) != want {
			t.Fatal(path)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bridge := filepath.Join(root, "relay-bridge")
	alias := filepath.Join(root, "alias")
	repo := filepath.Join(root, "repo")
	if err := os.Mkdir(bridge, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bridge, alias); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(bridge, "bridge-test.sock")
	if err := os.WriteFile(sock, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"direct": bridge, "alias": alias, "child": filepath.Join(alias, "missing"), "file": sock, "normal": repo} {
		admin := filepath.Join(repo, ".git", "worktrees", name)
		if err := os.MkdirAll(admin, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(filepath.Join(path, ".git")+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var r Report
	r.repo(root, repo, map[string]bool{}, func(path string) bool { return path == bridge || strings.HasPrefix(path, bridge+"/") })
	if len(r.Items) != 1 || r.Items[0].Path != repo || len(r.Warnings) != 4 {
		t.Fatal(r)
	}
	if b, e := os.ReadFile(sock); e != nil || string(b) != "preserve" {
		t.Fatal(e)
	}
}

func TestSubstitutionLifetime(t *testing.T) {
	home := t.TempDir()
	t.Chdir(home)
	s, err := StartAt(home, Owner{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Finish()
	create := func() string {
		f, _, err := s.SubstitutionFile("./tmp*")
		if err != nil {
			t.Fatal(err)
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&077 != 0 || !strings.HasPrefix(f.Name(), "./tmp*") {
			t.Fatalf("file %q: %v %v", f.Name(), st, err)
		}
		return filepath.Join(home, f.Name())
	}
	owned, replaced, linked := create(), create(), create()
	if !s.HasSubstitutions() {
		t.Fatal("untracked temporary files")
	}
	if err := os.Remove(replaced); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replaced, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(linked, linked+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linked+".moved", linked); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	s.Finish()
	if _, err := os.Stat(owned); !os.IsNotExist(err) || s.HasSubstitutions() {
		t.Fatalf("cleanup: %v", err)
	}
	if raw, err := os.ReadFile(replaced); err != nil || string(raw) != "keep" {
		t.Fatalf("replacement: %q %v", raw, err)
	}
	if target, err := os.Readlink(linked); err != nil || target != linked+".moved" {
		t.Fatalf("symlink: %q %v", target, err)
	}
}
