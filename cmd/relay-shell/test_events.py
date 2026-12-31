"""Check the native prompt protocol independently of visible text."""
import errno, os, pty, re, select, socket, sys, tempfile, time
from pathlib import Path

binary = os.path.abspath(sys.argv[1])
A, B, C, P = b'133;A;cl=line', b'133;B', b'133;C', b'133;P;k=s'
end = b'\x1b]133;B\a'

def check(command, expected, marker=end):
    if command:
        os.write(fd, command)
    data = b''
    deadline = time.monotonic() + 8
    while marker not in data:
        assert select.select([fd], [], [], max(0, deadline-time.monotonic()))[0], data[-350:]
        block = os.read(fd, 8192)
        assert block, data[-350:]
        data += block
    events = re.findall(rb'\x1b\]([^\a]*)\a', data)
    assert events == expected, (events, expected, data[-260:])
    return data

with tempfile.TemporaryDirectory() as tmp:
    os.chdir(tmp)
    Path('a %20?#').mkdir()
    Path('bad\a').mkdir()
    cwd = b'7;file://' + socket.gethostname().encode() + os.getcwdb()
    for term in ('xterm-256color', 'dumb'):
        pid, fd = pty.fork()
        if pid == 0:
            os.execve(binary, [binary], dict(HOME=tmp, TERM=term, PATH='/usr/bin:/bin',
                                             PWD=os.getcwd(), RLSH_NO_PROFILE='1'))
        try:
            if term == 'dumb':
                check(b'', [], b' > ')
                # Walk back past exit into the preceding shell's saved history.
                data = check(b'\x10\x10\r', [], b'previous-session\r\n')
                assert b'\r\nprevious-session\r\n' in data, data[-350:]
            else:
                check(b'', [cwd,A,B])
                check(b'false\r', [C,b'133;D;1',cwd,A,B])
                check(b'\r', [cwd,A,B])
                check(b'if true; then\r', [P,B])
                check(b'\x03', [cwd,A,B])
                check(b'if true; then\r', [P,B])
                data = check(b'print READY; fi\r', [C,b'133;D;0',cwd,A,B])
                assert b'133;C\aREADY' in data, data[-220:]
                check(b"cd 'a %20?#'\r", [C,b'133;D;0',cwd+b'/a%20%2520%3F%23',A,B])
                check(b"cd ../bad*\r", [C,b'133;D;0',A,B])
                check(b'cd ..\r', [C,b'133;D;0',cwd,A,B])
                ok = [C,b'133;D;0',cwd,A,B]
                check(b"bindkey '^Xb' backward-char; bindkey -s '^Xq' 'print MACRO^M'\r", ok)
                assert b'133;C\aMACRO\r' in check(b'\x18q', ok)
                assert b'133;C\aABC\r' in check(b'print AC\x18bB\r', ok)
                check(b"zle -A .backward-char left; bindkey '^Xb' left\r", ok)
                assert b'133;C\aDEF\r' in check(b'print DF\x18bE\r', ok)
                check(b"f(){ seen=$?:$WIDGET:$WIDGETFUNC:$KEYMAP:$CURSOR:$RBUFFER; LBUFFER+=B; }; zle -N demo f; bindkey '^Xf' demo\r", ok)
                check(b"export BUFFER=outer; CURSOR=old; false\r", [C,b'133;D;1',cwd,A,B])
                data = check(b'print AC\x02\x18f$?\r', ok)
                assert b'133;C\aAB1C\r' in data, data[-350:]
                data = check(b'print $seen $BUFFER $CURSOR\r', ok)
                assert b'133;C\a1:demo:f:main:7:C outer old\r' in data, data[-350:]
                data = check('print éC\x02\x18f\x18f\x04!\r'.encode(), ok)
                assert '133;C\aéBB!\r'.encode() in data, data[-350:]
                check(b'print skip\x18f\x03', [cwd,A,B])
                check(b"m(){ (( CURSOR -= 1 )); LBUFFER+=X; }; zle -N demo m\r", ok)
                data = check(b'print AZ\x18f\r', ok)
                assert b'133;C\aAXZ\r' in data, data[-350:]
                check(b"insert_dir() { LBUFFER+=${(q)PWD}; }; zle -N demo insert_dir\r", ok)
                data = check(b'print -r -- \x18f\r', ok)
                assert b'133;C\a'+os.getcwdb()+b'\r' in data, data[-350:]
                check(b"cd 'a %20?#'\r", [C,b'133;D;0',cwd+b'/a%20%2520%3F%23',A,B])
                data = check(b'print -r -- \x18f\r', [C,b'133;D;0',cwd+b'/a%20%2520%3F%23',A,B])
                assert b'133;C\a'+os.getcwdb()+b'/a %20?#\r' in data, data[-350:]
                check(b'cd ..\r', ok)
                check(b"shadow(){ local BUFFER=hidden; LBUFFER+=X; }; zle -N demo shadow\r", ok)
                data = check(b'print A\x18f\r', ok)
                assert b'133;C\aAX\r' in data, data[-350:]
                check(b"h(){ zle send-break; }; zle -N demo h\r", ok)
                check(b'print skip\x18f', [cwd,A,B])
                check(b"g(){ zle && BUFFER='print done'; CURSOR=999; zle backward-char; RBUFFER='E'; zle accept-line; }; zle -N demo g\r", ok)
                data = check(b'$(touch widget-bad)\x18f', ok)
                assert b'133;C\adonE\r' in data and not Path('widget-bad').exists(), data[-350:]
                check(b"val=''; vared val\r\x04abc\r", ok)
                data = check(b'print $val\r', ok)
                assert b'133;C\aabc\r' in data, data[-350:]
                check(b"val=base; vared -h val\r\x10\x15private-edit\r", ok)
                data = check(b"print $val\r", ok)
                assert b'133;C\aprivate-edit\r' in data, data[-350:]
                data = check(b"\x10", [], b"print $val")
                check(b"\x03", [cwd,A,B])
                check(b"val=base; vared -p EDIT val\r\x02!\r", ok)
                data = check(b'print $val\r', ok)
                assert b'133;C\abas!e\r' in data, data[-350:]
                check(b"vared -p EDIT val; val=bad\r\x03", [C,b'133;D;130',cwd,A,B])
                data = check(b'print $? $val\r', ok)
                assert b'133;C\a130 bas!e\r' in data, data[-350:]
                check(b"ctx(){ LBUFFER+=$CONTEXT; }; zle -N demo ctx; vared -cp EDIT xxx\r\x18f\r", ok)
                data = check(b'print $xxx\r', ok)
                assert b'133;C\avared\r' in data, data[-350:]
                check(b"vared -cp EDIT value\r$(touch vared-bad)\r", ok)
                data = check(b'print -r -- "$value"\r', ok)
                assert b'133;C\a$(touch vared-bad)\r' in data and not Path("vared-bad").exists(), data[-350:]
                check(b"arr=(a 'b c' 'd\\f'); vared arr\r x\\ y z\\q  \r", ok)
                data = check(b'print -rl -- "$arr[@]"\r', ok)
                assert b'133;C\aa\r\nb c\r\nd\\f\r\nx y\r\nz\\q\r' in data, data[-350:]
                check(b"vared 'arr[-1]'\r!\r", ok)
                assert b'133;C\az\\q!\r' in check(b"print -r -- $arr[5]\r", ok)
                check(b"vared -cA colors\rsky pale\\ blue sky deep\\ blue\r", ok)
                check(b"vared 'colors[sky]'\r!\r", ok)
                data = check(b"vared colors\r orphan\r", [C,b'133;D;1',cwd,A,B])
                assert b'bad set of key/value pairs' in data, data[-350:]
                assert b'133;C\adeep blue!\r' in check(b'print $colors[sky]\r', ok)
                check(b"vared -ca colors\r\x03", [C,b'133;D;130',cwd,A,B])
                assert b'133;C\adeep blue!\r' in check(b'print $colors[sky]\r', ok)
                check(b"vared 'val[2]'\r++\r", ok)
                assert b'133;C\aba++s!e\r' in check(b'print $val\r', ok)
                check(b"IFS=:; vared -ca parts\ra\\:b::c:\r", ok)
                data = check(b'unset IFS; print -rl -- "$parts[@]"\r', ok)
                assert b'133;C\aa:b\r\n\r\nc\r\n\r' in data, data[-350:]
                check(b"vared 'arr[$(touch index-bad)]'\r", [C,b'133;D;1',cwd,A,B])
                assert not Path('index-bad').exists()
                check(b"zle -D demo; unset BUFFER CURSOR\r", ok)
                check(b"zle -D left\r", ok)
                assert b'133;C\aDFE\r' in check(b'print DF\x18bE\r', ok)
                check(b"bindkey -r '^Xq'; bindkey -s '^Xl' '^Xl'\r", ok)
                assert b'133;C\aYES\r' in check(b'print Y\x18qES\r', ok)
                check(b'print NEVER\x18l', [cwd,A,B])
                check(b"bindkey -d; bindkey -v\r", ok)
                assert b'133;C\aAB\r' in check(b'print ACB\x1bhxi\r', ok)
                check(b"bindkey -e\r", ok)
                data = check(b"PROMPT='%F{red}test:%?%f $(touch badcmd)> '; PS2='more> '; false\r",
                             [C,b'133;D;1',cwd,A,B])
                assert b'\x1b[31mtest:1\x1b[39m $(touch badcmd)> '+end in data, data[-250:]
                assert b'more> '+end in check(b'if true; then\r', [P,B])
                check(b':; fi\r', [C,b'133;D;0',cwd,A,B])
                data = check(b"PS1='%1/ > '; cd bad*\r", [C,b'133;D;0',A,B])
                assert b'bad  > '+end in data, data[-250:]
                assert not Path(tmp,'badcmd').exists() and not Path('badcmd').exists()
                check(b"print previous-''session\r", [C,b'133;D;0',A,B])
            os.write(fd, b'exit 7\r')
            tail = b''
            while select.select([fd], [], [], 5)[0]:
                try:
                    block = os.read(fd, 8192)
                    if not block:
                        break
                    tail += block
                except OSError as err:
                    if err.errno != errno.EIO:
                        raise
                    break
            else:
                raise AssertionError('timeout exiting')
            assert os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]) == 7
            if term != "dumb":
                history, = Path(tmp).rglob("native-history")
                saved = history.read_bytes()
                assert b"private-edit" not in saved and b"vared -h val" in saved
            expected = [] if term == 'dumb' else [C, b'133;D;7']
            assert re.findall(rb'\x1b\]([^\a]*)\a', tail) == expected, tail[-250:]
        finally:
            os.close(fd)
print('native terminal events passed')
