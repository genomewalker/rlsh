import errno, os, sys, pty, select, time, tempfile, re, json, subprocess
from pathlib import Path
binary = os.path.abspath(sys.argv[1])
temp = tempfile.TemporaryDirectory()
os.environ.update(HOME=temp.name, TERM='xterm-256color')
os.chdir(temp.name)
os.environ["PWD"]=os.getcwd()
prompt=b'\x1b[?2004h'
def read(marker=prompt):
    buf=b''
    until=time.monotonic()+15
    while marker not in buf:
        if not select.select([fd],[],[],max(0,until-time.monotonic()))[0]:
            raise AssertionError(('timeout',buf[-600:]))
        block=os.read(fd,4096)
        assert block,buf[-500:]
        buf+=block
    return buf
def send(s):
    os.write(fd,s.encode())
def line(s,expected=None):
    send(s+'\r')
    data=read().split(b'\x1b[?2004l')[-1].decode().replace('\r','')
    if expected is not None:
        assert expected in data,(s,expected,data)
    return data
def start():
    global fd,pid
    pid,fd=pty.fork()
    if pid==0:
        os.execv(binary,[binary,'zsh'])
    data=read()
    assert b'Relay Shell' in data and b'error' not in data,data
def stop():
    send('exit 0\r')
    # Drain output while Zsh restores the terminal (TCSADRAIN).
    buf=b""
    while True:
        assert select.select([fd],[],[],5)[0],buf[-500:]
        try:
            block=os.read(fd,4096)
        except OSError as e:
            if e.errno == errno.EIO: break  # Linux PTY slave closed
            raise
        if not block: break
        buf+=block
    assert os.waitpid(pid,0)[1]==0
    os.close(fd)
profile=Path('.config/relay/rlsh.zsh')
profile.parent.mkdir(parents=True)
profile.write_text("alias greet='print HELLO'\nexport CONDA_DEFAULT_ENV='literal%F{1}'\n")
profile.chmod(0o600)
os.environ.pop('RLSH_NO_PROFILE',None)
start()
line('print -r -- "$TMPDIR" > scratch-path && print keep > "$TMPDIR/result" && false')
scratch=Path(Path('scratch-path').read_text().strip())
assert scratch.parent == Path(temp.name)/'.local/state/relay-scratch',scratch
assert (scratch/'result').read_text().strip()=='keep'
line('print -r -- "$TMPDIR" > scratch-next')
assert not Path(Path('scratch-next').read_text().strip()).exists()
line('greet','HELLO')
line('work manual | head -1','Relay Shell')
out=line("mkdir 'x%F{1}'; cd 'x%F{1}'",'env:literal%F{1}')
assert 'x%F{1}' in out,out
line("cd ..")
assert '/sub\x07' in line('v=live; mkdir sub; cd sub','\x1b]7;file://')
line('goal ../escape unsafe','use a goal name')
line('goal example "a test"')
line('goal example overwrite','different intent')
line('goal -')
line('print $v:$PWD','live:'+os.getcwd()+'/sub')
assert 'goal:speed' in line('goal speed "Test timing"','Test timing')
line(':first sleep 0.12; print $v | tr a-z A-Z','LIVE')
line(':second false | cat','partial')
line("work next 'verify first'",'next verify first')
line("work stop done accepted first",'evidence first')
send(':skip touch refused\r')
read(b'Attempt refused')
send('\x03')
read()
assert not Path('sub/refused').exists()
line('work reopen','active')
assert '\x1b]133;D;1\x07' in line(':bad false','failed')
line('budget 50ms','over')
line('budget 0','passed')
line('compare','vs first')
line('brief | grep "exit 1"','exit 1')
line("work packet 'check status' > packet")
packet=json.loads(Path('sub/packet').read_text())
assert packet['attempts']==3 and packet['recent'][1]['verdict']=='partial'
assert 'command' not in packet['recent'][0]
import hashlib
raw=Path('sub/packet').read_bytes().strip()
key='rlsh-'+hashlib.sha256(raw).hexdigest()[:32]
cache=Path('.local/state/relay-shell/saved')
cache.mkdir(mode=0o700)
(cache/key).write_bytes(raw)
line('goal -')
line('work resume rlsh-\t','goal:speed')
# Relay's own completion does not initialize the whole Zsh completion system.
assert not list(cache.parent.glob('compdump-*'))
line('work inspect '+key,'check status')
line('work json > runs')
if Path(binary).with_name("relay-sh").exists():
    line(', fi\t| cou\t','count')
    line(', files | where name == runs | save base','saved base')
    line('work json | flow --json \'json - | count\'','"count":3')
    line(', from base | check bytes > 0 | save checked','saved checked')
    line(', diff base checked name','0 rows')
    line(', files | where name == "$(touch INJECTED)"','0 rows')
    line(", files | where name == 'x'; touch INJECTED", 'malformed')
    line(', files | where name == "\x60touch INJECTED\x60"','0 rows')
    line('  , files | where name == "$(touch INJECTED)"','0 rows')
    line(',files | where name == "$(touch INJECTED)"','0 rows')
    line(', files | where name == "$(touch INJECTED)"\t','0 rows')
    assert not Path('sub/INJECTED').exists()
    print('structured prompt, pipes, persistence and literal substitution checks passed')
runs=[json.loads(s) for s in Path('sub/runs').read_text().splitlines()]
assert [r['verdict'] for r in runs]==['passed','partial','failed'],runs
assert runs[1]['pipeline']=='1,0' and runs[1]['command']=='false | cat',runs
assert runs[0]['elapsed_ms']>=100,runs
print('state, named commands, pipes, timing, JSON and updated verdicts passed')
# Announce readiness from the foreground job itself. The shell's "running"
# message can precede the terminal foreground process group change.
line('sleep 30 &')
line('jobs','running')
send('fg\r')
read(b'running')
deadline=time.monotonic()+3
while os.tcgetpgrp(fd)==pid:
    assert time.monotonic()<deadline
    time.sleep(.01)
send('\x03')
read()
line('print $v','live')
print('jobs, fg, Ctrl-C passed')
line('print suggestion-ok','suggestion-ok')
line('print sugg\x1b[C','suggestion-ok')
line('work bri\t | grep "exit 1"','exit 1')
print('inline suggestion and Tab passed')
line(':review print safe >> proof')
line('again rev\t')
assert not Path('proof').exists()
assert Path('sub/proof').read_text()=='safe\n'
send('\x03')
read()
stop()
profile.chmod(0o666)
start()
line('(( ! $+aliases[greet] )) && print skipped','skipped')
line('goal spe\t','Test timing')
line('compare','review')
line('again review','change there first')
line('cd sub')
line('again review')
send('\r')
read()
assert Path('sub/proof').read_text()=='safe\nsafe\n'
line('work json | wc -l','5')
line('print plain-command')
line('work json | wc -l','5')
if Path(binary).with_name('relay-sh').exists():
    # Follow the documented tour, including the query that joins both tools.
    line('tourdir=$(mktemp -d "$HOME/dir.XXXXXX"); cd "$tourdir"')
    line("print hello > small; print 'a longer line of text' > large")
    line("goal tour 'Compare two ways to process files'")
    line(':base sleep 0.2; wc -c small large','passed')
    line(':fast wc -c small large','passed')
    line('budget 100ms','over')
    line('budget 1s','passed')
    line('budget 0')
    line(':pipe false | cat','partial')
    line(', files | sort bytes desc | save tour_all','saved tour_all')
    line(', from tour_all | where bytes > 10 | check bytes > 10 | save tour_big','saved tour_big')
    line(', diff tour_all tour_big name','small')
    line(', history | take 2','tour_big')
    line("work json | flow 'json - | where exit == 0 | select label verdict'",'partial')
    line('cd ~')
    print('manual walkthrough passed')
stop()
print('restart, completion, recall, directory guard and explicit replay passed')

start()
for name in ['no-goal','selected']:
    if name=='selected':
        line("goal multiline 'Protect continuation input'")
    Path(name).write_text('must be truncated')
    line(':> '+name)
    assert Path(name).read_bytes()==b''
line("cat > body <<'EOF'")
line(', files')
line(':literal text')
line('EOF')
assert Path('body').read_bytes()==b', files\n:literal text\n'
line(':loop for i in a b; do')
line('print "$i"')
line('done','passed')
line('work json > multiline.jsonl')
runs=[json.loads(s) for s in Path('multiline.jsonl').read_text().splitlines()]
assert [r['label'] for r in runs]==['loop'],runs
Path('types.json').write_text('[{"ok":"true"},{"ok":true},{"ok":"·"},{}]')
table=line("flow 'json types.json'",'"true"')
assert '"·"' in table and re.search(r'\ntrue\s',table),table
stop()
