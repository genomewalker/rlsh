package housekeeping

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A run in a linked checkout proves use, never creation or ownership.
type Use struct {
	Owner
	At   time.Time `json:"at"`
	Path string    `json:"path"`
}

func usagePath(base, path string) string {
	return filepath.Join(base, fmt.Sprintf("use-%x.json", sha256.Sum256([]byte(path))))
}

func noteUse(base string, s *Scratch) {
	dir := filepath.Clean(s.CWD)
	if !filepath.IsAbs(dir) {
		return
	}
	for ; dir != "/"; dir = filepath.Dir(dir) {
		git := filepath.Join(dir, ".git")
		st, err := os.Lstat(git)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || !st.Mode().IsRegular() || !strings.HasPrefix(string(metadata(git)), "gitdir: ") {
			return
		}
		if real, e := filepath.EvalSymlinks(dir); e == nil {
			dir = real
		}
		f, err := os.CreateTemp(base, ".use-")
		if err != nil {
			return
		}
		defer os.Remove(f.Name())
		err = json.NewEncoder(f).Encode(Use{s.Owner, s.Started, dir})
		if f.Close() == nil && err == nil {
			_ = os.Rename(f.Name(), usagePath(base, dir))
		}
		return
	}
}
