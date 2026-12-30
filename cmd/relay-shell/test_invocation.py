"""Exercise the actual executable, including its operating system shebang path."""
from pathlib import Path
import os
import shutil
import subprocess as sp
import sys
import tempfile

exe = str(Path(sys.argv[1]).absolute())
with tempfile.TemporaryDirectory() as d:
    env = dict(os.environ, HOME=d, PWD=d, RLSH_NO_PROFILE="1")
    script = Path(d, "with space")
    body = 'printf "<%s>\\n" "$#" "$@"\n'
    script.write_text("#!" + exe + "\n" + body)
    script.chmod(0o700)
    args = ["-n", "two words", "", "$(touch marker)"]

    def run(argv, data=""):
        return sp.run(argv, input=data, text=True, capture_output=True, timeout=5,
                      cwd=d, env=env)

    checks = [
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
