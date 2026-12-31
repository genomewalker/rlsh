"""Compare parameter values after real terminal edits with local Zsh."""
import errno, os, pty, select, sys, tempfile, time
from pathlib import Path

cases = [
    (r"a=(one 'two words' 'x\y')", "a", r" new\ word"),
    ("a=(x '' y)", "a", "   "),
    ("a=()", "a", ""),
    ("a=(first second)", "'a[-1]'", " two"),
    ("a=(first)", "'a[3]'", "third"),
    ("a=abc", "'a[2]'", "long"),
    ("typeset -A a=(k 'space here')", "'a[k]'", "!"),
    ("typeset -A a=(k 'space here')", "'a[new key]'", "new value"),
    ("typeset -A a=(x y)", "a", r" a\ b c\ d"),
    ("", "-cA a", "k v k updated"),
    ("a=foo", "-ca a", " bar"),
    ("a=(a b)", "-cA a", " k v"),
    ("typeset -A a=(k v)", "-ca a", " w"),
    ("", "-ca a", r"""a\q "a b" c\ d e\\f"""),
    ("", "-ca a", "    "),
    ("", "-ca a", "a b\\"),
    ("IFS=:; a=('a:b' 'c d')", "a", ":more"),
    ("IFS=:", "-ca a", ":a::b:"),
    ("IFS=': '", "-ca a", " a : b :: c "),
    ("IFS=''; a=(a b)", "a", " c"),
    ("a=(a b)", "a", " $(touch\\ bad)"),
]

def run(shell):
    with tempfile.TemporaryDirectory() as home:
        pid, fd = pty.fork()
        if pid == 0:
            os.chdir(home)
            env = dict(HOME=home, TERM="xterm", PATH="/usr/bin:/bin", PS1="READY>",
                       LC_ALL="en_US.UTF-8", RLSH_NO_PROFILE="1")
            os.execve(shell[0], shell, env)

        def until(marker):
            data = b""
            end = time.monotonic() + 5
            while marker not in data:
                assert select.select([fd], [], [], max(0, end-time.monotonic()))[0], data[-320:]
                block = os.read(fd, 8192)
                assert block, data[-320:]
                data += block

        try:
            prompt = b"READY>" if len(shell) > 1 else b"133;B\a"
            until(prompt)
            results = []
            for setup, target, edit in cases:
                command = f"unset a IFS; {setup or ':'}; vared -p ED''IT {target}; typeset -p a >out\r"
                os.write(fd, command.encode())
                until(b"EDIT")
                os.write(fd, edit.encode() + b"\r")
                until(prompt)
                results.append(Path(home, "out").read_bytes())
            assert not Path(home, "bad").exists()
            os.write(fd, b"exit 0\r")
            # Drain the terminal before waiting. A child can block restoring
            # terminal settings until all outstanding output is consumed.
            tail = b""
            deadline = time.monotonic() + 5
            while select.select([fd], [], [], max(0, deadline - time.monotonic()))[0]:
                try:
                    block = os.read(fd, 8192)
                except OSError as exc:
                    if exc.errno != errno.EIO:
                        raise
                    break
                if not block:
                    break
                tail += block
            else:
                raise AssertionError(tail[-320:])
            assert os.waitpid(pid, 0)[1] == 0
            return results
        finally:
            os.close(fd)

expected = run(["/bin/zsh", "-f"])
actual = run([os.path.abspath(sys.argv[1])])
errors = [(case, a, b) for case, a, b in zip(cases, expected, actual) if a != b]
assert not errors, errors
print(len(cases), "vared terminal comparisons passed")
