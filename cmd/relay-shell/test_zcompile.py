"""Cross-load rlsh wordcode with the host Zsh 5.9 interpreter."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile

native = [os.path.abspath(sys.argv[1]), "-c"]
zsh = ["/bin/zsh", "-dfc"]
with tempfile.TemporaryDirectory() as work:
    os.chdir(work)
    env = dict(PATH="/usr/bin:/bin", HOME=work, RLSH_NO_PROFILE="1", LC_ALL="en_US.UTF-8")

    def run(shell, code):
        result = subprocess.run([*shell, code], capture_output=True, timeout=4, env=env)
        return result.returncode, result.stdout, result.stderr.replace(b"zsh:zcompile:", b"rlsh:zcompile:")

    def check(shell, code, output=b""):
        got = run(shell, code)
        assert got == (0, output, b""), (code, got)

    Path("sub").mkdir()
    Path("sub/greet").write_text('print -r -- "hello $1"\nprint -l -- "$@"\n')
    Path("values").write_text('abc=one; b=two\nprint -r -- "$abc" "$b"\n')
    Path("empty").write_text("")
    Path("bad.zwc").write_bytes(b"bad")
    Path("note").write_text("print -r -- 'a*b' 'árvíz あ'\n")
    check(zsh, "zcompile -M bundle sub/greet values empty note")
    cases = ["", "-t", "-x", "-tkz bundle", "-RM bundle", "-t missing", "-t bad", "-t bundle",
             "-t bundle.zwc greet values", "-t bundle sub/greet", "-t bundle missing",
             "-c x missing", "-a x missing", "-cm x 'missing*'", "missing", "-m x values"]
    for args in cases:
        code = "zcompile " + args
        a, b = run(native, code), run(zsh, code)
        assert a == b, (code, a, b)
    check(native, "zcompile -M output sub/greet values empty note")
    assert run(zsh, "zcompile -t output") == run(zsh, "zcompile -t bundle")
    check(zsh, 'fpath=($PWD/output.zwc); autoload greet values empty note; greet "a b" c; values; empty; note',
          "hello a b\na b\nc\none two\na*b árvíz あ\n".encode())
    check(native, 'f() { print -r -- "hi $1" }; zcompile -c lib f')
    check(zsh, 'fpath=($PWD/lib.zwc); autoload f; f "a b"', b"hi a b\n")
    check(native, 'fpath=($PWD/sub); autoload greet; zcompile -a lazy greet')
    check(zsh, 'fpath=($PWD/lazy.zwc); autoload greet; greet test', b"hello test\ntest\n")
    check(native, "zcompile -R values")
    Path("values").unlink()
    check(zsh, "source ./values", b"one two\n")
    original = Path("output.zwc").read_bytes()
    Path("broken").write_text("if then\n")
    for args in ("output broken", "output note missing"):
        assert run(native, "zcompile " + args)[0] == 1
        assert Path("output.zwc").read_bytes() == original
    for offset in (0, 5, 48, 52, 60, 64):
        data = bytearray(original)
        data[offset:offset+4] = b"\xff"*4
        Path("bad.zwc").write_bytes(data)
        assert run(native, "zcompile -t bad")[0] == 1
print(len(cases), "zcompile comparisons, Zsh loading and malformed files passed")
