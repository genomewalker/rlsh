package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// Native startup is opt-in for scripts. Only the user's own private file is read.
func (m *machine) profile() error {
	if os.Getenv("RLSH_NO_PROFILE") != "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := filepath.Join(home, ".config", "rlsh", "init.rlsh")
	f, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !f.Mode().IsRegular() || f.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || f.Mode().Perm()&0022 != 0 {
		return errors.New("unsafe init.rlsh permissions")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Only preserve a launcher directory already first at process entry.
	// RELAY_SHIMS on its own must never add a directory to PATH.
	shims := os.Getenv("RELAY_SHIMS")
	first, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	if err := m.program(string(b), true); err != nil {
		return fmt.Errorf("init.rlsh %w", err)
	}
	if shims != first || !filepath.IsAbs(shims) || os.Getenv("RELAY_SHIMS") != shims {
		return nil
	}
	dirs := strings.Split(os.Getenv("PATH"), ":")
	if dirs[0] != shims {
		for i, dir := range dirs {
			if dir == shims {
				copy(dirs[1:i+1], dirs[:i])
				dirs[0] = shims
				return m.setVar("PATH", strings.Join(dirs, ":"))
			}
		}
	}
	return nil
}

// Run only the trusted manager's hook in an isolated shell. Pass all user
// arguments as positional data. Read NUL-delimited snapshots, never shell text.
const activateScript = `
exec 3>&1 1>&2
snapshot() {
 local k
 while IFS= read -r k; do
   case "$k" in _|SHLVL|PWD|OLDPWD|BASH*|SHELLOPTS|RANDOM|SECONDS|LINENO|k) continue;; esac
   printf '%s=%s\0' "$k" "${!k}" >&3
 done < <(compgen -e)
 printf '\0' >&3
}
snapshot
hook=$("$MAMBA_EXE" shell hook --shell bash --root-prefix "$MAMBA_ROOT_PREFIX") || exit 1
[[ -n $hook ]] && eval "$hook" && declare -F micromamba >/dev/null || exit 1
micromamba "$@" || exit 1
snapshot
`

func (m *machine) activate(a []string) error {
	exe := os.Getenv("MAMBA_EXE")
	if !filepath.IsAbs(exe) || !filepath.IsAbs(os.Getenv("MAMBA_ROOT_PREFIX")) {
		return errors.New("set absolute MAMBA_EXE and MAMBA_ROOT_PREFIX")
	}
	cmd := exec.Command("/bin/bash", append([]string{"--noprofile", "--norc", "-c", activateScript, "rlsh"}, a...)...)
	cmd.Stderr = os.Stderr
	cmd.Env = []string{}
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		if k != "BASH_ENV" && k != "ENV" && k != "SHELLOPTS" && k != "BASHOPTS" && !strings.HasPrefix(k, "BASH_FUNC_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	b, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("micromamba failed, environment unchanged: %w", err)
	}
	var snaps [2]map[string]string
	for i := range snaps {
		env := map[string]string{}
		for {
			keyval, rest, ok := bytes.Cut(b, []byte{0})
			if !ok {
				return errors.New("incomplete environment")
			}
			b = rest
			if len(keyval) == 0 {
				break
			}
			k, v, ok := strings.Cut(string(keyval), "=")
			if !ok || !namePattern.MatchString(k) {
				return errors.New("invalid environment")
			}
			env[k] = v
		}
		snaps[i] = env
	}
	if len(b) > 0 {
		return errors.New("unexpected activation output")
	}
	old, next := snaps[0], snaps[1]
	for k, v := range next {
		if prev, ok := old[k]; !ok || prev != v {
			if m.types[k] != "" && m.types[k] != "str" {
				return fmt.Errorf("cannot overwrite typed variable %s", k)
			}
		}
	}
	for k := range old {
		if _, ok := next[k]; !ok {
			if m.types[k] != "" {
				return fmt.Errorf("cannot unset typed variable %s", k)
			}
		}
	}
	for k := range old {
		if _, ok := next[k]; !ok {
			os.Unsetenv(k)
		}
	}
	for k, v := range next {
		if prev, ok := old[k]; !ok || prev != v {
			os.Setenv(k, v)
		}
	}
	return nil
}
