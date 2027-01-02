"""Compare zregexparse's match state, action ordering and completion offsets."""
import os
import shlex
import subprocess
import sys
import tempfile

cases = []
for text in ("", "a", "ab", "abc", "x", "éz"):
    for expr in (
        ["/a/", ":print A", "/b/", ":print B"],
        ["/a/+", ":print A", "/b/", ":print B", "|", "/z/", ":print Z"],
        ["(", "/a/", "|", "/b/", ")", "#", "/[]/", ":print more"],
        ["/a/", "%b%", "-false", ":print failed", "|", "/ab/"],
        ["/?/", "{print $p,$q,$match}", "/b/", "{print $match}"],
        ["/a/", "//-", ":print ignored", "/z/", ":print Z"],
        ["/a/", "/d/", "|", "/ab/"],
        ["/a/", ":print again", "#"],
        ["/?/", "-print $p,$q,$match", "/[]/", ":print $p,$q,$match"],
        ["/(#i)A/", "/b/"],
        ["/[a/"],
    ):
        for mode in ("", "-c"):
            cases.append(mode+" p q "+shlex.join([text,*expr]))
for line in (r"cmd\0",r"cmd\0foo\0x",r"cmd\0foo\0",r"cmd\0ß"):
    cases.append(r"-c p q $'"+line+r"' /$'[^\0]#\0'/ '(' /$'[^\0]#\0'/ ':print arg' ')' '#'")
cases.extend(["p q ab '(' /a/", "p q ab /a/ bad", "p q ab /a/ -false ':print failed'"])
with tempfile.TemporaryDirectory() as home:
    def run(argv,script):
        p=subprocess.run([*argv,script],capture_output=True,timeout=3,
                         env=dict(PATH="/usr/bin:/bin",HOME=home,RLSH_NO_PROFILE="1",LC_ALL="en_US.UTF-8"))
        assert p.returncode==0,(script,p.stderr)
        return p.stdout,p.stderr.replace(b"zsh:zregexparse:",b"rlsh:zregexparse:")
    for args in cases:
        script='match=(old); zregexparse '+args+'; print -r -- "$? $p $q <$match> <$mbegin> <$mend>"'
        want=run(["/bin/zsh","-fc"],script)
        got=run([sys.argv[1],"-c"],script)
        assert got==want,(script,want,got)
    for args in ("'//' '#'", "'(' '//' '|' '//' ')' '#'"):
        out,err=run([sys.argv[1],"-c"],"zregexparse p q ab "+args+'; print "$p,$q"')
        assert out==b"0,0\n" and not err,(out,err)
    # An unbalanced alternative can bypass the consumption capture.
    out,err=run([sys.argv[1],"-c"],"zregexparse p q a '/x)|a(/'; print $? $p $q")
    assert out==b"3 0 0\n" and not err,(out,err)
print(len(cases),"zregexparse comparisons and two empty-loop checks passed")
