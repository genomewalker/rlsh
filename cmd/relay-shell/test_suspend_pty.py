"""Stop a disposable foreground shell and resume it from its job-control parent."""
import os
import pty
import select
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path


def check(argv, prompt):
    with tempfile.TemporaryDirectory() as home:
        pid, fd = pty.fork()
        if pid == 0:
            os.chdir(home)
            env = dict(HOME=home, TERM="xterm", PATH="/usr/bin:/bin", PS1="OWNER>",
                       LC_ALL="en_US.UTF-8", RLSH_NO_PROFILE="1", SHELL_UNDER_TEST=argv[0])
            os.execve("/bin/zsh", ["zsh", "-f"], env)

        def until(marker):
            data = b""
            deadline = time.monotonic() + 6
            while marker not in data:
                assert select.select([fd], [], [], max(0, deadline-time.monotonic()))[0], data[-400:]
                block = os.read(fd, 8192)
                assert block, data[-400:]
                data += block
            return data

        try:
            until(b"OWNER>")
            os.write(fd, b'PS1=CHILD\\> "$SHELL_UNDER_TEST" ' + b' '.join(argv[1:]) + b'\r')
            until(prompt)
            os.write(fd, b"trap : TSTP\r")
            assert b"can't trap SIGTSTP in interactive shells" in until(prompt)
            for i in range(2):
                os.write(fd, b'suspend; print resumed-$? >>log\r')
                result = until(b"OWNER>")
                assert b"suspended" in result, result[-400:]
                log = Path(home, "log")
                if i:
                    assert log.read_bytes() == b"resumed-0\n"
                else:
                    assert not log.exists()
                os.write(fd, b"fg\r")
                until(prompt)
                assert log.read_bytes() == b"resumed-0\n" * (i+1)
            os.write(fd, b"exit 0\r")
            until(b"OWNER>")
        finally:
            os.close(fd)
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)


# Use an isolated session even for the refusal case, so a regression
# cannot stop the shell that launched the tests.
for shell in ["/bin/zsh", str(Path(sys.argv[1]).resolve())]:
    result = subprocess.run([shell, "-flc", "suspend"], start_new_session=True,
                            capture_output=True, timeout=5)
    assert result.returncode == 1 and b"can't suspend login shell" in result.stderr, result

    result = subprocess.run([shell, "-fc", "trap 'print caught' TSTP; suspend"],
                            start_new_session=True, capture_output=True, timeout=5)
    assert result.returncode == 0 and result.stdout == b"caught\n", result

check(["/bin/zsh", b"-f"], b"CHILD>")
check([str(Path(sys.argv[1]).resolve())], b"133;B\a")
print("suspend PTY passed")
