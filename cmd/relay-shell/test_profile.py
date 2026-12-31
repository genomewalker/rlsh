"""Profile isolation, hook arguments, activation failure and short output."""
import os, subprocess, sys, tempfile
from pathlib import Path
binary = Path(sys.argv[1]).resolve()
with tempfile.TemporaryDirectory() as tmp:
    home = Path(tmp)
    env = dict(os.environ, HOME=tmp, CONDA_PREFIX='before')
    env.pop('RLSH_NO_PROFILE',None)
    cfg = home / '.config/rlsh/init.rlsh'
    cfg.parent.mkdir(parents=True)
    manager = home / 'mock'
    manager.write_text("""#!/bin/sh
cat <<'EOF'
micromamba() {
  export CONDA_PREFIX="$2"
  [ "$2" != fail ]
}
EOF
""")
    manager.chmod(0o700)
    cfg.write_text('export MAMBA_EXE="$HOME/mock"\nexport MAMBA_ROOT_PREFIX="$HOME"\n'
                   'alias conda micromamba\nalias say print prefix\n')
    def check(args, status=0):
        proc = subprocess.run([binary, *args], env=env, cwd=tmp, capture_output=True, timeout=10)
        assert proc.returncode == status, (args, proc)
        return proc.stdout
    assert check(['-c','print "$CONDA_PREFIX"']) == b'before\n'
    assert check(['-lc','say "$0" "$1"','job','two words']) == b'prefix job two words\n'
    check(['-lc'],1)
    check(['-lc','exit 42'],42)
    cmd = "conda activate '$(touch injected)' && say \"$CONDA_PREFIX\"; conda activate fail || print \"$CONDA_PREFIX\""
    assert check(['--profile','-c',cmd]) == b'prefix $(touch injected)\n$(touch injected)\n'
    assert not (home / 'injected').exists()
    assert check(['-c','PATH=/a:/b:/a; path-unique; test -n "$PATH" && test -z "" && print "$PATH"']) == b'/a:/b\n'
    env['RLSH_NO_PROFILE']='1'
    assert check(['--profile','-c','print "$CONDA_PREFIX"']) == b'before\n'
    assert check(['-lc','print "$MAMBA_EXE"'],0) == (env.get('MAMBA_EXE','')+'\n').encode()
    del env['RLSH_NO_PROFILE']
    # Relay starts with its launchers first. A normal profile prepends
    # personal tools, and may already have looked one up in that order.
    tools, shims = home / "tools", home / "relay shims"
    for folder in (tools, shims):
        folder.mkdir()
        tool = folder / "launcher"
        tool.write_text("#!/bin/sh\necho " + folder.name + "\n")
        tool.chmod(0o700)
    original = env.copy()
    inherited = f"{shims}:/bin:/usr/bin"
    env.update(PATH=inherited, RELAY_SHIMS=str(shims))
    cfg.write_text('export PATH="$HOME/tools:$PATH"\ncommand -v launcher >/dev/null\n')
    assert check(['-lc', 'command -v launcher; launcher; print -r -- "$PATH"']) == (
        f"{shims}/launcher\nrelay shims\n{shims}:{tools}:/bin:/usr/bin\n").encode()
    assert check(['-c', 'print -r -- "$PATH"']) == (inherited+'\n').encode()
    env['PATH'] = f"/bin:{shims}"
    assert check(['-lc','launcher']) == b"tools\n"
    env['PATH'] = inherited
    cfg.write_text('export PATH="$HOME/tools:/bin"\n')
    assert check(['-lc','launcher']) == b"tools\n"
    cfg.write_text('unset RELAY_SHIMS\nexport PATH="$HOME/tools:$PATH"\n')
    assert check(['-lc','launcher']) == b"tools\n"
    env = original
    cfg.chmod(0o666)
    check(['--profile','-c','true'],1)
    assert check(['cap','sh','-c','echo first; echo last >&2; exit 23'],23) == b'first\nlast\n'
    assert check(['-c','cap printf ok']) == b'ok'
    check(['cap','rlsh-no-such-prog-1228'],127)
    print('profile isolation, hook quoting, failed switch, fast commands and short output passed')
    # Zsh treats 0022 as decimal unless OCTAL_ZEROES is set.
    import pty, select
    zcfg = cfg.with_name('init.zsh')
    zcfg.write_text('echo INIT-OK\n')
    for mode in [0o620,0o602,0o644,0o600]:
        zcfg.chmod(mode)
        pid, fd = pty.fork()
        if pid == 0:
            os.execve(str(binary),[str(binary),'zsh'],dict(env,TERM='xterm-256color'))
        buf=b''
        while b'\x1b[?2004h' not in buf:
            assert select.select([fd],[],[],10)[0],buf[-200:]
            buf+=os.read(fd,4096)
        os.write(fd,b'exit 0\r')
        try:
            while os.read(fd,4096): pass
        except OSError: pass
        os.close(fd)
        assert os.waitpid(pid,0)[1]==0
        assert (b'INIT-OK' in buf)==(mode in [0o644,0o600]),mode
print('Zsh profile permissions passed')
