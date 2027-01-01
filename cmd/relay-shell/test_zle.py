"""Compare widget state and inactive editor commands with Zsh 5.9."""
import subprocess, sys
from tempfile import TemporaryDirectory

cases = [
    "zle -C complete-word .complete-word orig; zle -C test complete-word f; zle -lL test",
    "zle -A .complete-word copy; zle -C test copy f",
    "zle -la", "zle -laL", "zle -l", "zle -lL", "zle", "zle -I", "zle -R",
    "zle -R -c", "zle -M message", "zle -U data", "zle reset-prompt",
    "zle -K main", "zle -f kill", "zle -F", "zle -X",
    "zle -N new; zle -N another other; zle -l; zle -lL",
    "zle -N first one; zle -A first second; zle -N first other; zle -lL; zle -D first; zle -l",
    "zle -N foo f; zle -l foo; zle -lL foo; zle -l foo missing",
    "zle -N foo f; zle -lL foo missing foo",
    "zle -N foo; zle -D missing foo; print $?; zle -l foo",
    "zle -N -- -name; zle -N 'foo bar' 'hello there'; zle -l; zle -lL",
    "zle -N x:y a/b; zle -lL",
    "zle -N foo; (zle -l; zle -D foo; zle -N bar; zle -l); zle -l",
    "zle -A .self-insert custom; zle -l; zle -la custom; print $?; zle -l custom",
    "zle -A .accept-line enter; zle -laL enter; zle -lL enter",
    "zle -N .accept-line f", "zle -D .accept-line", "zle -D missing other",
    "zle -A missing new", "zle -C test complete-word _complete; zle -l; zle -lL",
    "zle -C test .complete-word func; zle -lL; print $widgets[test]",
    "zle -C foo self-insert helper", "zle -C foo bad helper",
    "zle -N", "zle -N a b c", "zle -A", "zle -M a b", "zle -lN foo",
    "zle -N foo f; zle -A foo copy; print $widgets[foo] $widgets[copy] $widgets[self-insert]",
    "print ${(t)widgets} ${#widgets}; zle -N foo; print ${#widgets}; zle -D foo; print ${#widgets}",
    "print $modules[zsh/zleparameter]; print $widgets[.accept-line]; print $modules[zsh/zleparameter]",
    "widgets[x]=bad", "unset widgets",
    "unset widgets; print $? ${+widgets} $widgets[self-insert] $modules[zsh/zleparameter]",
    "unset widgets; widgets=ok; print $widgets",
    "print $widgets[accept-line]; unset widgets",
    "zmodload zsh/zleparameter; unset widgets",
    "zle -N foo; unset widgets; print $? ${+widgets} $widgets[foo]; zmodload zsh/zleparameter; print ${+widgets} $widgets[foo]",
    "whence -w zle; print $builtins[zle]; zle -N new; print $builtins[zle]",
    "zle -N x; bindkey -d; zle -lL",
]


def run(shell, command, home):
    env = dict(HOME=home, PATH="/usr/bin:/bin", LC_ALL="C", RLSH_NO_PROFILE="1")
    p = subprocess.run(shell + ["-c", command], capture_output=True, env=env, timeout=8)
    return p.returncode, p.stdout, p.stderr.replace(b"rlsh:", b"zsh:")


with TemporaryDirectory() as home:
    mismatches = []
    for command in cases:
        expected = run(["/bin/zsh", "-f"], command, home)
        actual = run([sys.argv[1]], command, home)
        if expected != actual:
            mismatches.append((command, expected, actual))
    assert not mismatches, mismatches
print(len(cases), "zle comparisons passed")
