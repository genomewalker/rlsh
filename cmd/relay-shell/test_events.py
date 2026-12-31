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
            expected = [] if term == 'dumb' else [C, b'133;D;7']
            assert re.findall(rb'\x1b\]([^\a]*)\a', tail) == expected, tail[-250:]
        finally:
            os.close(fd)
print('native terminal events passed')
