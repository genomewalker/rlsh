package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSourcing(t *testing.T) {
	t.Setenv("recur", "")
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("PATH", "choice:"+filepath.Join(dir, "bin")) // First entry is not a directory.
	t.Setenv("SRC_VALUE", "original")
	t.Setenv("SRC_LOCAL", "outside")
	if err := os.Mkdir("bin", 0700); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"choice":     "print here",
		"bin/choice": "print path:$0",
		"bin/only":   "print only",
		"with space": `print "$0:$#:$1:$2"; shift
. ./inner "nested arg"
print "$?:$0:$1"
return 9; print bad
print unreachable`,
		"inner": `print "$0:$1"
eval 'return 6'
print bad`,
		"shared": "shift; false; return",
		"func": `local SRC_LOCAL=inside
helper() { return 4; }
helper
print "$?:$SRC_LOCAL"
return 5`,
		"recursive": ". ./recursive",
		"empty":     "# comment\n",
		"broken":    "if true; then\nprint bad",
	} {
		if err := os.WriteFile(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("SRC_FILE", filepath.Join(dir, "with space"))
	for _, tc := range []struct {
		name, src, want string
		status          int
	}{
		{"lookup", "source choice; . choice; source only; . shared", "here\npath:choice\nonly\n", 127},
		{"nested", `source -- "$SRC_FILE" 'first arg' second; print "$?:$0:$1"`, filepath.Join(dir, "with space") + ":2:first arg:second\n./inner:nested arg\n6:" + filepath.Join(dir, "with space") + ":second\n9:rlsh:one\n", 0},
		{"inherited", `. ./shared; print "$?:$1"`, "1:two\n", 0},
		{"function", `f() { source func; print "$?:$SRC_LOCAL:$1"; eval 'return 8'; print bad; }; f arg; print "$?:$SRC_LOCAL"`, "4:inside\n5:inside:arg\n8:outside\n", 0},
		{"eval", `false; eval 'print "$?"; SRC_VALUE="$1' 'two"'; print "$SRC_VALUE"`, "1\none two\n", 0},
		{"empty", "false; source empty; print $?; false; eval", "0\n", 0},
		{"directory", "false; source ./bin", "", 0},
		{"explicit bypasses PATH", "source ./only", "", 127},
		{"bare directory", "source bin", "", 127},
		{"missing", "source ./absent", "", 127},
		{"usage", "source", "", 1},
		{"syntax", `source broken temp; print "$?:$0:$1"; eval 'if true; then'`, "1:rlsh:one\n", 1},
		{"limit", "source recursive", "", 1},
		{"eval limit", `recur='eval "$recur"'; eval "$recur"`, "", 1},
		{"exit", "eval 'exit 13'; print bad", "", 13},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, status, err := runCaseProgram(t, tc.src, "one", "two")
			if err != nil || got != tc.want || status != tc.status {
				t.Fatalf("got %q status %d err %v, want %q status %d", got, status, err, tc.want, tc.status)
			}
		})
	}
}
