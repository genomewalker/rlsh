"""Check vared diagnostics with no controlling terminal."""
import subprocess, sys
from tempfile import TemporaryDirectory

cases = [
    "vared", "vared --", "vared x y", "vared -Q x", "vared -p", "vared -M",
    "vared -aA x", "vared 1bad", "vared missing", "vared -c missing",
    "vared -a bad", "vared -A missing", "x=y; vared -a x",
    "vared -ca list", "vared -cA map", "vared -egh missing", "vared -r",
    "x=ok; vared x", "x=ok; vared -p hi x", "x=(); vared x",
    "readonly x=1; vared x", "vared -M no -c x", "vared -t /no/such/file -c x",
    "vared 'x[1]'", "vared -c 'x[1]'", "x=(a b); vared 'x[-1]'",
    "x=abc; vared 'x[2]'", "typeset -A x; vared 'x[key]'",
    "x=(a b); vared -ca 'x[1]'", "x=(a b); vared -c 'x[1]'",
    "whence -w vared; print $builtins[vared]; vared missing; print $builtins[vared]",
]

def run(shell, command, home):
    env = dict(HOME=home, PATH="/usr/bin:/bin", LC_ALL="C", RLSH_NO_PROFILE="1")
    p = subprocess.run(shell + ["-c", command], start_new_session=True, stdin=subprocess.DEVNULL, capture_output=True, env=env, timeout=8)
    return p.returncode, p.stdout, p.stderr.replace(b"rlsh:", b"zsh:")


with TemporaryDirectory() as home:
    mismatches = []
    for command in cases:
        expected = run(["/bin/zsh", "-f"], command, home)
        actual = run([sys.argv[1]], command, home)
        if expected != actual:
            mismatches.append((command, expected, actual))
    assert not mismatches, mismatches
print(len(cases), "vared comparisons passed")
