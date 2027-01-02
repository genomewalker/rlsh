// Package housekeeping manages private execution scratch without owning the
// user's checkout or results. Records here are hints, never deletion authority.
package housekeeping

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Owner struct {
	Source string `json:"source"`
	Job    string `json:"job,omitempty"`
	Pane   string `json:"pane,omitempty"`
	Goal   string `json:"goal,omitempty"`
	CWD    string `json:"cwd,omitempty"`
}

type Scratch struct {
	Owner
	Started       time.Time `json:"started"`
	Path          string    `json:"path"`
	info          os.FileInfo
	substitutions []func()
}

func root(home string) string { return filepath.Join(home, ".local", "state", "relay-scratch") }

func Start(owner Owner) (*Scratch, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return StartAt(home, owner)
}

// StartAt uses the launching shell's home even when a command reassigns HOME.
func StartAt(home string, owner Owner) (*Scratch, error) {
	if !filepath.IsAbs(home) {
		return nil, errors.New("absolute home required for scratch")
	}
	base := root(home)
	if err := os.MkdirAll(base, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(base)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("expected private relay-scratch directory")
	}
	path, err := os.MkdirTemp(base, "run-")
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	s := &Scratch{Owner: owner, Started: time.Now().UTC(), Path: path, info: info}
	f, err := os.OpenFile(path+".json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		_ = syscall.Rmdir(path)
		return nil, err
	}
	err = json.NewEncoder(f).Encode(s)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		s.Finish()
		return nil, err
	}
	noteUse(base, s)
	return s, nil
}

// Apply before explicit per-command overrides.
func (s *Scratch) Env(env []string) []string {
	out := make([]string, 0, len(env)+3)
	for _, v := range env {
		k, _, _ := strings.Cut(v, "=")
		if k != "TMPDIR" && k != "TEMP" && k != "TMP" {
			out = append(out, v)
		}
	}
	return append(out, "TMPDIR="+s.Path, "TMP="+s.Path, "TEMP="+s.Path)
}

// SubstitutionFile retains the original handle so that a replacement
// cannot reuse its inode before the owning job finishes.
func (s *Scratch) SubstitutionFile(prefix string) (*os.File, func(), error) {
	// TMPPREFIX may be relative and the command can change directory.
	// Keep the original spelling for argv and an absolute cleanup path.
	for range 100 {
		name := prefix + rand.Text()[:6]
		path := name
		if !filepath.IsAbs(name) {
			cwd, err := os.Getwd()
			if err != nil {
				return nil, nil, err
			}
			path = cwd + "/" + name
		}
		f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		// A builtin may finish before the job. Keep the job's fallback
		// for failed launches, signals and external programs.
		finish := sync.OnceFunc(func() {
			defer f.Close()
			st, err := os.Lstat(s.Path)
			if err != nil || !os.SameFile(st, s.info) {
				return
			}
			original, e := f.Stat()
			current, err := os.Lstat(path)
			if e == nil && err == nil && os.SameFile(original, current) {
				_ = syscall.Unlink(path)
			}
		})
		s.substitutions = append(s.substitutions, finish)
		return f, finish, nil
	}
	return nil, nil, os.ErrExist
}
func (s *Scratch) HasSubstitutions() bool { return len(s.substitutions) > 0 }

// Finish unlinks only owned substitution files before trying rmdir.
// Never walk, truncate or remove a replacement or other output, even
// after a failed command. An interrupted or uncertain run remains visible.
func (s *Scratch) Finish() {
	if s == nil {
		return
	}
	st, err := os.Lstat(s.Path)
	sameDir := err == nil && os.SameFile(st, s.info)
	for _, finish := range s.substitutions {
		finish()
	}
	s.substitutions = nil
	if !sameDir {
		return
	}
	if syscall.Rmdir(s.Path) == nil {
		_ = syscall.Unlink(s.Path + ".json")
	}
}

// Ticket lets the interactive shell close only its own empty directory
// across helper processes. Identity is checked again by Finish.
func (s *Scratch) Ticket() string {
	st := s.info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("%d-%d-%s", st.Dev, st.Ino, filepath.Base(s.Path))
}

func CloseInteractive(ticket string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	parts := strings.SplitN(ticket, "-", 3)
	if len(parts) != 3 || !strings.HasPrefix(parts[2], "run-") || filepath.Base(parts[2]) != parts[2] || !filepath.IsAbs(home) {
		return errors.New("invalid scratch ticket")
	}
	base := root(home)
	st, err := os.Lstat(base)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("invalid scratch directory")
	}
	path := filepath.Join(base, parts[2])
	var s Scratch
	if json.Unmarshal(metadata(path+".json"), &s) != nil || s.Path != path || s.Source != "rlsh-zsh" {
		return errors.New("unknown scratch")
	}
	s.info, err = os.Lstat(path)
	if err != nil || !s.info.IsDir() || s.Ticket() != ticket {
		return errors.New("scratch identity changed")
	}
	s.Finish()
	return nil
}
