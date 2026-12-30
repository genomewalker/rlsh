package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

func TestNativeScalarFieldsAgainstZsh(t *testing.T) {
	const zsh = "/bin/zsh"
	if _, err := os.Stat(zsh); os.IsNotExist(err) {
		t.Skip("/bin/zsh is unavailable")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PWD", dir)
	t.Setenv("LC_ALL", "C")
	t.Setenv("IFS", " \t\n")
	t.Setenv("RLSH_TEST_SCALAR", "one two")
	t.Setenv("RLSH_TEST_PATTERN", "*.txt")
	t.Setenv("RLSH_TEST_PREFIX", "alpha")
	t.Setenv("RLSH_TEST_EMPTY", "")
	t.Setenv("RLSH_TEST_MISSING", "")
	if err := os.Unsetenv("RLSH_TEST_MISSING"); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"alpha.txt", "beta.txt"} {
		if err := os.WriteFile(filepath.Join(dir, file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name, words string
		args        []string
		nounset     bool
	}{
		{name: "plain and composed", words: `$RLSH_TEST_SCALAR before${RLSH_TEST_SCALAR}after "$RLSH_TEST_SCALAR"`},
		{name: "empty and unset", words: `$RLSH_TEST_EMPTY "$RLSH_TEST_EMPTY" $RLSH_TEST_MISSING "$RLSH_TEST_MISSING"`},
		{name: "default value and literal braces", words: `${RLSH_TEST_MISSING:-"a b"} alpha{1,2}`},
		{name: "nounset", words: `$RLSH_TEST_MISSING`, nounset: true},
		{name: "literal glob with scalar values", words: `$RLSH_TEST_PATTERN *.txt $RLSH_TEST_PREFIX*.txt`},
		{name: "substitution splitting", words: `pre$(print '  a b  ')tail "$(print '  a b  ')" $(print '*.txt a')`},
		{name: "positionals", words: `$1 $@ "$@" pre${@}post "pre${@}post" $* "$*"`, args: []string{"one two", "", "*.txt"}},
		{name: "zero positionals", words: `$@ "$@" "$@$@" "$*" "" pre${@}post`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := `/usr/bin/printf '%s\0' marker ` + tc.words
			oracle := src
			if tc.nounset {
				oracle = "set -u; " + oracle
			}
			z := exec.Command(zsh, append([]string{"-f", "-c", oracle, "rlsh"}, tc.args...)...)
			z.Dir = dir
			want, oracleErr := z.Output()
			if (oracleErr != nil) != tc.nounset {
				t.Fatalf("unexpected zsh error %v", oracleErr)
			}

			file, err := syntax.NewParser().Parse(strings.NewReader(src), "")
			if err != nil {
				t.Fatal(err)
			}
			cfg := &expand.Config{
				Env:      wordEnv{args: tc.args},
				ReadDir2: os.ReadDir,
				NoUnset:  tc.nounset,
				CmdSubst: func(w io.Writer, sub *syntax.CmdSubst) error {
					// The fixtures use one print of a literal. Provide its output
					// directly to exercise the native field expansion independently.
					arg := sub.Stmts[0].Cmd.(*syntax.CallExpr).Args[1]
					_, err := io.WriteString(w, arg.Parts[0].(*syntax.SglQuoted).Value+"\n")
					return err
				},
			}
			fields, err := nativeFields(cfg, file.Stmts[0].Cmd.(*syntax.CallExpr).Args[2:]...)
			if (err != nil) != (oracleErr != nil) {
				t.Fatalf("rlsh expansion error %v, zsh error %v", err, oracleErr)
			}
			var got bytes.Buffer
			for _, field := range fields {
				got.WriteString(field)
				got.WriteByte(0)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Fatalf("rlsh fields %q, zsh fields %q", got.Bytes(), want)
			}
		})
	}
}
