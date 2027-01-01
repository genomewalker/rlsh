"""Compare completion registration using a small isolated system Zsh fixture."""
import os
import pwd
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

zsh = shutil.which("zsh")
binary = Path(sys.argv[1]).resolve()
if not zsh:
    sys.exit("install zsh to run this comparison")

# Use only the system installation. Never copy functions from a user's fpath.
version = subprocess.check_output([zsh, "-fc", "print -r -- $ZSH_VERSION"],
                                  env={"PATH": "/usr/bin:/bin"}, text=True).strip()
roots = [Path("/usr/share/zsh") / version / "functions",
         Path("/usr/share/zsh/functions/Completion")]
names = ("compinit", "compaudit", "compdump", "compinstall")
source = next((p for p in roots if all((p / n).is_file() for n in names)), None)
if source is None:
    print("SKIP compinit fixture requires system Zsh completion functions")
    sys.exit(0)

script = """
fpath=("$PWD/fn" "$PWD/bad")
autoload -Uz compinit
compinit -D -i || exit 1
print -r -- "$#fpath ${_comps[demo]} ${_comps[aliasdemo]} ${+functions[_demo.sh]}"
print -r -- "${+_comps[unsafe]} ${+_comps[backup]} ${+_comps[zwc]} ${+_comps[other]}"
print -r -- "${widgets[complete-word]}"
_demo.sh
"""


def register(shell, with_login=True, cache=False):
    with tempfile.TemporaryDirectory() as wd:
        root = Path(wd).resolve()
        functions = root / "fn"
        functions.mkdir(mode=0o700)
        for name in names:
            shutil.copyfile(source / name, functions / name)
        for name, commands in [("_demo.sh", "demo aliasdemo"), ("_old~", "backup"),
                               ("_test.zwc", "zwc"), ("other", "other")]:
            (functions / name).write_text(f"#compdef {commands}\nprint -r -- invoked\n")
        bad = root / "bad"
        bad.mkdir()
        (bad / "_bad").write_text("#compdef unsafe\nprint BAD\n")
        bad.chmod(0o777)
        env = dict(LOGNAME=pwd.getpwuid(os.getuid()).pw_name,
                   PATH="/usr/bin:/bin:/usr/sbin:/sbin", LC_ALL="C", PWD=str(root),
                   HOME=str(root), ZDOTDIR=str(root), RLSH_NO_PROFILE="1")
        if not with_login:
            env.pop("LOGNAME")
        def run(command):
            proc = subprocess.run([shell, "-fc", command], cwd=root, env=env, timeout=15,
                                  stdin=subprocess.DEVNULL, capture_output=True, text=True)
            assert proc.returncode == 0 and not proc.stderr, proc
            return proc.stdout.splitlines()

        dump = root / ".zcompdump"
        if not cache:
            result = run(script)
            assert not dump.exists()
            return result
        cached = script.replace("compinit -D -i", "compinit -i")
        result = run(cached)
        # Rebuilding can produce identical registrations. Prove a fresh
        # process sources the generated file, including its autoload list.
        with dump.open("a") as out:
            out.write("\nprint -r -- cache-loaded\n")
        reloaded = run(cached)
        assert reloaded == ["cache-loaded", *result], (reloaded, result)
        return result


expected = register(zsh)
assert expected == ["1 _demo.sh _demo.sh 1", "0 0 0 0",
                    "completion:.complete-word:_main_complete", "invoked"], expected
actual = register(binary)
assert actual == expected, (actual, expected)
assert register(zsh, False) == expected
assert register(binary, False) == expected
assert register(zsh, cache=True) == expected
assert register(binary, cache=True) == expected
print("compinit registration, insecure directory exclusion, widget binding and cache reload passed")
