package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrintAgainstZsh(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("requires zsh as an oracle")
	}
	cases := [][]string{
		{"print", "-x4", "\t\t", "a\tb", "\tc\r\td\n\te"},
		{"print", "-X", "5", "é\t", "中\t", "e\u0301\t", "a\b\t"},
		{"print", "-X3", "-x0", "a\\tb\\c", "extra"},
		{"print", "-lX4", "a", "\\t", "a\\0\\t"},
		{"print", "-NX4", "aa", "\\tb", "c\\t"},
		{"print"}, {"echo"}, {"print", "-l", "", "two words", ""},
		{"print", "-rln", "--", "-n", `one\ntwo`, "%s", "$(touch injected)"},
		{"print", "-", "-l", `\E\t`}, {"print", "-R", "-nn", "-l", `\n`},
		{"print", "-Rn", "--", "-n", "x"},
		{"print", "-N", `a\0b`, "c"}, {"print", "-nNl", "a", "b"},
		{"print", `\a\b\e\E\f\n\r\t\v\\\z\x4f\101\0`},
		{"print", `\C-A\M-z\M-\C-b`}, {"print", "-b", `^A\c`},
		{"print", "-l", "first", `two\cdiscard`, "three"},
		{"echo", "-E", `\x41\0123\033\z`},
		{"echo", "-e", "-En", `\x41\0123\033\z`},
		{"echo", "-eZ", `\101\E\U0001f600`},
		{"echo", "-", "-n", `a\cb`, "c"},
		{"echo", "--", "-n"}, {"echo", "-n", "--", "a"},
	}
	home := t.TempDir()
	for _, argv := range cases {
		t.Run(strings.Join(argv, " "), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			// Fixed script. Each test word crosses the oracle boundary as argv.
			cmd := exec.CommandContext(ctx, zsh, "-f", "-c", `"$@"`, "zsh")
			cmd.Args = append(cmd.Args, argv...)
			cmd.Env = append(os.Environ(), "HOME="+home, "ZDOTDIR="+home, "LC_ALL=en_US.UTF-8")
			cmd.Dir = home
			want, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			echo := argv[0] == "echo"
			var opt printOptions
			var args []string
			if echo {
				opt, args = parseEcho(argv[1:], false)
			} else {
				opt, args, err = parsePrint(argv[1:])
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := printText(args, opt, echo)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("got %q, want %q", got, want)
			}
		})
	}
}

func TestPrintTabLimit(t *testing.T) {
	for _, width := range []string{"0", "-2", "bad", "2147483647", "9000000"} {
		if got, err := printText([]string{"\t", "\t"}, printOptions{tabWidth: &width}, false); err == nil || got != "" {
			t.Fatalf("width %s returned %d bytes, error %v", width, len(got), err)
		}
	}
}

func TestPrintNativeAgainstZsh(t *testing.T) {
	binary := os.Getenv("RLSH_PRINT_TEST_BINARY")
	if binary == "" {
		t.Skip("set RLSH_PRINT_TEST_BINARY to a staged executable")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("requires zsh as an oracle")
	}
	for _, script := range []string{
		`print -X4 'a\tb' '\tc' | /bin/cat`,
		`print -x4 -v x 'a\tb' '\tc'; print -r -- "$x"`,
		`print -Xbad data 2>diagnostic; echo "$?"; test -s diagnostic`,
		`print -rl -- '$(touch injected)' '%s' '\\' | /bin/cat`,
		`print -u2 -- error; print -u 2 'two\nlines' 2>&1 | /bin/cat`,
		`print -N a '\0b' >out; echo -E '%s\t' >>out; /bin/cat out`,
		`print -nu1 a >&2; print -u0 b 0>out; /bin/cat out`,
		`PATH=/missing print -rn -- 'builtin' >out; /bin/cat out`,
		`print -Q invalid 2>diagnostic; echo "$?"; test -s diagnostic`,
		`print -u9 nope 2>diagnostic; echo "$?"; test -s diagnostic`,
		`set -o pipefail; print -Q invalid 2>diagnostic | /bin/cat`,
		`print -u2 -R -n -- data; echo -Ee 'a\nZ' | /bin/cat`,
	} {
		t.Run(script, func(t *testing.T) {
			run := func(exe string, flags ...string) ([]byte, []byte, int) {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, exe, append(flags, "-c", script)...)
				cmd.Dir = t.TempDir()
				cmd.Env = append(os.Environ(), "HOME="+cmd.Dir, "ZDOTDIR="+cmd.Dir, "LC_ALL=C")
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				stdout, err := cmd.Output()
				if ctx.Err() != nil || cmd.ProcessState == nil {
					t.Fatalf("%s: %v", exe, err)
				}
				if _, err := os.Stat(filepath.Join(cmd.Dir, "injected")); !os.IsNotExist(err) {
					t.Fatal("print argument was evaluated as a command")
				}
				return stdout, stderr.Bytes(), cmd.ProcessState.ExitCode()
			}
			wantOut, wantErr, wantCode := run(zsh, "-f")
			gotOut, gotErr, gotCode := run(binary)
			if !bytes.Equal(gotOut, wantOut) || !bytes.Equal(gotErr, wantErr) || gotCode != wantCode {
				t.Fatalf("native stdout %q stderr %q status %d, Zsh stdout %q stderr %q status %d",
					gotOut, gotErr, gotCode, wantOut, wantErr, wantCode)
			}
		})
	}
}
