"""Exercise the actual executable, including its operating system shebang path."""
from pathlib import Path
import os
import select
import shutil
import subprocess as sp
import sys
import tempfile

exe = str(Path(sys.argv[1]).absolute())
with tempfile.TemporaryDirectory() as d:
    env = dict(os.environ, HOME=d, PWD=d, RLSH_NO_PROFILE="1")
    for argv in (["--version"], ["native", "--version"], ["--version", "ignored"]):
        got = sp.run([exe, *argv], cwd=d, env=env, input=b"touch marker",
                     capture_output=True, timeout=5)
        assert got.returncode == 0 and not got.stderr, got
        assert got.stdout.startswith(b"rlsh ") and got.stdout.count(b"\n") == 1, got
        version = got.stdout
    assert not list(Path(d).iterdir())
    # Unsupported restrictions must not fall through to later writes.
    for command in ("setopt -n", "setopt -en", "setopt no_exec", "unsetopt exec",
                    "setopt -r", "setopt privileged", "setopt -m restricted",
                    "unsetopt -m 'ex*c'", "true | setopt -n", "setopt -n >out"):
        got = sp.run([exe, "-fc", command + "; print unsafe >marker"], cwd=d,
                     env=env, capture_output=True, timeout=10)
        assert got.returncode != 0 and not Path(d, "marker").exists(), (command, got)
    # Give the native shell an inherited descriptor. A builtin borrows it,
    # and closing it in the shell must also remove it from later children.
    code = "print -u4 first; print -u4 second; sh -c 'echo third >&4'; exec 4>&-; print -u4 closed; print $?"
    got = sp.run(["/bin/sh", "-c", 'exec "$1" -fc "$2" 4>&1', "test", exe, code],
                 cwd=d, env=env, capture_output=True, timeout=10)
    assert got.returncode == 0 and got.stdout == b"first\nsecond\nthird\n1\n", got
    assert b"bad file number: 4" in got.stderr, got
    script = Path(d, "with space")
    body = 'printf "<%s>\\n" "$#" "$@"\n'
    script.write_text("#!" + exe + "\n" + body)
    script.chmod(0o700)
    args = ["-n", "two words", "", "$(touch marker)"]

    def run(argv, data=""):
        return sp.run(argv, input=data, text=True, capture_output=True, timeout=5,
                      cwd=d, env=env)

    for flags in (["-f"], ["-c"], ["-fc"], ["-lc"], ["-o", "pipefail"]):
        got = run([exe, *flags, "--version", "touch marker"])
        assert got.returncode == 0 and got.stdout == version.decode() and not got.stderr, got
    assert run([exe, "--zsh", "--version"]).stdout.startswith("zsh ")
    for flags in (["-o", "--version"], ["--restricted"], ["--no-exec"], ["--bad-option"]):
        got = run([exe, *flags, "-c", "touch marker"])
        assert got.returncode != 0 and not got.stdout, got
    for program in ("-e", "+e", "--", "--pipe-fail"):
        run([exe, "-c", program, "touch marker"])
    assert not Path(d, "marker").exists()
    for src in (
        "x=g; g(){ print $x; x=new; }; f(){ private x=p; g; print $x; }; f; print $x",
        "unset x; g(){ print ${x-missing}; x=new; }; f(){ private x=p; g; }; f; print bad",
        "f(){ private x=p; private x=q; print $? $x; typeset -p x; }; f",
        "x=g; g(){ unset x; }; f(){ private x=secret; g; print ${x-na}; }; f; print ${x-na}",
        "g(){ x=4; }; f(){ private x=p; g; }; w(){ local -a x=(a b); f; }; w",
        "unset x; g(){ /usr/bin/printenv x; print ${x-na}; }; f(){ private -x x=p; g; }; f",
        "export x=g; g(){ /usr/bin/printenv x; print $x; }; f(){ private x=p; g; }; f",
        "x=(a b); g(){ print $x; }; f(){ private x=secret; (g); }; f",
        "f(){ private -i x=3; print ${(t)x} $x; }; f",
        "f(){ private -i x='(a b)'; print bad; }; f; print bad",
        "f(){ a=3; private -i x='(a+=2, a*3)'; print $a $x; }; f",
        "f(){ integer x='1/0 2'; print bad; }; f; print bad",
        "f(){ local -F x='1.3 4'; print bad; }; f; print bad",
        "f(){ typeset -i x='(1+2'; print bad; }; f; print bad",
        "f(){ float x='1+2)'; print bad; }; f; print bad",
        "f(){ integer x='(1/0'; print bad; }; f; print bad",
        "f(){ integer x='1 ? 2 : (1/0'; print bad; }; f; print bad",
        "f(){ integer x='(a+ ) + 4'; print bad; }; f; print bad",
        "f(){ integer x='(a ? (1 : b)'; print bad; }; f; print bad",
        "g(){ print ${x-missing}; }; f(){ private x=p; (print $x; g); print $(g); }; unset x; f; x=g; f",
        "f(){ private x=$1; if [[ $1 == a ]]; then f b; fi; print $x; }; f a",
        "f(){ private qqP=priv; local -L4 qqL=ok; private -H qqSecret=secret; private | grep '^local .*qq'; private -h | grep '^qq'; }; f",
        "f(){ private -a x=hello; print bad; }; f; print bad",
        "f(){ private -A x='(a b)'; print bad; }; f; print bad",
        "f(){ private -a x=(a b); print bad; }; f; print bad",
        "f(){ private -a x=(1 2); print bad; }; f; print bad",
        "f(){ private -a qqArray; qqArray=(x y); private qqP=priv; local qqL=ok; private | grep -E '^(array )?local qq'; private -a | grep '^qq'; }; f",
        "f(){ private -i qqI=4; local -i qqJ=2; private -i | grep '^qq'; private -ip | grep ' qq'; }; f",
        "f(){ private -A x; x[key]=s; print ${(t)x} $x[key]; }; f",
    ):
        got = run([exe, "-fc", src])
        ref = run([shutil.which("zsh") or "zsh", "-fc", src])
        assert (got.returncode, got.stdout, got.stderr) == (ref.returncode, ref.stdout, ref.stderr), (src, got, ref)

    # Expanded data must not acquire the write privileges of literal arithmetic.
    for src in ("v='a=9'; private -i x=$v", "v=(x=a=9); private -i $v"):
        got = run([exe, "-fc", "f(){ a=7; " + src + "; print $a; }; f"])
        assert got.returncode == 1 and not got.stdout and "invalid integer expression" in got.stderr, got

    checks = [
        (["-Ifc", "set +I\nprint {a,b} $options[braceexpand]; a=({1..2}); print -l $a"], ""),
        (["-Ifs"], "set +I; print {a,b}\nprint {a,b}\n"),
        (["-Ifc", "set +I; (print {a,b}); { print {a,b}; } | cat; print $(print {a,b}); eval 'print {a,b}'"], ""),
        (["-fs"], "set -I\nf(){ print {a,b}; }\nset +I\nf; (f); print {a,b}\n"),
        (["-fc", "set -I; eval 'set +I; print {a,b}'; print {a,b}"], ""),
        (["-2fc", "print $- $options[badpattern]; print [; set +2; print $- $options[badpattern]"], ""),
        (["--no-brace-expand", "-fc", "print {a,b} $options[braceexpand]; setopt braceexpand; print {a,b}"], ""),
        (["-fc", "unsetopt trackall; print $options[hashall]; setopt hashall; print $options[trackall]"], ""),
        (["-fc", "setopt physical dotglob; print $options[chaselinks] $options[dotglob] $-"], ""),
        (["-fc", "unsetopt -m 'braceexp*'; setopt -m 'phys*'; print $options[braceexpand] $options[physical]"], ""),
        (["--bsd-echo", "-fc", r"echo 'a\tb'; echo -nE -e 'x\cy'; print '\t'"], ""),
        (["-fc", r"setopt BSD_ECHO; echo 'a\tb' | cat; echo -eE 'c\td' | cat"], ""),
        (["-fc", r"setopt bsdecho; echo 'a\tb' >out; cat out; unsetopt bsdecho; echo 'a\tb'"], ""),
        (["-fc", r"setopt bsdecho; f() { emulate -L zsh; echo '\t'; }; f; echo '\t'"], ""),
        (["-fc", "print $options[bsdecho]; setopt bsdecho; [[ -o BSD_ECHO ]] && print $options[bsdecho]"], ""),
        (["--pipe-fail", "-ec", "false | true; echo bad"], ""),
        (["-oPIPE_FAIL", "-c", "false | true"], ""),
        (["-o", "pipefail", "+opipefail", "-c", "false | true"], ""),
        (["-e", "+e", "-c", "false; echo ok"], ""),
        (["--no-unset", "-c", "print $RLSH_MISSING_TEST_VAR"], ""),
        (["--no-rcs", "-c", body, "name", "--version"], ""),
        (["-s", "--", "--version"], body),
        (["./with space", "--version"], ""),
        (["-fuc", body, "name", *args], ""),
        (["-eu", "-o", "pipefail", "-c", "false | true; echo bad"], ""),
        (["-ec", "false; echo bad"], ""),
        (["-s", "--", *args], body),
        (["./with space", *args], ""),
        (["--", "with space", *args], ""),
        ([str(script), *args], ""),
    ]
    for argv, data in checks:
        got = run([exe, *argv], data)
        ref = run([shutil.which("zsh") or "zsh", "-f", *argv], data)
        assert (got.returncode, got.stdout) == (ref.returncode, ref.stdout), (got, ref)
    actual = run([str(script), *args])
    assert actual.returncode == 0 and actual.stdout == ref.stdout, actual
    for argv in (["-c"], ["-o"], ["-fxc", "touch marker"], ["-sc", "touch marker"]):
        assert run([exe, *argv]).returncode != 0, argv
    assert not Path(d, "marker").exists()
    # Literal lexer sentinels must not drop a command prefix. Force
    # collisions on later physical lines and verify the next command
    # is still available exactly once after the replay.
    for src, status, output in (
        ("\x80touch marker", 127, b""),
        ("\x81touch marker", 127, b""),
        ("if true; then\n\x81touch marker\nfi", 127, b""),
        ("print 'A\x80\n\x82\n\x81\n\x83'\nprint next", 0,
         "A\x80\n\x82\n\x81\n\x83\nnext\n".encode()),
        ("cat <<'EOF'\nEOF\x80\ntouch marker\nEOF\nprint done", 0,
         "EOF\x80\ntouch marker\ndone\n".encode()),
        ("cat <<'猫'\n\x80\n\x81\ntouch marker\n猫\nprint next", 0,
         "\x80\n\x81\ntouch marker\nnext\n".encode()),
        ("cat <<'猫' <<'ß'\nß\ntouch marker\n猫\nhello\nß\nprint next", 0,
         "ß\ntouch marker\nhello\nnext\n".encode()),
        ("cat <<'猫' \\\n猫\ntouch marker\n猫\nprint next", 0, b"next\n"),
        ("cat <<-'\x81'\n\t\x82\n\ttouch marker\n\t\x81\nprint next", 0,
         "\x82\ntouch marker\nnext\n".encode()),
        ("cat <<'猫'\n__rlsh_hdoc_0\ntouch marker\n猫\nprint next", 0,
         b"__rlsh_hdoc_0\ntouch marker\nnext\n"),
        ("\rtouch marker", 127, b""),
        ("print -r -- one\r\nprint -r -- 'two\r'", 0, b"one\r\ntwo\r\n"),
        ("cat <<EOF\nEOF\r\ntouch marker\nEOF\nprint done", 0, b"EOF\r\ntouch marker\ndone\n"),
        ("cat <<EOF\r\nEOF\ntouch marker\nEOF\r\nprint done", 0, b"EOF\ntouch marker\ndone\n"),
        ("cat <<'EOF'\nEOF\r\ntouch marker\nEOF\nprint done", 0, b"EOF\r\ntouch marker\ndone\n"),
        ("cat <<'猫'\n猫\r\ntouch marker\n猫\nprint done", 0, "猫\r\ntouch marker\ndone\n".encode()),
        ("cat <<-EOF\n\tEOF\r\n\t\x01\x02\x81\n\ttouch marker\n\tEOF", 0, b"EOF\r\n\x01\x02\xc2\x81\ntouch marker\n"),
        ("cat <<EOF\r\n\x01\nEOF\ntouch marker\nEOF\r", 0, b"\x01\nEOF\ntouch marker\n"),
        ("alias rlsh_test_alias='\x81touch marker'\nrlsh_test_alias", 127, b""),
        ("( \x81touch marker )", 127, b""),
        ("print $(\x81touch marker)", 0, b"\n"),
    ):
        Path(d, "controls").write_text(src + "\n")
        for args in ([], ["controls"], ["-c", ". ./controls"],
                     ["-c", 'eval "$1"', "test", src], ["-c", src]):
            got = sp.run([exe, "-f", *args], input=(src + "\n").encode(),
                         capture_output=True, timeout=5, cwd=d, env=env)
            assert not Path(d, "marker").exists(), (src, args, got)
            assert (got.returncode, got.stdout) == (status, output), (src, args, got)
    # Parse the entire eval string before running its prefix. A failed
    # eval returns status 1 to its caller, including through nested eval.
    for src, diagnostic in (
        ("touch marker\n(", b"(eval):2: parse error near `('\n"),
        ("touch marker\nif true; then", b"(eval):2: parse error near `then'\n"),
        ("touch marker\nprint 'oops", b"(eval):2: unmatched '\n"),
        ("cat <<'猫'\ntext\n猫\ntouch marker\n(", b"(eval):5: parse error near `('\n"),
    ):
        for command in ('eval "$1"', 'eval \'eval "$1"\'', 'f() { eval "$1"; }; f "$1"'):
            got = sp.run([exe, "-fc", "true\n" + command + "; print status:$?", "test", src],
                         capture_output=True, timeout=5, cwd=d, env=env)
            assert not Path(d, "marker").exists(), (src, command, got)
            assert (got.returncode, got.stdout, got.stderr) == (0, b"status:1\n", diagnostic), got
    # Clean EOF ends a document without adding a newline, including
    # when the scanner stripped a real newline from the last line.
    for src, output in (
        ("cat <<EOF\ntext", b"text"),
        ("cat <<EOF\ntext\n\n", b"text\n\n"),
        ("cat <<'猫'\n$(touch marker)\n", b"$(touch marker)\n"),
        ("cat <<A <<'ß'\nfirst\nA\nsecond", b"first\nsecond"),
        ("cat <<EOF\nhi\\\n", b"hi"),
        ("cat <<EOF\nhi\\", b"hi\\ "),
    ):
        Path(d, "document").write_bytes(src.encode())
        for args, data in ((["-fc", 'eval "$1"', "test", src], b""), (["-f"], src.encode()),
                           (["-f", "document"], b""), (["-fc", "source ./document"], b"")):
            got = sp.run([exe, *args], input=data, capture_output=True, timeout=5, cwd=d, env=env)
            assert not Path(d, "marker").exists(), (src, got)
            assert (got.returncode, got.stdout, got.stderr) == (0, output, b""), got
    # A failed read or an unfinished compound command must never run its prefix.
    for src in ("touch marker <<EOF\n" + "x" * (1 << 20),
                "if true; then touch marker <<EOF\ntext\n"):
        got = run([exe, "-f"], src)
        assert got.returncode != 0 and not Path(d, "marker").exists(), got
    for src in ("cat <<A\n$(touch marker", "for i (a b) cat <<A\n$(touch marker\nA"):
        got = run([exe, "-f"], src)
        assert not Path(d, "marker").exists(), got
        assert (got.returncode, got.stdout, got.stderr) == (1, "", "rlsh: parse error\n"), got
    # A single write supplies both the program and data for its first
    # command. The shell must resume only after the bytes that command took.
    for command, output in (("cat", "touch marker\nprint after\n"),
                            ("cat | cat", "touch marker\nprint after\n"),
                            ("cat >/dev/null", ""),
                            ('IFS= read -r line; print -r -- "$line"', "touch marker\nafter\n"),
                            ("/bin/sh -c 'read x; echo \"$x\"'", "touch marker\nafter\n")):
        got = run([exe, "-fs"], command + "\ntouch marker\nprint after\n")
        assert not Path(d, "marker").exists(), (command, got)
        assert (got.returncode, got.stdout, got.stderr) == (0, output, ""), (command, got)
    # Builtins own their unnumbered diagnostics on stdin. The shell
    # itself reports invalid assignment targets and stops execution.
    for command, message in (("cd no_dir_488", "cd: no such file or directory: no_dir_488"),
                             ("(cd no_dir_488)", "cd: no such file or directory: no_dir_488"),
                             ("print $(cd no_dir_488)", "cd: no such file or directory: no_dir_488"),
                             ("setopt nope488", "setopt: no such option: nope488"),
                             ("read -Q", "read: bad option: -Q")):
        got = run([exe, "-f"], "true\n" + command + "\n")
        assert got.stderr == message + "\n", (command, got)
    for args, prefix in ((["-f"], "rlsh:"), (["-fc"], "rlsh:2:")):
        src = "true\nread 'bad-name' </dev/null || touch marker\ntouch marker\n"
        got = run([exe, *args], src) if args == ["-f"] else run([exe, *args, src])
        assert not Path(d, "marker").exists(), got
        assert (got.returncode, got.stderr) == (1, prefix + " not an identifier: bad-name\n"), got
    # Failed lookups name the operand at script top level. Nested files
    # retain their own source, and pipeline stages inherit the caller line.
    Path(d, "inner-file").write_text(". ./missing\n")
    src = "true\nsource ./missing 2>&1 | cat\nsource ./inner-file\nprint status:$?\n"
    Path(d, "source-test").write_text(src)
    for args, data, prefix in ((["-f"], src, "source:"),
                               (["-fc", src], "", "rlsh:source:2:"),
                               (["-f", "source-test"], "", "./missing:source:2:")):
        got = run([exe, *args], data)
        detail = " no such file or directory: ./missing\n"
        assert (got.returncode, got.stdout, got.stderr) == (
            0, prefix + detail + "status:127\n", "./inner-file:.:1:" + detail), (args, got)
    # Invalid options identify the first bad flag and respect the caller's
    # diagnostic location and redirects, including in child print stages.
    for command, name, detail in (("print -nQ", "print", "bad option: -Q"),
                                  ("print -u", "print", "argument expected: -u"),
                                  ("typeset -iabc", "typeset", "bad option: -b"),
                                  ("export -Qx", "export", "bad option: -Q"),
                                  ("export -xQ", "export", "bad option: -x"),
                                  ("export +x", "export", "bad option: +x"),
                                  ("export -ax", "export", "bad option: -x"),
                                  ("float +Q", "float", "bad option: +Q")):
        src = "true\n" + command + " 2>&1\nprint status:$?\n"
        Path(d, "bad-option").write_text(src)
        for args, data, prefix in ((["-f"], src, name + ":"),
                                   (["-fc", src], "", "rlsh:" + name + ":2:"),
                                   (["-f", "bad-option"], "", "bad-option:" + name + ":2:")):
            got = run([exe, *args], data)
            assert (got.returncode, got.stdout, got.stderr) == (
                0, prefix + " " + detail + "\nstatus:1\n", ""), (command, args, got)
    # Element targets use the current parameter at each assignment.
    # Both the target and the record can be untrusted data.
    for src, output in (
            ("read 'a[1]' 'a[2]' <<< 'one two three'; print $#a $a[2]", "2 two three\n"),
            ("a=(a b c); read -A 'a[2]' <<< 'x y'; print $#a $a", "4 a x y c\n"),
            ("typeset -A a; k=key; read 'a[$k]' <<< 'hi'; print $a[key]", "hi\n"),
            ("a=abcd; read 'a[2,3]' <<< 'x'; print $a", "axd\n"),
            ("read -k2 -u0 'a[2]' <<< 'xyz'; print $a[2]", "xy\n"),
            ("print -z hello; getln 'a[1]'; print $a[1]", "hello\n"),
            ("read -e bad-name <<< hey", "hey\n"),
            ("read -r 'a[1]' <<< '$(touch marker) $HOME *'; print -r -- \"$a[1]\"",
             "$(touch marker) $HOME *\n")):
        got = run([exe, "-fc", src])
        assert not Path(d, "marker").exists(), (src, got)
        assert (got.returncode, got.stdout, got.stderr) == (0, output, ""), (src, got)
    for target in ("a[$(touch marker)]", "a[i=1]", "a[i++]", "a[1][2]", "a[0]"):
        got = run([exe, "-fc", 'read "$1" <<< hi; touch marker', "test", target])
        assert got.returncode == 1 and got.stderr and not Path(d, "marker").exists(), (target, got)
    got = run([exe, "-fc", "exec 8<&-; read -u8 x; print $?"])
    assert (got.returncode, got.stdout, got.stderr) == (0, "1\n", ""), got
    # Unnamed stdin suppresses diagnostic line numbers in child shells,
    # while -c and named scripts keep the real source line.
    for command in ("print $(rlsh_missing_486)", "(rlsh_missing_486)",
                    "print $(print $(rlsh_missing_486))"):
        src = "true\n" + command + "\n"
        Path(d, "child-script").write_text(src)
        for args, data, prefix in ((["-f"], src, "rlsh:"), (["-fc", src], "", "rlsh:2:"),
                                   (["-f", "child-script"], "", "child-script:2:")):
            got = run([exe, *args], data)
            assert got.stderr == prefix + " command not found: rlsh_missing_486\n", (args, got)
    # Resume after a closed document with an unfinished substitution.
    # Neither the command nor the substitution may run.
    for header, body, stop in (
        ("touch marker <<END", "$(touch marker", "END"),
        ("touch marker <<猫 # note", "$(touch marker", "猫"),
        ("cat <<123 | touch marker", "$((1+", "123"),
        ("cat <<END!; touch marker", "$(touch marker", "END!"),
        ("cat <<-END", "$((1+", "\tEND"),
        ("if ((0)) cat <<END", "$(touch marker", "END"),
        ("for i (a b) cat <<END", "`touch marker", "END"),
    ):
        src = f"{header}\n{body}\n{stop}\nprint next:$?:$LINENO\n"
        got = run([exe, "-f"], src)
        assert not Path(d, "marker").exists(), (src, got)
        assert (got.returncode, got.stdout, got.stderr) == (0, "next:1:4\n", "rlsh: parse error\n"), got
    # An escaped newline, a pending second document or an unfinished
    # enclosing block makes it unsafe to execute the following line.
    for src in ("cat <<END\n$(true\\\nEND\ntouch marker\n",
                "cat <<END <<MORE\n$(true\nEND\ntouch marker\n",
                "if true; then cat <<END\n$(true\nEND\ntouch marker\n"):
        got = run([exe, "-f"], src)
        assert got.returncode != 0 and not Path(d, "marker").exists(), (src, got)
    # Report only the failed input unit. Keep previous output and never
    # expand anything in a malformed group, even when stdin stays open.
    for expr in ("[[ x -foo ( x && y ) ]]", "[[ -foo a () ]]", "[[ x = ]]",
                 "[[ x -bad $(touch marker) ]]", "[[ x &&\n ]]", "[[ ]]", "[[ x"):
        for suffix in ("", "\n"):
            src = "print before\n" + expr + suffix
            script.write_text(src)
            for args, data in ((["-fs"], src), (["-f", str(script)], "")):
                ref = run([shutil.which("zsh") or "zsh", *args], data)
                got = run([exe, *args], data)
                assert got.returncode == ref.returncode != 0 and got.stdout == ref.stdout == "before\n", got
                assert got.stderr.replace("rlsh:", "zsh:") == ref.stderr, (ref, got)
                assert not Path(d, "marker").exists(), got
    with sp.Popen([exe, "-fs"], stdin=sp.PIPE, stdout=sp.PIPE, stderr=sp.PIPE,
                  cwd=d, env=env) as shell:
        try:
            shell.stdin.write(b"[[ x -foo ( x && y ) ]]; touch marker\n")
            shell.stdin.flush()
            # Zsh reports the error while the writer is connected,
            # discards the entire failed line and accepts a fresh one.
            assert select.select([shell.stderr], [], [], 5)[0]
            assert os.read(shell.stderr.fileno(), 128) == b"rlsh: parse error near `)'\n"
            assert not Path(d, "marker").exists()
            assert shell.communicate(b"print next:$?\n", timeout=5) == (b"next:1\n", b"")
            assert shell.returncode == 0 and not Path(d, "marker").exists()
        finally:
            if shell.poll() is None:
                shell.kill()
    # Eval remains in the call trace, even where an unnamed stdin
    # script suppresses the eval location in error messages.
    Path(d, "inner").write_text("eval 'then'\n")
    for command in ("eval 'touch marker; then'", "eval \"eval 'then'\"",
                    "eval '((1/0))'", "eval 'print $funcstack'",
                    "f() { eval 'then' }; f", ". ./inner; eval 'then'"):
        data = command + "\nprint status=$?\n"
        for args in (["-f"], ["-fs"]):
            ref = run(["/bin/zsh", *args], data)
            got = run([exe, *args], data)
            assert (got.returncode, got.stdout) == (ref.returncode, ref.stdout), (ref, got)
            assert got.stderr.replace("rlsh:", "zsh:") == ref.stderr, (ref, got)
            assert not Path(d, "marker").exists(), got
    # Only an outer stdin script resumes after a complete failed unit.
    for broken in ("fi", "else", ")", "}", "fi\ndone", "touch marker; then; touch marker",
                   "touch marker | | touch marker", "touch marker && || touch marker",
                   "[[ x = ]]; touch marker", "if true; then fi fi",
                   "if true; then touch marker;;\nfi",
                   "if true; then touch marker;& # stop\n\nfi",
                   "if true; then touch marker;| ;\n# comment\nfi",
                   "if ((0)) { :; } else\n{ touch marker; } fi; touch marker"):
        src = "false | true\n" + broken + "\nprint next:$?:$pipestatus:$LINENO\n"
        script.write_text(src)
        for args, data in ((["-f"], src), (["-fs"], src), (["-f", str(script)], ""), (["-fc", src], "")):
            ref = run([shutil.which("zsh") or "zsh", *args], data)
            got = run([exe, *args], data)
            assert (got.returncode, got.stdout) == (ref.returncode, ref.stdout), (ref, got)
            assert got.stderr.replace("rlsh:", "zsh:") == ref.stderr, (ref, got)
            assert not Path(d, "marker").exists(), got
    for broken in ("if ((1)) touch marker", "for x (a) touch marker",
                   "repeat 1 touch marker", "repeat 1\ntouch marker"):
        src = "unsetopt shortloops\n" + broken + "\nprint next:$?\n"
        script.write_text(src)
        for args, data in ((["-f"], src), (["-f", str(script)], "")):
            ref = run([shutil.which("zsh") or "zsh", *args], data)
            got = run([exe, *args], data)
            assert (got.returncode, got.stdout) == (ref.returncode, ref.stdout), (ref, got)
            assert got.stderr.replace("rlsh:", "zsh:") == ref.stderr, (ref, got)
            assert not Path(d, "marker").exists(), got
    # A later line may still belong to a document or an unfinished
    # compound command. Never reinterpret it as a new top-level command.
    for broken in ("unsetopt shortloops\nfor x (a) cat <<EOF\ntouch marker\nEOF",
                   "unsetopt shortloops\nif true; then\nfor x (a) :\ntouch marker\nfi",
                   "cat <<EOF; fi\ntouch marker\nEOF", "if true; then\n[[ x = ]]\ntouch marker\nfi",
                   "if true; then :;;\ntouch marker\nfi",
                   "if true; then if true; then :;;\nfi\ntouch marker\nfi",
                   "print $(fi\ntouch marker\n)", "if true; then\ndone\ntouch marker\nfi"):
        got = run([exe, "-f"], broken + "\n")
        assert got.returncode == 1 and not Path(d, "marker").exists(), got
    # A complete redirect must run before another input line or EOF.
    with sp.Popen([exe, "-f"], stdin=sp.PIPE, stdout=sp.PIPE, stderr=sp.PIPE,
                  cwd=d, env=env) as shell:
        try:
            shell.stdin.write("cat <<'猫'\ntouch marker\n猫\n".encode())
            shell.stdin.flush()
            assert select.select([shell.stdout], [], [], 5)[0]
            assert os.read(shell.stdout.fileno(), 128) == b"touch marker\n"
            assert shell.communicate(b"print done\n", timeout=5) == (b"done\n", b"")
            assert shell.returncode == 0 and not Path(d, "marker").exists()
        finally:
            if shell.poll() is None:
                shell.kill()
    # A complete multiline condition must run before another input line or EOF.
    with sp.Popen([exe, "-f"], stdin=sp.PIPE, stdout=sp.PIPE, stderr=sp.PIPE,
                  cwd=d, env=env) as shell:
        try:
            shell.stdin.write("false && [[ -foo a # ]]\n$(touch marker)\n ]]; print ready:$?\n".encode())
            shell.stdin.flush()
            assert select.select([shell.stdout], [], [], 5)[0]
            assert os.read(shell.stdout.fileno(), 128) == b"ready:1\n"
            assert shell.communicate(b"print done\n", timeout=5) == (b"done\n", b"")
            assert shell.returncode == 0 and not Path(d, "marker").exists()
        finally:
            if shell.poll() is None:
                shell.kill()
    for chars in ("\x80" + "".join(map(chr, range(130, 160))),
                  "\r" + "".join(map(chr, range(1, 32)))):
        got = run([exe, "-fc", "touch marker; print '" + chars + "'"])
        assert got.returncode != 0 and not Path(d, "marker").exists(), got
    # A late syntax error in -c must prevent earlier side effects.
    for broken in ["print 'bad", 'print "bad', 'if true; then', "exit 0\nprint 'bad"]:
        src = """touch marker
print "${x:-can't}"
""" + broken
        for shell in [shutil.which("zsh") or "zsh", exe]:
            got = run([shell, "-fc", src])
            assert got.returncode == 1 and not got.stdout, got
            assert not Path(d, "marker").exists(), got
    for mode in ["stdin", "file"]:
        src = "touch streamed; print before\nprint 'bad\n"
        script.write_text(src)
        for shell in [shutil.which("zsh") or "zsh", exe]:
            got = run([shell, "-f"], src) if mode == "stdin" else run([shell, "-f", str(script)])
            assert got.returncode == 1 and got.stdout == "before\n", got
            assert Path(d, "streamed").is_file(), got
            Path(d, "streamed").unlink()
print("Invocation, script arguments, shebang and invalid options passed")
