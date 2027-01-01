"""Focused native runtime and terminal regression tests. Pass a staged executable."""
import errno, json, os, pty, re, select, subprocess, sys, tempfile, termios, time
from pathlib import Path
binary = os.path.abspath(sys.argv[1])
temp = tempfile.TemporaryDirectory()
os.chdir(temp.name)
os.environ.update(HOME=temp.name, TERM='xterm-256color', PWD=os.getcwd())
def program(src, code=0):
    p = subprocess.run([binary, '-c', src], stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=10)
    assert p.returncode == code, (src, p)
    return p.stdout.decode()
# Reconstructing an unmatched pattern must reuse the process endpoint.
for pattern in ('x*>', 'x*<', '<->>'):
    count = Path('process-count')
    count.write_text('')
    assert program(f'print {pattern}(print once >>process-count)', 1) == ''
    assert count.read_text() == 'once\n', pattern
# The comma query consumes literal data through the physical end of line.
# A sibling stand-in checks argv, including syntax that a shell would reject.
with tempfile.TemporaryDirectory() as query_dir:
    import shutil
    shell = Path(query_dir) / 'relay-shell'
    shutil.copy2(binary, shell)
    query = shell.with_name('relay-sh')
    query.write_text("""#!/bin/sh
[ "$#" = 1 ] || exit 99
printf '<%s>\\n' "$1"
if [ "$1" = fail ]; then exit 23; fi
""")
    query.chmod(0o755)
    def check_query(src, expected, code=0):
        proc = subprocess.run([shell, '-c', src], capture_output=True, text=True, timeout=5)
        assert (proc.returncode, proc.stdout) == (code, expected), (src, proc)
        assert not Path('injected').exists()
    for data in ['files | count', '$(touch injected) `touch injected` $HOME *',
                 'files > injected; touch injected', "unclosed '", 'x && touch injected',
                 'x |', 'x <<EOF', 'x # a; , b']:
        check_query('print before; , '+data+'\nprint after', 'before\n<'+data+'>\nafter\n')
    check_query("print 'a; , b';\t,\tfiles", 'a; , b\n<files>\n')
    dense = '; , ' * 200
    check_query(f"print '{dense}'; print ok", dense+'\nok\n')
    check_query(f"print '{dense}'; , files | count", dense+'\n<files | count>\n')
    check_query(f"print '{dense}'; , unmatched '", dense+"\n<unmatched '>\n")
    check_query("print ok # ; , files", 'ok\n')
    check_query(r"print x\; , files", 'x; , files\n')
    shell.with_name(',').symlink_to(query)
    check_query(f"PATH={query_dir}:$PATH; {{ true; , nested; print end; }}", '<nested>\nend\n')
    check_query("cat <<EOF\ntext; , files\nEOF", 'text; , files\n')
    check_query("true;,", '<help>\n')
    check_query("exit 7; , files", '', 7)
    check_query("set -e; false; , files", '', 1)
    check_query("false; , files", '<files>\n')
    check_query("set -e; , fail\nprint unsafe", '<fail>\n', 23)
    check_query("set -e\n, fail\nprint unsafe", '<fail>\n', 23)
    check_query("true; , fail\nprint $?", '<fail>\n23\n')

assert program("""bind n:int 3
n=bad
fn rep x = print "$x-$n" | tr a-z A-Z
rep '$(touch injected)' | cat
false && print NO || print "$?"
print "$(print success)"
""") == '$(TOUCH INJECTED)-3\n1\nsuccess\n'
assert not Path("injected").exists()
program("bind x:bool maybe", 1)
program("bind x:json '{'", 1)
assert program('X=before; export X; print "<$X>"; export A=ok B=$A; print "<$B>"; X=next Y=$X; print "$Y"; export X=; print "<$X>"') == '<before>\n<>\nnext\n<>\n'
# Shell-only scalars versus exported environment, export, unset and dynamic locals (as /bin/zsh -f).
assert program('x=1; env | grep -c "^x="; print $x $(print $x); (print sub $x); export x; env | grep "^x="; unset x; print "[${x-unset}]"') == '0\n1 1\nsub 1\nx=1\n[unset]\n'
assert program('export X=1; f(){ local X=2; env | grep -c "^X="; print in $X; }; f; print out $X; env | grep "^X="') == '0\nin 2\nout 1\nX=1\n'
assert program('g(){ print g $v; v=changed; }; f(){ local v=inner; g; print f $v; }; v=outer; f; print $v') == 'g inner\nf changed\nouter\n'
assert program('f(){ local v=1; unset v; print "[${v-unset}]"; v=2; local -x L=5; env | grep "^L="; typeset -x T=9; typeset Y=3; }; v=0; f; print $v "[${L-unset}]" "[${T-unset}]" "[${Y-unset}]"') == '[unset]\nL=5\n0 [unset] [9] [unset]\n'
assert program("x='a b'; typeset x; export Z; print \"[${Z-unset}]\"; Z=4; env | grep '^Z='") == "x='a b'\n[]\nZ=4\n"
assert program('cd /; cd ./missing-rlsh-dir || cd -; print "$PWD $OLDPWD"') == os.getcwd()+' /\n'
program('unset OLDPWD; cd -',1)
assert program('chpwd(){ print unexpected; }; cd ./missing-rlsh-dir',1) == ''
assert program('chpwd_functions=("touch injected" /bin/ls); cd .') == ''
assert not Path('injected').exists()
# Failure handling is part of the contract for noninteractive agent commands.
for command in ['false', 'true && false', 'false || false', '{ false; print bad; }',
                'if true; then false; fi', 'for x in a b; do false; done', '(false; print bad)']:
    assert program(f'set -e; {command}; print unsafe\nprint unsafe', 1) == ''
assert program('set -eo pipefail; false | true; print unsafe', 1) == ''
assert program('set -eu; unset MISSING; print "$MISSING"; print unsafe', 1) == ''
assert program('set -eu; print safe') == 'safe\n'
assert program('set -eX; print unsafe', 1) == ''
assert program('set -e; ! true; false && print no; false || print ok; if false; then print no; fi; while false; do print no; done; print end') == 'ok\nend\n'
assert program('set -o errexit; { false; print yes; } && print ok; set +e; false; print end') == 'yes\nok\nend\n'
assert program('set -e; (exit 13); print unsafe', 13) == ''
assert program('X=outer; (X=inner; cd /; print "$X $PWD"); print "$X"; { X=shared; }; print "$X"') == 'inner /\nouter\nshared\n'
assert program('PATH=/rlsh/no/such/bin cat /dev/null || print "$?"; cat /dev/null') == '127\n'
with tempfile.TemporaryDirectory(dir=os.getcwd()) as local:
    local = Path(local)
    (local/'check-path').symlink_to('/bin/echo')
    assert program(f'PATH="{local}" check-path hello') == 'hello\n'
    assert program(f'cd "{local}"; PATH=.:/bin check-path unsafe', 127) == ''
    # A launcher can supply a stale but valid PWD when it specifies cwd.
    result = subprocess.run([binary, '-c', 'print check-*'], cwd=local,
                            capture_output=True, check=True, timeout=10)
    assert result.stdout == b'check-path\n', result
program('set -o pipefail; false | true',1)
program("set -o pipefail; false | sh -c 'exit 9' | true",9)
assert program('set -o pipefail; false | true || print failed; set +o pipefail; false | true && print default')=='failed\ndefault\n'
program('set -o pipefail; true | true')
assert program('false | true; print "$? $PIPESTATUS"; set -o pipefail; false | true || print "$? $PIPESTATUS"') == '0 1 0\n1 1 0\n'
assert program('true | false\nprint "$PIPESTATUS"\nprint "$PIPESTATUS"') == '0 1\n0\n'
assert program('unset N; V=; print "${N-default}:${V-default}:${V:-default}"; V=value; print "$V"; unset V; print "${V-back}"') == 'default::default\nvalue\nback\n'
assert program('N=old; N=first N=second T=$N sh -c \'echo "$N $T $1"\' sh "$N"; print "$N"') == 'second second old\nold\n'
program("exit 23", 23)
program('sleep 0.02 & p=$!; ((p > 0)) && wait "$p"', 0)
program('sh -c "exit 7" & wait $!', 7)
program('wait -1', 127)
assert program("print abc >x; print def >>x; cat <x | tr a-z A-Z") == 'ABC\nDEF\n'
program("goal trial 'measure pipeline'\n:one false | true")
packet = json.loads(program("goal trial\nwork packet 'inspect results'").splitlines()[-1])
assert '1,0' in json.dumps(packet), packet
# Each invocation starts a new process. A decision needs specific evidence.
program("goal status 'both stages healthy'\n:retry false | true\nwork next 'check both'")
assert 'next check both' in program('goal status\nwork status')
handoff=json.loads(program('goal status\nwork packet').splitlines()[-1])
assert handoff['next']=='check both' and 'false | true' not in str(handoff)
program("goal status\nwork stop done wrong retry",1)
program("goal status\n:retry sleep 0.02 | true")
ids=re.findall(r'@[a-f0-9]{16}',program('goal status\nbrief'))
assert len(ids)==2 and ids[0]!=ids[1]
program("goal status\nwork stop done ambiguous retry",1)
program("goal status\nwork stop done wrong "+ids[0],1)
program("goal status\nbudget 5s\nwork stop done 'two stages passed' "+ids[1])
view=program("goal status\nbudget 1ms\nwork status")
assert "latest retry "+ids[1]+" · over" in view and "reason two stages passed" in view
assert "evidence retry "+ids[1]+" · passed · decision budget 5000 ms" in view
program('goal status\n:skip touch refused',1)
assert not Path('refused').exists()
program('goal status\nwork next later',1)
records=sorted(Path('.local/state/relay-shell/status.runs').glob('*.json'))
assert len(records)==2
records[-1].write_bytes(records[-1].read_bytes()+b' ')
program('goal status\nwork status',1)
program("goal status\nwork reopen\n:ok true\nwork stop blocked 'pending review'")
assert 'blocked' in program('goal status\nwork status')
program('goal status\nwork reopen\nwork stop stopped cancelled')
assert 'stopped' in program('goal status\nwork status')
Path("script").write_text("print SCRIPT\n")
assert subprocess.check_output([binary,"run","script"]) == b"SCRIPT\n"
# A block must be parsed completely before any branch is run.
assert program("""if false; then
 touch wrong
elif true; then
 for v in 'a b' '' '$(touch injected)'; do
  if test -n "$v"; then print "<$v>"; else print empty; fi
 done
else
 touch wrong
fi
print "last:$v"
""") == "<a b>\nempty\n<$(touch injected)>\nlast:$(touch injected)\n"
assert not Path('wrong').exists() and not Path('injected').exists()
for src in ["if true; then\ntouch wrong", "for x in a; do\ntouch wrong", "if ; then\ntouch wrong\nfi", "print hi; if true; then\ntouch wrong"]:
    p = subprocess.run([binary, '-c', src], capture_output=True, timeout=5)
    assert p.returncode and not p.stdout and not Path("wrong").exists(), (src,p)
assert program("if false; then false; fi\nprint $?\nfor a in; do false; done\nprint $?") == '0\n0\n'
assert program("if ! false; then print yes; else print no; fi") == 'yes\n'
assert program('set -o pipefail; if false | true; then print no; else print "$? $PIPESTATUS"; fi') == '1 1 0\n'
assert program('for a in one two; do print "$a"; exit 19; done; print no',19)=='one\n'
assert program("""x=start
while test -n "$x"; do
 print "$x"
 x=
 false
done
print "$?"
until test -n "$x"; do x=ready; done
print "$x"
while false; do touch wrong; done
print "$?"
until true; do touch wrong; done
print "$?"
""") == 'start\n1\nready\n0\n0\n'
assert program('for a in one two; do for b in a b; do print "$a$b"; if true; then continue 2 && touch wrong; fi; touch wrong; done; touch wrong; done; print OK') == 'onea\ntwoa\nOK\n'
assert program('while true; do for x in one two; do print "$x"; ! break 2 || touch wrong; done; touch wrong; done; print OK') == 'one\nOK\n'
assert program('for a in x y; do until false; do print "$a"; break; touch wrong; done; print next; done') == 'x\nnext\ny\nnext\n'
assert program('while break; do touch wrong; done; print OK') == 'OK\n'
assert program('while true; do exit 23; done; touch wrong',23) == ''
assert program('set -o pipefail; x=1; while test -n "$x"; do x=; false | true; done; print "$? $PIPESTATUS"') == '1 1 0\n'
assert program("while true; do /bin/sh -c 'kill -INT $$'; touch wrong; done\ntouch wrong",130) == ''
assert program("/bin/sh -c 'kill -INT $$' | cat\ntouch wrong",130) == ''
assert program("/bin/sh -c 'exit 130'\nprint $?") == '130\n'
assert program('until false; do print ok; break; touch wrong; done & wait $!') == 'ok\n'
for src in ['break','continue','for x in a; do continue 2; done','for x in a; do break 0; done',
            'for x in a; do break junk; done','for x in a; do continue 1 2; done',
            'while ; do touch wrong; done','until false; do done','while true; do touch wrong']:
    program(src, 1)
assert not Path("wrong").exists()
assert program('v=one; while [[ $v == one ]]; do print yes; v=two; done >loop; cat loop; print $v') == 'yes\ntwo\n'
assert program("python3 -c 'print(42 * \"a\" * 10000)' >a >b; cmp a b") == ''
assert Path('a').read_bytes() == b'a'*420000 + b'\n'
assert program('print test >one >two | read x; print "$x"; cat one two') == 'test\ntest\ntest\n'
# No reader remains. Keep stdin open to detect a stalled input copier.
for cmd in ['true', 'command true']:
    with subprocess.Popen([binary,'-fc',cmd+' <&0 </dev/null; print done'],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.PIPE) as idle:
        try:
            assert idle.wait(timeout=5)==0 and idle.stdout.read()==b'done\n'
        except subprocess.TimeoutExpired:
            idle.kill()
            raise
assert program('print test >before >missing-dir/failed', 1) == ''
assert program('bind n:int 3; for n in bad; do print no; done || print "$n"')=='3\n'
assert program('print "two\nlines" |\ncat') == 'two\nlines\n'
assert program('for v in "$@"; do print no; done') == ''
assert subprocess.check_output([binary,'native'],input=b'if true; then\nprint streamed\nfi\nprint next\n',timeout=5)==b'streamed\nnext\n'
Path("args.rlsh").write_text('print "$0:$#:$1"\nfor arg; do print "<$arg>"; done\nprint "$(print "$2")"\n')
assert subprocess.check_output([binary,'run','args.rlsh','two words','$(touch injected)',''],timeout=5)==b'args.rlsh:3:two words\n<two words>\n<$(touch injected)>\n<>\n$(touch injected)\n'
assert not Path("injected").exists()
assert subprocess.check_output([binary,'-c','for v in "$@"; do print "<$v>"; done','name','','x y'],timeout=5)==b'<>\n<x y>\n'
stream = subprocess.run([binary],input=b'bind n:int 7\nprint "$n"\nexit 19\n',capture_output=True,timeout=5,env=dict(os.environ,PATH='/nonexistent'))
assert (stream.stdout,stream.stderr,stream.returncode)==(b'7\n',b'',19),stream
assert program('PS1=test; print $PROMPT/$prompt; PROMPT=ok; f(){ local PS1=abc; print $PS1:$PROMPT:$prompt; }; f; print $PS1:$PROMPT:$prompt') == 'test/test\nabc:abc:abc\nok:ok:ok\n'
assert program('PS2=test; print $PROMPT2; PROMPT2=next; print $PS2') == 'test\nnext\n'
pid,fd=pty.fork()
if pid==0:
    import fcntl, struct
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack('HHHH',24,120,0,0))
    os.execv(binary,[binary])
def read(pattern):
    b = b''
    end = time.monotonic()+7
    while True:
        assert select.select([fd],[],[],max(0,end-time.monotonic()))[0], (pattern,b[-350:])
        block = os.read(fd,4096)
        assert block,(os.waitpid(pid,0),b[-300:])
        b += block
        # Match visible terminal text. test_events.py checks the OSC stream.
        b_visible = re.sub(rb'\x1b\](?:7|133);[^\x07]*\x07', b'', b)
        plain = re.sub(rb'\x1b\[[0-9;?]*[a-zA-Z]',b'',b_visible).replace(b' \x08',b'').replace(b'\x08',b'').replace(b'\r',b'')
        if re.search(pattern,plain):
            return plain
def send(s):
    time.sleep(.12)  # let readline re-enter raw mode after painting the prompt
    os.write(fd,s.encode())
def send_read(s, *, silent=False, keys=False):
    # The preceding print can finish before read has configured the slave.
    # Check the actual mode before supplying input, even on a busy host.
    mask = termios.ECHO | termios.ICANON
    expected = (0 if silent else termios.ECHO) | (0 if keys else termios.ICANON)
    deadline = time.monotonic()+7
    while (actual := termios.tcgetattr(fd)[3] & mask) != expected:
        assert time.monotonic() < deadline, ('read mode', actual, expected)
        time.sleep(.01)
    os.write(fd,s.encode())
def line(s,pattern):
    send(s+'\r')
    return read(pattern+rb'.*?\nrlsh [^\n]+ > ')
read(rb'rlsh [^\n]+ > ')
line('print READY',rb'\nREADY')
# Observe the slave with stty outside readline's temporary raw mode.
line('stty -g >tty0; ttyctl -f; ttyctl',rb'\ntty is frozen')
line('stty erase ^B; stty -g >tty1; print CHANGED',rb'\nCHANGED')
line('stty -g >tty2; ttyctl -u; ttyctl',rb'\ntty is not frozen')
line('stty erase ^B; print UNFROZEN',rb'\nUNFROZEN')
line('stty -g >tty3; stty "$(cat tty0)"; print RESTORED',rb'\nRESTORED')
tty0,tty1,tty2,tty3 = [open('tty'+str(i),'rb').read() for i in range(4)]
assert tty0 and tty1 and tty0 != tty1 and tty0 == tty2 and tty1 == tty3, (tty0,tty1,tty2,tty3)
send('print QUIET; read -rs x; print "length:${#x}"\r')
read(rb'\nQUIET\n')
send_read('quiet-value\r', silent=True)
data=read(rb'length:11\nrlsh [^\n]+ > ')
assert b'quiet-value' not in data, data
send('print QUIETEOF; read -s; print "end:$?"\r')
read(rb'\nQUIETEOF\n')
send_read('\x04', silent=True)
read(rb'end:1\nrlsh [^\n]+ > ')
send('print QUIETSTOP; read -s; touch wrong\r')
read(rb'\nQUIETSTOP\n')
send_read('\x03', silent=True)
read(rb'rlsh [^\n]+ !130 > ')
assert not Path("wrong").exists()
line('print "$? QUIET-RESET"',rb'\n130 QUIET-RESET')
send('print KEYS; read -sk2 x <<< ignored; print "got:$x"\r')
read(rb'\nKEYS\n')
send_read('xy', silent=True, keys=True)
data=read(rb'got:xy\nrlsh [^\n]+ > ')
# The random directory in the following prompt can itself contain xy.
assert data.rpartition(b'\nrlsh ')[0].count(b'xy') == 1, data
send('print CANCEL; read -k; touch wrong\r')
read(rb'\nCANCEL\n')
send_read('\x03', keys=True)
read(rb'rlsh [^\n]+ !130 > ')
assert not Path("wrong").exists()
line('print "$? KEYS-RESET"',rb'\n130 KEYS-RESET')
send('if true; then\r')
read(rb'\.\.\. > ')
send('print BLOCK\r')
read(rb'\.\.\. > ')
line('fi',rb'\nBLOCK')
send('if true; then\r')
read(rb'\.\.\. > ')
send('\x03')
read(rb'rlsh [^\n]+ !130 > ')
line("print RESET",rb"\nRESET")
send('for x in one two; do print START; sleep 15; touch wrong; done\r')
read(rb"\nSTART\n")
time.sleep(.35)
send('\x03')
read(rb'rlsh [^\n]+ !130 > ')
assert not Path("wrong").exists()
send('print SPIN; while true; do true; done; touch wrong\r')
read(rb"\nSPIN\n")
send('\x03')
read(rb'rlsh [^\n]+ !130 > ')
assert not Path("wrong").exists()
line('print "$? RECOVERED"',rb'\n130 RECOVERED')
# Real PATH entries such as prism can make pri ambiguous. Control exactly
# which commands compete, and exercise an executable after a pipe as well.
Path('tab-bin').mkdir()
Path('tab-bin/rlsh-tab-cat').symlink_to('/bin/cat')
line('saved_path="$PATH"; PATH="$PWD/tab-bin"; print TABREADY',rb'\nTABREADY')
send('pri\t')
line(' HELLO',rb'\nHELLO')
send('/bin/echo PIPED | rlsh-tab-\t')
line('',rb'\nPIPED')
Path('space file').write_text('FILEOK\n')
send('rlsh-tab-cat spa\t')
line('',rb'\nFILEOK')
line('PATH="$saved_path"; print RESTORED',rb'\nRESTORED')
send('sleep 30 | cat\r')
time.sleep(.35)
send('\x1a')
read(rb'stopped .*?\nrlsh [^\n]+ > ')
send('bg\r')
read(rb'\nrlsh [^\n]+ > ')
line('jobs',rb'\[\d+\]  \+ running    sleep 30 \| \n       running    cat')
send('fg\r')
time.sleep(.35)
send('\x03')
read(rb'rlsh [^\n]+ !130 > ')
line('print OK',rb'\nOK')
line('sleep 3 | cat & kill -0 %% && kill -TERM %?cat; wait %%; print group=$?',rb'\ngroup=143')
line('sleep .25 & disown; wait $!; print detached=$?',rb'\ndetached=127')
# Prompt reaping, bare wait and job-spec waits all preserve a PID status.
line("sh -c 'exit 7' &",rb'\[\d+\] running')
line("sleep 0.1; print REAP",rb'\nREAP(?:\n\[\d+\] done [^\n]*)?')
line('wait $!; print "reaped=$?"',rb'\nreaped=7')
line('wait $!; print "consumed=$?"',rb'\nconsumed=127')
line("sh -c 'exit 8' & wait; wait $!; print bare=$?",rb'\nbare=8')
line("sh -c 'exit 9' & wait %%; wait $!; print spec=$?",rb'\nspec=9')
line('precmd(){ print "prompt-status=$?"; }',rb'\nprompt-status=0')
line('preexec(){ print -r -- "exec:$#:$1"; }',rb'\nprompt-status=0')
line('false',rb'\nexec:3:false\nprompt-status=1')
line('print "$?"',rb'\nexec:3:print "\$\?"\n1\nprompt-status=0')
line('zshexit(){ print "exit-status=$?"; }',rb'\nprompt-status=0')
send('exit 0\r')
read(rb'\nexit-status=0\n')
while select.select([fd],[],[],5)[0]:
    try:
        if not os.read(fd,4096): break
    except OSError as e:
        if e.errno != errno.EIO: raise
        break
else: raise AssertionError("exit timeout")
assert os.waitpid(pid,0)[1]==0
os.close(fd)
print("native script, journal, PTY, completion, stop/resume and interrupt passed")

# Each invocation starts a new process. A plan uses the saved argv once.
def bounded_trial(name,permanent):
    Path("actual").write_text("wrong\n")
    Path("expected").write_text("ready\n")
    plan=dict(owner="operator", cwd=os.getcwd(), attempts=2, seconds=15,
              progress="actual", check=["/usr/bin/grep","-qx","ready","actual"],
              correct=["/bin/cp","expected","actual"],
              confirm=["/usr/bin/cmp","-s","expected","actual"])
    if permanent:
        plan["correct"]=["/bin/sh","-c","echo retry >> actual"]
    Path("plan.json").write_text(json.dumps(plan))
    goal="goal "+name+"\n"
    preview=program("goal "+name+" 'Test contents'\nwork plan plan.json")
    digest=re.search(r"· ([0-9a-f]{64})\n",preview).group(1)
    Path("plan.json").write_text("{}")
    start=goal+"work advance "+digest
    program(start,1 if permanent else 0)
    state=program(goal+"work limits")
    if permanent:
        assert "attempt limit · 0 corrections left" in state and state.count("correct exit 0")==2,state
        expected="wrong\nretry\nretry\n"
    else:
        assert "confirmed · 1 corrections left" in state and "confirm exit 0" in state,state
        assert state.index("check exit 1")<state.index("correct exit 0")<state.index("check exit 0")<state.index("confirm exit 0")
        expected="ready\n"
    program(start,1)
    assert program(goal+"work limits")==state and Path("actual").read_text()==expected

bounded_trial("bounded-success",False)
bounded_trial("bounded-failure",True)
print("bounded runs and restart passed")

with tempfile.TemporaryDirectory() as h:
    p=subprocess.run([binary,'-c','/bin/echo keep > "$TMPDIR/result"; false'],env=dict(os.environ,HOME=h))
    assert p.returncode==1
    items=json.loads(subprocess.check_output([binary,'leftovers','--json'],env=dict(os.environ,HOME=h)))['items']
    scratch=[i for i in items if i['kind']=='scratch']
    assert len(scratch)==1 and (Path(scratch[0]['path'])/'result').read_text().strip()=='keep'

Path('existing').write_text('nonempty')
program(':> existing')
assert Path('existing').stat().st_size==0
program("goal concurrent 'Keep admitted work'")
def journal(*args,ok=True):
    p=subprocess.run([binary,*args],input='true',text=True,capture_output=True,timeout=5)
    assert (p.returncode==0)==ok,(args,p)
    return p.stdout.strip()
ref=journal('begin','concurrent')
journal('stop','concurrent','blocked','waiting')
journal('begin','concurrent',ok=False)
record=['record','concurrent','late',os.getcwd(),'0','0','1']
journal(*record,'rlsh-'+'0'*32,ok=False)
journal(*record,ok=False)
journal(*record,ref)
journal(*record,ref,ok=False)
assert json.loads(journal('json','concurrent'))['label']=='late'
