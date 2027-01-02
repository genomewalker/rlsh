package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A pipeline started by the stdin helper re-execs the test executable.
// Dispatch its print stages exactly as the installed shell does.
func TestMain(t *testing.M) {
	if os.Getenv("RLSH_HEREDOC_CHILD") == "1" && len(os.Args) >= 4 && os.Args[1] == "native" && isPrintStage(os.Args[2:]) {
		main()
		os.Exit(0)
	}
	os.Exit(t.Run())
}

// Run the native stdin reader in a subprocess so a blocked redirect is
// bounded and malformed input cannot consume the test runner's stdin.
func TestHeredoc(t *testing.T) {
	if os.Getenv("RLSH_HEREDOC_CHILD") == "1" {
		if err := native(os.Getenv("HOME"), nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	large := strings.Repeat(strings.Repeat("x", 127)+"\n", 16384)
	for _, tc := range []struct {
		name, program, want string
		fail                bool
	}{
		{"external writes stay local", "unset x; i=1; cat <<A\n${x:=one} $x $((i++)) $i\nA\nprint -r -- $i:$x\n", "one one 1 2\n1:\n", false},
		{"builtin writes persist", "unset x; i=1; read -r line <<A\n${x:=one} $x $((i++)) $i\nA\nprint -r -- $i:$x:$line\n", "2:one:one one 1 2\n", false},
		{"many continued tabs", "cat <<-AB\n" + strings.Repeat("x\\\n\tAB\n", 130) + "exit 42\nA\\\nB\nprint after\n", strings.Repeat("x\tAB\n", 130) + "exit 42\nafter\n", false},
		{"continued tab is data", "cat <<-A\nx\\\n\tA\nexit 42\nA\nprint after\n", "x\tA\nexit 42\nafter\n", false},
		{"continued masked tab", "cat <<-$V\n\\\n\t$V\nexit 42\n$V\nprint after\n", "\ttwo words\nexit 42\nafter\n", false},
		{"odd slash continuation", "cat <<-A\nx" + strings.Repeat("\\", 3) + "\n\t$V\nA\nprint after\n", "x\\\ttwo words\nafter\n", false},
		{"plain empty continuation", "cat <<A\n\\\nA\nprint after\n", "after\n", false},
		{"joined stop after prior doc", "cat <<A <<BC\nx\\\nA\nA\ny\\\nz\nB\\\nC\nprint after\n", "xA\nyz\nafter\n", false},
		{"joined stop", "cat <<END\n$V\nE\\\nN\\\nD\nprint after\n", "two words\nafter\n", false},
		{"indented joined stop", "cat <<-END\n\tbody\n\tEN\\\nD\nprint after\n", "body\nafter\n", false},
		{"mixed quote continuation", "cat <<E'N'D\n\\\nEND\nprint after\n", "\\\nafter\n", false},
		{"mask lookalike", "cat <<$V\nA\\\nA\n$V\nprint after\n", "AA\nafter\n", false},
		{"prior stop", "cat <<A <<$V\n$V\nA\nhello\n$V\nprint after\n", "two words\nhello\nafter\n", false},
		{"command stop", "cat <<$(print hi)\n$V\n$(print hi)\nprint after\n", "two words\nafter\n", false},
		{"mixed literal stop", "cat <<x'$V'y\n$V\nx$Vy\nprint after\n", "$V\nafter\n", false},
		{"marker collision", "cat <<$V\nAA\n$V.\n$V\nprint after\n", "AA\ntwo words.\nafter\n", false},
		{"dollar stop", "cat <<$V\n$V\nprint after\n", "after\n", false},
		{"continued text line", "cat <<$V\nbefore\\\n$V\n$V\nprint after\n", "beforetwo words\nafter\n", false},
		{"continued empty line", "cat <<$V\nbefore\n\\\n\\\n$V\nprint after\n", "before\nafter\n", false},
		{"quoted escape stop", "if true; then\ncat <<\"\\$V\"\n$V.\n$V\nfi\nprint after\n", "$V.\nafter\n", false},
		{"decoded stop", "cat <<$'\\x41'\n$V\nA\nprint after\n", "$V\nafter\n", false},
		{"mixed stop after prior document", "cat <<A <<x'$V'y\nA\n$V\nx$Vy\nprint after\n", "$V\nafter\n", false},
		{"python", "python3 - <<'PY' | cat\nprint('$V $(print bad)')\nPY\nprint after\n", "$V $(print bad)\nafter\n", false},
		{"quoted", "cat <<\"END\"\n\\$V \\\\ $V \" *\nEND\n", "\\$V \\\\ $V \" *\n", false},
		{"escaped", "cat <<\\END\n$V\nEND\n", "$V\n", false},
		{"mixed", "cat <<'E'ND\n$V $(print bad)\nEND\n", "$V $(print bad)\n", false},
		{"expand", "cat 0<<END\n$V  $((2+3)) \\$V \" * ~\nEND\n", "two words  5 $V \" * ~\n", false},
		{"tabs", "cat <<-END\n\t\n\t$V\tend\n \tkeep\n\tEND\n", "\ntwo words\tend\n \tkeep\n", false},
		{"literal tabs", "cat <<-'END'\n\t\t$V\n\tEND\n", "$V\n", false},
		{"empty", "cat <<END\nEND\nprint after\n", "after\n", false},
		{"multiple inputs", "cat <<A <<B\nfirst\nA\nsecond\nB\n", "first\nsecond\n", false},
		{"last wins without multios", "unsetopt multios\ncat <<A <<B\nfirst\nA\nsecond\nB\n", "second\n", false},
		{"pipeline stdin", "printf ignored | cat <<A\nbody\nA\n", "ignoredbody\n", false},
		{"pipeline stdin without multios", "unsetopt multios\nprintf ignored | cat <<A\nbody\nA\n", "body\n", false},
		{"large", "cat <<'END' | cat\n" + large + "END\n", large, false},
		{"unread", "true <<END\n" + large + "END\nprint done\n", "done\n", false},
		{"missing", "cat <<\nprint bad\n", "", true},
		// At clean EOF the final line is document data, never a command.
		{"EOF", "cat <<END\nprint $V\n", "print two words\n", false},
		{"quoted EOF", "cat <<'END'\nprint $V\n", "print $V\n", false},
		{"unfinished group", "if true; then cat <<END\nprint bad\n", "", true},
		{"stderr input", "cat 2<<END\nbody\nEND\n", "", false},
		{"numbered input", "cat 9<<END <&9\nbody\nEND\n", "body\n", false},
		{"unopened input", "cat 9<<END <&8\nbody\nEND\n", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "python" {
				if _, err := exec.LookPath("python3"); err != nil {
					t.Skip("requires python3")
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHeredoc$")
			cmd.Env = append(os.Environ(), "HOME="+t.TempDir(), "V=two words", "RLSH_HEREDOC_CHILD=1")
			cmd.Stdin = strings.NewReader(tc.program)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			got, err := cmd.Output()
			if ctx.Err() != nil || (err != nil) != tc.fail || (stderr.Len() > 0) != tc.fail || string(got) != tc.want {
				t.Fatalf("exit %v, context %v, stderr %q, stdout %d bytes %.100q, want %d bytes %.100q", err, ctx.Err(), stderr.String(), len(got), got, len(tc.want), tc.want)
			}
		})
	}
}
