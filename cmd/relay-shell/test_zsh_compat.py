"""Compare the staged native shell to clean Zsh on shared agent workflows."""
from pathlib import Path
import tempfile, subprocess as sp, os, sys, shutil
zsh=shutil.which('zsh')
if not zsh: sys.exit('install zsh to run this comparison')
exe=Path(sys.argv[1]).resolve()
cases = [
('parameter 00 unset x; print ${(U)x:', 'unset x; print ${(U)x:-xx}'),
('parameter 01 x=""; print "${(U)x-fa', 'x=""; print "${(U)x-fall}:H${(U)x:-fall}:${(U)x+yes}:${(U)x:+yes}"'),
('parameter 02 a=(b "c d"); print -rl', 'a=(b "c d"); print -rl -- ${a:-fallback}; print -rl -- "${a[@]:-fallback}"'),
('parameter 03 a=(); print -r -- "${a', 'a=(); print -r -- "${a-fall}:${a:-fall}:${a+yes}:${a:+yes}"'),
('parameter 04 a=(""); print -r -- "$', 'a=(""); print -r -- "${a-fall}:${a:-fall}:${a+yes}:${a:+yes}"'),
('parameter 05 a=("" b); print -r -- ', 'a=("" b); print -r -- "${a-fall}:${a:-fall}:${a+yes}:${a:+yes}"'),
('parameter 06 x=abc; print ${(U)x:-$', 'x=abc; print ${(U)x:-$(touch marker)}'),
('parameter 07 x=abc; print ${(U)x:+$', 'x=abc; print ${(U)x:+$(print alt)}'),
('parameter 08 a=(b a); print ${(oj:,', 'a=(b a); print ${(oj:,:)a:-fallback}'),
('parameter 09 set -u; print ${(U)x:-', 'set -u; print ${(U)x:-${(L)y:-OK}}'),
('parameter 10 a=(b a); print "${(U)a', 'a=(b a); print "${(U)a[@]:+foo bar}"'),
('parameter 11 set -u; a=(); print "$', 'set -u; a=(); print "${a[@]-fallback}"'),
('parameter 12 set -u; print "${missi', 'set -u; print "${missing[2]:-ok}"'),
('parameter 13 x="a b"; print "${(U)x', 'x="a b"; print "${(U)x:1:2}"'),
('parameter 14 x=hello; print "${(U)x', 'x=hello; print "${(U)x#h}" "${(L)x/ll/LL}"'),
('parameter 15 a=(aa abc); print "${a', 'a=(aa abc); print "${a[@]#a}" "${a[@]/a/x}"'),
('parameter 16 x=ok; print -r -- "${(', 'x=ok; print -r -- "${(U)x:?boom}"'),
('parameter 17 unset x; print "${(U)x', 'unset x; print "${(U)x:=val}" "$x"'),
('parameter 18 x=hello; print "${(U)x', 'x=hello; print "${(U)x:r}"'),
('parameter 19 print ${(U)1:-abc}', 'print ${(U)1:-abc}'),
('parameter 20 print ${(U)@}', 'print ${(U)@}'),
('parameter 21 set -- foo bar; print ', 'set -- foo bar; print ${(U)1} ${(U)@}'),
('parameter 22 a=(aa bb cc); print ${', 'a=(aa bb cc); print ${a[2,3]}'),
('parameter 23 a=abcdef; print $a[2,4', 'a=abcdef; print $a[2,4]'),
('parameter 24 x=ok; print "${x:-$(to', 'x=ok; print "${x:-$(touch marker)}"'),
('parameter 25 unset x; print "${x:+$', 'unset x; print "${x:+$(touch marker)}"'),
('parameter 26 x="ab cd"; print -rl -', 'x="ab cd"; print -rl -- ${x:-fall} done'),
('parameter 27 a=(a "" bc); print -rl', 'a=(a "" bc); print -rl -- "${a[@]:-fallback}" fin'),
('parameter 28 unset x; print "${x:?s', 'unset x; print "${x:?stop}"; print unsafe'),
('parameter 29 set -u; print "${1:-ar', 'set -u; print "${1:-arg}"'),
('parameter 30 set -- x "" "y z"; pri', 'set -- x "" "y z"; print -rl -- "${(U)@}" end'),
('parameter 31 unset x; print "${x:=o', 'unset x; print "${x:=ok}" "$x"; print "$x"'),
('parameter 32 x=; print "${x=ok}:$x"', 'x=; print "${x=ok}:$x"'),
('parameter 33 x=ok; print "${x:+$(pr', 'x=ok; print "${x:+$(print yes)}"'),
('parameter 34 set -u; x=ok; print "$', 'set -u; x=ok; print "${x:-$absent}"'),
('parameter 35 x=ok; print "${x:?$(to', 'x=ok; print "${x:?$(touch marker)}"'),
('parameter 36 unset x; print "${x:-a', 'unset x; print "${x:-a b}"'),
('parameter 37 a=(alpha beta); unset ', 'a=(alpha beta); unset x; print -rl -- ${x:-$a}'),
('parameter 38 a=(a b); print -rl -- ', 'a=(a b); print -rl -- ${a[@]:+X} end'),
('parameter 39 x="yes"; print "${(U)x', 'x="yes"; print "${(U)x:-${missing:?stop}}"'),
('parameter 40 set -- a B; print "${(', 'set -- a B; print "${(j:,:)@}"'),
('parameter 41 unset x; print "${x:-$', 'unset x; print "${x:-$(print hi)}"'),
('parameter 42 x=hello; print "${(U)x', 'x=hello; print "${(U)x:-abc}" | cat'),
('parameter 43 a=(aa bb cc dd); print', 'a=(aa bb cc dd); print "${a[2,-2]}" "${#a[2,-1]}" "$a[-2,-1]"'),
('parameter 44 a=(aa bb cc); print "$', 'a=(aa bb cc); print "${a:1:2}" "${a: -2:1}" "${a:1:-1}"'),
('parameter 45 a=(a "" bc); print -rl', 'a=(a "" bc); print -rl -- "${(@)a[2,3]}" end'),
('parameter 46 x=hello; print "${x[0,', 'x=hello; print "${x[0,2]}" "${x[-7,2]}" "$x[2,-2]"'),
('parameter 47 a=(x y z); print -r --', 'a=(x y z); print -r -- "<${a[0,2]}> <${a[2,0]}> <${a[-9,2]}> <${a[2,-9]}>"'),
('parameter 48 a=(dir/foo.c other/bar', 'a=(dir/foo.c other/bar.c); print -rl -- ${a##*/} ${a%.c} ${a//o/u} $a'),
('parameter 49 a=(ab cb); print -rl -', 'a=(ab cb); print -rl -- "${a[@]/b/$(print B)}"'),
('parameter 50 a=(ab cd); print "${(U', 'a=(ab cd); print "${(U)a[1,2]}" "${#a[1,2]}"'),
('parameter 51 a=(a b c); n=2; print ', 'a=(a b c); n=2; print "${a[n,-1]}"'),
('parameter 52 a=(aa bb cc); print -r', 'a=(aa bb cc); print -rl -- "${a[@]:1:2}" end'),
('parameter 53 a=(a b c); print ${a[3', 'a=(a b c); print ${a[3,1]:-none}'),
('parameter 54 a=(aa bb cc); print ${', 'a=(aa bb cc); print ${(U)a[2]:-oops}'),
('parameter 55 a=(alpha beta); unset ', 'a=(alpha beta); unset x; print -rl -- "${x:-$a}"'),
('parameter 56 a=(alpha beta); unset ', 'a=(alpha beta); unset x; print -rl -- "${x:-${a[@]}}"'),
('parameter 57 unset x; print "<$x>" ', 'unset x; print "<$x>" "${x:=ok}" "$x"'),
('parameter 58 a=(aa bb); print "${a[', 'a=(aa bb); print "${a[1]//a/b}"'),
('parameter 59 set -u; print "${(U)1:', 'set -u; print "${(U)1:-one}"'),
('parameter 60 set -- a B; print "${(', 'set -- a B; print "${(U)*}"'),
('parameter 61 x=abc; print "${(U)x#?', 'x=abc; print "${(U)x#?}"'),
('parameter 62 a=(aa bb); print ${(U)', 'a=(aa bb); print ${(U)a[1,2]} | cat'),
('parameter 63 x=ok; print "${x:=$(to', 'x=ok; print "${x:=$(touch marker)}"'),
('parameter 64 a=(foo bar); print -rl', 'a=(foo bar); print -rl -- ${a//o/$(print hit >>calls; print O)}; cat calls'),
('parameter 65 unset x; print "${x:-$', 'unset x; print "${x:-$(print hit >>chosen; print val)}"; cat chosen'),
("parameter 66 x='$(touch marker)'; p", 'x=\'$(touch marker)\'; print -r -- "${(U)x:-default}"'),
('parameter 67 x=ok; print "${(U)x:-$', 'x=ok; print "${(U)x:-$(touch marker)}" | cat'),
('parameter 68 typeset -A a=(x val); ', 'typeset -A a=(x val); print "${(U)a[x]:-alt}" "${(U)a[y]:-alt}"'),
("glob qualifiers 0", 'touch f; mkdir d; print *(.) *(/) *(N@) *(N*)'),
("glob qualifiers 1", 'touch aa bb; mkdir dd; print *.txt(N.) a?(.) ??(/)'),
("glob qualifiers 2", 'touch .hide a; print *(.) .*(.)'),
("glob qualifiers 3", 'touch a; mkdir b; ln -s b sym; ln -s a link; ln -s xx bad; print -l -- *(@) *(-/) *(-.) *(^/)'),
("glob qualifiers 4", 'touch foo; chmod +x foo; print *(*) *(^*)'),
("glob qualifiers 5", 'print zzz(N) a; print zzz(.) ; touch wrong'),
("glob qualifiers 6", 'touch foo; p=foo; print $p(.) "$p"(.) foo(N.)'),
("glob qualifiers 7", 'touch \'f x\'; p=\'f x\'; print "$p"(N.) $p(N.)'),
("glob qualifiers 8", 'print -r -- \'*(.)\' "*.go(N.)" \\*\\(.\\)'),
("glob qualifiers 9", 'unsetopt glob; print *(.) *.go(N.)'),
("glob qualifiers 10", 'unsetopt nomatch; print *.go(N/) *(.) missing(.)'),
("glob qualifiers 11", 'touch a.go; for f in *.go(N.); do print $f; done'),
("glob qualifiers 12", 'touch a.go; f(){ print *.go(.); }; f; (f); print $(print *.go(.))'),
("glob qualifiers 13", 'touch a.go; a=(*.go(N.)); print $a'),
("glob qualifiers 14", 'touch a.go; p=a; print ${(U)p} *.go(N.) ${(L)p}'),
("glob qualifiers 15", 'mkdir dir; touch dir/a; typeset -A paths; paths[src]=dir; print $paths[src]/*(N.)'),
("glob qualifiers 16", 'touch x; mkdir d; print *(^/) *(^.)'),
("glob qualifiers 17", 'mkdir -p a/b .hide c; touch a/b/file .hide/secret f; ln -s .. a/up; print **/*(.) **/*(D.) **/*(@)'),
("glob qualifiers 18", 'mkdir -p d/.inside .d; touch .d/a d/.inside/b .c c; print *(D.) *(D/) .d/*(.) **/*(D.) **/*(.)'),
("glob qualifiers 19", 'mkdir -p src/a; touch src/{a/inner,b}.go; print ./src/**/*.go(N.) src/**/inner.go(.) src/**/missing(N)'),
("glob qualifiers 20", 'touch a; mkdir d; print ** **/ **/*'),
("glob qualifiers 21", 'mkdir -p a/b; touch a/b/q .secret; print **/**/*(N.) **/q(.)'),
("glob qualifiers 22", 'mkdir d; touch d/x; p=d; print $p(N/) ${p}(N/)'),
("parameters 0", 'typeset -A a=(foo Aa bar "Bee bee"); k=foo; print "$a[foo]:$a[$k]:${a[k]}:${a[$k]}:${#a}:${#a[foo]}"; print -rl -- ${(ok)a}; a[foo]+=X; print $a[foo]; unset "a[foo]"; print ${a[foo]:-no}; print ${+a[bar]}'),
("parameters 1", 'typeset -A a; k=\'$(touch marker)\'; a[$k]="x y"; print -r -- "$a[$k]" "${a[$k]}" "${(k)a}"'),
("parameters 2", 'typeset -A a=(x \'a b\'); f(){ local -A a=(x inner); print $a[x]; }; f; print "$a[x]"; (a[x]=new; print $a[x]); print "$(print ${(U)a[x]})"'),
("parameters 3", 'typeset -A a=([a]=one [b]=two); a+=(c three); print -r -- $a[a] $a[b] $a[c]; a=(new x); print $#a $a[new]'),
("parameters 4", 'typeset -A a=(ok yes empty ""); print "${a[ok]:-$(touch marker)}" "${a[empty]-none}" "${a[empty]:-no}" "${a[ok]:+yes}" "${a[bad]+no}"'),
("parameters 5", 'a=(z "two words" "" z a); print -rl -- "${(@ou)a}"; print "${(j:,:)a}"; print -rl -- ${(O)a}; print "${(L)1}"'),
("parameters 6", 'v="a::b c:d"; print -rl -- "${(@s.:.)v}"'),
("parameters 7", 'x=ok; print -r -- \'${(U)x}\' "\\${(U)x}" "${(U)x}"'),
("parameters 8", 'f() {\nlocal -A a=(z Zee a A)\nprint ${(ok)a}\n}; f; (f); print "$(f)"'),
("parameters 9", 'typeset -A a=(foo-bar test); a[foo-bar]+=s; print "${a[foo-bar]}" "$a[foo-bar]"'),
("parameters 10", 'a=(a b); print ${+a[1]} ${+a[3]} ${a[3]:-none}; print ${+nosuch}'),
("parameters 11", 'typeset -A a=(x yes); set -u; print "${a[missing]}"; print wrong'),
("parameters 12", "typeset -A a=(foo 1); a+=(bar 2); print ${(ok)a} ${(ov)a}; env | grep -E '^a=|^RLSH_SHELL_VARS=' || :"),
("parameters 13", 'v="a::b c:d"; print -rl -- "${(@s/:/)v}"'),
("parameters 14", 'v="a,,b c,d"; print -rl -- "${(@s:,:)v}"'),
("parameters 15", 'v="a\nb c"; print -rl -- "${(f)v}"'),
("parameters 16", 'typeset -A a=(x ok); a[x]=new; print "${(U)a[x]}"'),
("parameters 17", 'typeset -A a=(x ok); a+=(y); print "${(ok)a}"'),
("parameters 18", 'typeset -A a=(x ""); print "${+a[x]}:${+a[y]}"'),
("pipe and file", 'print abc >f | tr a-z A-Z; cat f'),
("multiple outputs", 'print abc >a >b; cat a b'),
("descriptors", 'exec 3>data; print a >&3; print b >&3; exec 3>&-; cat data'),
("function producer", 'v=outside; f(){ v=inside; print -r -- "$0" "$v" "$@"; }; f "a b" "" "\\$(touch marker)" | cat; print $v'),
("function filter", 'up(){ tr a-z A-Z; }; print abc | up | cat'),
("function consumer", 'f(){ cat; return 7; }; print hello | f; print -r -- "$? $pipestatus"'),
("function pipefail", 'set -o pipefail; f(){ return 6; }; f | cat; print -r -- "$? $pipestatus"'),

("strict array", 'set -u; a=(aa bb); print -r -- "$a[3]"; print unsafe'),
("strict braced array", 'set -u; a=(aa bb); print -r -- "${a[0]}"; print unsafe'),
("scalar subscripts", 'v=abcd; i=2; print -r -- "$v[1]" "$v[$i]" "${v[-1]}" "$v[9]"'),
("path modifiers", 'for p in a/b.c.d /a/b/ .abc / "" "a b/c d"; do print -r -- "${p:h}" "$p:t" "${p:r}" "$p:e" "${p:h:t}"; done'),
("path list copy", 'a=(a/b "x/t w"); print -rl -- ${a:t}; print -rl -- "$a[@]"'),
("subshell literal", 'x="\\$(touch marker)"; unused(){ touch marker; }; f(){ print -r -- "$x"; }; (f); print -r -- "$(f)"'),
("private subshell", 'secret=private; (print "$secret"; env | grep -E "^(secret|RLSH_SHELL_VARS)=" || true)'),

("integration 0", 'a=(one \'two words\'); f(){ local a=hello; print "$a"; }; f; print "$a[2]"'),
("integration 1", 'v="a b"; a=($v \'*\' ""); for x in "${a[@]}"; do print -r -- "<$x>"; done'),
("integration 2", 'a=(one \'two words\'); (print "$a[2]"); print "$(print $a[2])"'),
("integration 3", 'f(){ local -a ar=(one two); print "$ar[2]"; }; f'),
("integration 4", 'typeset -a a; a+=(x y); print "$a"'),
("integration 5", 'a=(x y); [[ $a[2] = y ]] && print hit'),
("integration 6", 'a=(x y); case $a[2] in y) print hit;; esac'),
("integration 7", 'a=(x y); print "${a[1]}"; print "${a[2]}"'),
("integration 8", 'a=(x y); print "$a[2]$a[1]"'),
("integration 9", 'v=foo; v+=bar; print $v'),
("integration 10", 'f(){ print "$x-$1"; }; x=yes; print "$(f hi)"; (f yo)'),
("integration 11", 'a=(a b); print -r -- $a[2] "$a" $a[1]'),
("integration 12", 'v=hi; print "$v"; /usr/bin/env | grep -E \'^v=|^RLSH_SHELL_VARS=\' || :'),
("integration 13", 'v=\'a b\'; export v; f(){ local v=\'c d\'; print "$(print $v)"; }; f; print $v'),
("integration 14", 'a=(x y); a=s; print $a; print "$#a"'),
("integration 15", 'set -e; print foo; false | true; print -l $pipestatus'),

("function", 'f() { local a=$1; print "$0 $a"; return 3; print unsafe; }; a=outer; f "two words"; print "$? $a $0 $1"'),
("nested locals", 'x=one; g() { local x=three; print "$x"; }; f() { local x=two; g; print "$x"; }; f; print "$x"'),
("return in loop", 'f() { for x in a b; do if [[ $x == a ]]; then return 7; fi; print wrong; done; }; f || print "$?"'),
("raw print", 'print -n foo; print -rl -- one "two three"; print -r -- hello | cat; print -rn -- "%" > f'),
("lazy arithmetic", 'i=0; (( 0 && ++i )); (( 1 || ++i )); (( n = 2 ? 7 : ++i )); print "$i $n"'),
("negative arithmetic", 'i=-2; (( n = i * 5 + 2 )); print "$n"'),
("patterns", 'name="a b.txt"; [[ $name == a*.txt && $name != "a*.txt" ]] && print hit'),
("short tests", '[[ ( -n "$1" || -n "$(touch wrong)" ) ]] && print fine; [[ yes || -n "$(touch bad)" ]]'),
("files test", 'print ok | cat > "a b"; ln -s "a b" link; [[ -s "a b" && -L link && -f link && -d . && link -ef "a b" ]]'),
("arith", 'n=0; while (( n < 3 )); do (( ++n )); print "$n"; done; (( n += 4 )); print "$n"'),
("numeric", 'x=11; [[ $x -gt 3 && $x -le 15 ]] && print good; [[ abc123 =~ ^abc[0-9]+$ ]]'),
("arith status", 'set -e; n=0; (( n++ )) || print "$n"; (( 0 )); print unsafe'),
("conditional error", 'set -u; unset MISSING; [[ -n "$MISSING" ]]; print unsafe'),
("strict", 'set -euo pipefail; unset NO; print "${NO:-fallback}"; false | true; print unsafe'),
("unbound", 'set -u; unset NO; print "$NO"; print unsafe'),
("strict condition", 'set -u; unset NO; if print "$NO"; then print bad; fi; print unsafe'),
("strict group", 'set -u; unset NO; (print "$NO"; print unsafe)'),
("here string",'v="space here"; cat <<< "$v"'),
("shift",'set -- a "x y" ""; shift; printf "<%s>\\n" "$@"'),
("subst status",'a=$(print hi; exit 9); print "$? $a"; print "$(false)" done'),
("pipe option",'setopt PIPE_FAIL; false | true; print "$? $pipestatus"; unsetopt pipefail; false | true'),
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
('print missing*.xyz; touch wr', 'print missing*.xyz; touch wrong'),
("touch 'a*b' acb; print -r --", "touch 'a*b' acb; print -r -- a\\*b '*'"),
('setopt null_glob; print -r -', 'setopt null_glob; print -r -- before *.xyz after; unsetopt nullglob nomatch; print *.xyz; set -f; touch ax; print a*; unsetopt glob; print a*; (print a*)'),
("touch 'f a' fb; p=f; print -", "touch 'f a' fb; p=f; print -rl -- $p*; print '=sh' =sh"),
('v=initial; print updated | w', 'v=initial; print updated | while read -r line; do v=$line; done; print $v'),
("printf 'one two three\\nnext\\", 'printf \'one two three\\nnext\\n\' | { read -r a b; cat; }; print "$a" "$b"'),
('printf partial | read -r lin', 'printf partial | read -r line; print $? $line'),
('f(){ local a; read -r a; v=$', 'f(){ local a; read -r a; v=$a; return 3; }; print x | f; print $? $pipestatus $v'),
('yes | read -r line; print $l', 'yes | read -r line; print $line'),
('set -o pipefail; false | rea', 'set -o pipefail; false | read -r x; print $? $pipestatus'),
('{ print one; print two; v=th', '{ print one; print two; v=three; } >f; cat f; print $v'),
('print x >f; while read -r li', 'print x >f; while read -r line; do print $line; done <f | cat'),
("read -r word <<< 'a b'; prin", "read -r word <<< 'a b'; print $word"),
("sh -c 'echo out; echo err >&", "sh -c 'echo out; echo err >&2' &>f; cat f"),
('f(){ print ok; v=x; }; f >f;', 'f(){ print ok; v=x; }; f >f; cat f; print $v'),
('f(){ read -r a; print $a; };', "f(){ read -r a; print $a; }; f <<< 'hello' >out; print end; cat out"),
("globbing","touch 'f a' fb; printf '<%s>\\n' f*"),
("redir","printf '%s' xyz >foo; cat <foo >>bar; cat bar"),
("status","exit 43"),
("fail closed","set -e; false; echo unsafe"),
("group","(cd /; echo inner) && echo outer"),
("arithmetic continue","for ((i=0;i<5;i++)); do ((i==1)) && continue; print $i; ((i==3)) && break; done"),
("quoted continuation","case a in a) print ';|' ;| b) print wrong;; a) print hit;; esac"),
("forced skip","case a in a) print one ;& $(touch wrong)) print two;; esac"),
("inherited status",'set -u; f(){ print "$?"; }; (exit 16); (f); (exit 12); a=$(print $?); print "$a"'),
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
        if k == "conditional error":
            # System Zsh can stop on the failed expansion yet report success.
            # Native scripts always report failure on an unbound variable.
            assert out[0]==(1,b"",{}) and out[1][1:]==(b"",{}), (k,out,diag)
            print("Unbound conditional statuses (native, Zsh)",out[0][0],out[1][0])
        else:
            assert out[0]==out[1], (k, out, diag)
    print(len(cases)-1,'native Zsh comparisons passed')
    # Compare the direct execution mode separately. Never count these as
    # native coverage. Use a disposable ZDOTDIR and no real user config.
    env.update(ZDOTDIR=d)
    Path(d,'.zshenv').write_text('export RLSH_FIXTURE=loaded\\n')
    Path(d,'test.zsh').write_text('print -r -- "$0" "$@"\\n')
    for args, data in [
        ([], b'print "$RLSH_FIXTURE"\\n'),
        (['-f'], b'print "${RLSH_FIXTURE:-clean}"\\n'),
        (['test.zsh', '', 'a b', '$(touch injected)'], b''),
        (['-fc', 'typeset -A x; x[k]=value; print $x[k]; print -u2 err; exit 23'], b''),
        (['-c', 'print -rl -- "$0" "$@"', 'job', '', '*', '$(touch injected)'], b''),
        (['-fc', 'print -rl -- *.zsh(N.); setopt extendedglob; print ${(U)1}', 'job', 'word'], b''),
    ]:
        def invoke(prefix):
            p=sp.run([*prefix,*args], cwd=d, env=env, input=data, capture_output=True, timeout=10)
            return p.returncode,p.stdout,p.stderr
        ref=invoke([zsh])
        assert invoke([exe,'--zsh'])==ref, args
        if args:
            assert invoke([exe,'zsh'])==ref, args
        assert not Path(d,'injected').exists()
    print('Direct Zsh mode passed')
