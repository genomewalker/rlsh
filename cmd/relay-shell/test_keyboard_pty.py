"""Check interactive prompt aliases, trailing keyboard characters and line-finish ordering."""
import errno, os, pty, select, signal, sys, tempfile, time
from pathlib import Path


def run(shell, inherited=True, lines=None):
    with tempfile.TemporaryDirectory() as home:
        pid, fd = pty.fork()
        if pid == 0:
            os.chdir(home)
            env = dict(HOME=home, TERM="xterm", PATH="/usr/bin:/bin", PS1="READY>",
                       LC_ALL="en_US.UTF-8", RLSH_NO_PROFILE="1", GORACE="atexit_sleep_ms=0")
            if not inherited:
                del env['PS1']
            os.execve(shell[0], shell, env)

        def until(marker):
            data = b""
            end = time.monotonic() + 7
            while marker not in data:
                assert select.select([fd], [], [], max(0, end-time.monotonic()))[0], data[-320:]
                block = os.read(fd, 8192)
                assert block, data[-320:]
                data += block
            return data

        try:
            prompt = b"\x1b[?2004h" if len(shell) > 1 else b"133;B\a"
            until(prompt)
            for line in lines or [
                "setopt noglob; KEYBOARD_HACK=x",
                "print -r >>log oneXx", "print -r >>log twoxx", "print -r >>log threexxx",
                "print -r >>log fourxxXx", "print -r >>log fivex ",
                "print -r >>log 'sevenx'", "print -r >>log x", "print -r >>log eightxox",
                "unset KEYBOARD_HACK", "print -r >>log ninex",
                "KEYBOARD_HACK=']'", "print -r >>log foo]", "print -r >>log a[b]", "print -r >>log b]]",
                "print -r >>log a[b]x]", "print -r >>log c[d]]", "print -r >>log ]a[b]",
                "KEYBOARD_HACK=\"'\"", "print -r >>log 'a'", "print -r >>log b'",
                "KEYBOARD_HACK='\"'", 'print -r >>log "c"', 'print -r >>log d"',
                "KEYBOARD_HACK=x",
                "zle-line-finish(){ print -r -- $BUFFER >>log; }; zle -N zle-line-finish",
                "print -r >>log finalx", "zle -D zle-line-finish",
            ]:
                os.write(fd,line.encode()+b"\r")
                until(prompt)
            os.write(fd, b"exit 0\r")
            end = time.monotonic() + 7
            while select.select([fd], [], [], max(0, end - time.monotonic()))[0]:
                try:
                    if not os.read(fd, 8192):
                        break
                except OSError as exc:
                    if exc.errno != errno.EIO:
                        raise
                    break
            else:
                raise TimeoutError("shell failed to exit")
            _, status = os.waitpid(pid, 0)
            pid = 0
            assert status == 0, status
            return Path(home, "log").read_bytes()
        finally:
            os.close(fd)
            if pid:
                os.kill(pid, signal.SIGKILL)
                os.waitpid(pid, 0)


expected = run(["/bin/zsh", "-f"])
actual = run([str(Path(sys.argv[1]).resolve())])
assert expected == actual == (b"oneX\ntwox\nthreexx\nfourxxX\nfivex\nsevenx\n\neightxo\nninex\n"
                              b"foo\na[b\nb]\na[b]x\nc[d]\n]a[b\na\nb\nc\nd\n"
                              b"print -r >>log finalx\nfinal\nzle -D zle-line-finish\n"), (expected, actual)
print("keyboard PTY passed")

prompt_lines = [
    'print -r >>log "${+PS1}:${+PROMPT}:${+prompt}:${+PS2}:${+PROMPT2}:$PS1:$PROMPT:$prompt:$PS2:$PROMPT2"',
    'f(){ local PROMPT=inner PS2=more; print -r >>log "$PS1:$PROMPT2"; }; f; print -r >>log "$PS1:$PS2"',
    'unset PROMPT; PS1=one; print -r >>log "${+PS1}:${+PROMPT}:${+prompt}:$prompt"',
    'unset PS1; prompt=two; print -r >>log "${+PS1}:${+PROMPT}:${+prompt}:$prompt"',
    'unset PROMPT2; PS2=more; print -r >>log "${+PS2}:${+PROMPT2}:$PS2"',
]
for inherited in (True, False):
    expected = run(["/bin/zsh", "-f"], inherited, prompt_lines)
    actual = run([str(Path(sys.argv[1]).resolve())], inherited, prompt_lines)
    assert expected == actual, (inherited, expected, actual)
print("prompt aliases PTY passed")

sun_lines = [
    "setopt sunkeyboardhack", "print -r >>log one`", "print -r >>log two`print ok`",
    "KEYBOARD_HACK=x", "print -r >>log threex",
    "unset KEYBOARD_HACK; setopt sunkeyboardhack", "print -r >>log four`",
    "print -r >>log ${+KEYBOARD_HACK}:$options[sunkeyboardhack]",
]
expected = run(["/bin/zsh", "-f"], lines=sun_lines)
actual = run([str(Path(sys.argv[1]).resolve())], lines=sun_lines)
assert expected == actual == b"one\ntwook\nthree\nfour\n0:on\n", (expected, actual)
print("SUNKEYBOARDHACK PTY passed")
