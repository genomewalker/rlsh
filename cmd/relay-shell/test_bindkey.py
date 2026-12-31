"""Compare keymap commands to the local Zsh 5.9 reference."""
import os, subprocess, sys
from tempfile import TemporaryDirectory

cases = [
    'bindkey -l',
    'bindkey -lL',
    'bindkey -lL main',
    'bindkey -v; bindkey -lL main; bindkey "^A"; bindkey -e; bindkey "^A"',
    'bindkey -N my; bindkey -M my "^A"; bindkey -M my x custom; bindkey -M my; bindkey -M my -L; bindkey -A my main; bindkey x; bindkey -D my; bindkey x; bindkey -lL main',
    'bindkey -s "^X" "foo^M"; (bindkey "^X"; bindkey "^X" hello; bindkey "^X"); bindkey "^X"',
    'bindkey -M missing x; bindkey -r; bindkey -s x; bindkey -x; bindkey -M; bindkey -D main; bindkey -N; bindkey -A; bindkey -l missing',
    'bindkey -N foo; bindkey -M foo -R a-z abc; bindkey -M foo -L; bindkey -M foo; bindkey -M foo -rR ab; bindkey -M foo; bindkey -M foo -L q; bindkey -L -e "^B"',
    'bindkey -M .safe x hi',
    'bindkey -s "^X" "foo^M"; bindkey -L "^X"; bindkey -r "^X"; bindkey "^X"',
    'bindkey -N abc emacs; bindkey -M abc "^A" hi; bindkey "^A"; bindkey -M abc "^A"',
    'bindkey -e; bindkey -p "^X"; bindkey -rp "^X"; bindkey -p "^X"',
    'bindkey -L',
    'bindkey',
    'whence -w bindkey; print $builtins[bindkey]; bindkey "^M"; print $builtins[bindkey]',
] + [
    f"bindkey {flag} -M {name}"
    for name in ".safe command emacs isearch main vicmd viins viopp visual".split()
    for flag in ("", "-L")
]


def run(shell, command, home):
    env = dict(HOME=home, PATH="/usr/bin:/bin", LC_ALL="C", RLSH_NO_PROFILE="1")
    p = subprocess.run(shell + ["-c", command], capture_output=True, env=env, timeout=8)
    return p.returncode, p.stdout, p.stderr.replace(b"rlsh:", b"zsh:")


with TemporaryDirectory() as home:
    for command in cases:
        expected = run(["/bin/zsh", "-f"], command, home)
        actual = run([sys.argv[1]], command, home)
        assert expected == actual, (command, expected, actual)
print(len(cases), "bindkey comparisons passed")
