"""Compare the staged native shell to clean Zsh on shared agent workflows."""
from pathlib import Path
import tempfile, subprocess as sp, os, sys, shutil
zsh=shutil.which('zsh')
if not zsh: sys.exit('install zsh to run this comparison')
exe=Path(sys.argv[1]).resolve()
cases = [
("argv",'''printf '<%s>\\n' "$0" "$@"'''),
("env",'''NAME="hello world" python3 -c 'import os;print(os.environ["NAME"])' '''),
("pipes","set -o pipefail; false | cat"),
("short","false && touch wrong || echo ok"),
("files",'''mkdir 'dir a' && cd 'dir a' && printf '%s' ok >'out file' && cat 'out file' '''),
("git","git init -q && touch 'new file' && git status --porcelain"),
("sub",'''x=$(printf 'one two\\n'); printf '%s\\n' "$x"'''),
("badsub",'''x=$(false); echo "$?"'''),
("heredoc","""case "$1" in
        *words) python3 - <<'PY' | cat
print('$PATH')
PY
        ;;
        *) exit 20 ;;
esac"""),
("iter",'''for item in "$@"; do case "$item" in two*) echo hit;; *) echo other;; esac; done'''),
("test","if [ -d . ]; then echo yes; fi"),
("globbing","touch 'f a' fb; printf '<%s>\\n' f*"),
("redir","printf '%s' xyz >foo; cat <foo >>bar; cat bar"),
("status","exit 43"),
("fail closed","set -e; false; echo unsafe"),
("group","(cd /; echo inner) && echo outer"),
("and","false || { echo failed; exit 9; }"),
("path","PATH=/no-such-bin cat /dev/null || echo missing"),
]
with tempfile.TemporaryDirectory() as d:
    env=dict(os.environ, HOME=d,LC_ALL="C",PWD=d,GIT_CONFIG_GLOBAL=os.devnull,GIT_CONFIG_NOSYSTEM='1',RLSH_NO_PROFILE="1")
    for k,s in cases:
        out=[]
        for argv in ([exe,'-c'],[zsh,'-f','-c']):
            with tempfile.TemporaryDirectory(dir=d) as cwd:
                p=sp.run([*argv,s,'job','two words','','$(echo injected)'],env=env,cwd=cwd,timeout=10,capture_output=True)
                files={str(f.relative_to(cwd)):f.read_bytes() for f in Path(cwd).rglob('*') if f.is_file() and '.git' not in f.parts}
                out.append((p.returncode,p.stdout,files))
                if argv[0]==exe: diag=p.stderr[:100]
        assert out[0]==out[1], (k, out, diag)
    print(len(cases),'Zsh comparisons passed')
