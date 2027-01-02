"""Exercise scheduled events during a real terminal edit."""
import errno, os, pty, select, signal, sys, tempfile, time
from pathlib import Path


def run(shell):
    with tempfile.TemporaryDirectory() as home:
        pid, fd = pty.fork()
        if pid == 0:
            os.chdir(home)
            env = dict(HOME=home, TERM="xterm", PATH="/usr/bin:/bin", PS1="READY>",
                       LC_ALL="en_US.UTF-8", RLSH_NO_PROFILE="1", GORACE="atexit_sleep_ms=0")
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
            prompt = b"READY>" if len(shell) > 1 else b"133;B\a"
            until(prompt)
            os.write(fd, b"sched 0 'print cancelled >>log'; sched -1; sched +0 'print before >>log'; false\r")
            until(prompt)
            assert Path(home, "log").read_bytes() == b"before\n"
            os.write(fd, b"print $? >>log; mark() { LBUFFER+=X; }; zle -N mark; sched -o +2 'value=ok; print fired-$?-${+BUFFER}-${+WIDGET} >>log; zle && zle mark; print timer-done'; false\r")
            until(prompt)
            os.write(fd, b"print pre")
            result = until(b"timer-done")
            assert b"pre" in result, result[-320:]
            os.write(fd, b"fix-$?-$value-${#zsh_scheduled_events} >>log\r")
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
assert actual == expected == b"before\n0\nfired-0-0-0\npreXfix-1-ok-0\n", (expected, actual)
print("scheduler PTY passed")
