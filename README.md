# rlsh

`rlsh` starts the built-in shell and keeps a local command journal.
Use `rlsh zsh` for interactive Zsh with the same journal.
Use `rlsh --zsh` for your normal Zsh environment or `rlsh --zsh -f script.zsh` for a Zsh script. Native mode supports indexed and associative arrays, common parameter flags, shell functions and local variables. Use Zsh for advanced expansions and plugins.
The downloadable rc.3 still starts Zsh by default. Run `rlsh native` there.

[Installation](https://genomewalker.github.io/rlsh/install.html) · [Manual](https://genomewalker.github.io/rlsh/) · [Releases](https://github.com/genomewalker/rlsh/releases)

## Pipeline exit status

Both pipelines below print `0`. In the first, `grep` reads an empty file.
In the second, it cannot open the file and writes an error to stderr.
In both cases `wc -l` receives no lines and exits successfully.

Run `rlsh native` in a directory without a file named `missing.log`.
Enter these commands at the prompt.

    goal logcheck 'Count errors in the log'
    :empty grep ERROR /dev/null | wc -l
    :missing grep ERROR missing.log | wc -l
    compare

The prefixes `:empty` and `:missing` label the two attempts. The
`status` column in `compare` lists exit codes from left to right.
These are the relevant columns on macOS.

    attempt       result        status
    empty         partial       1,0
    missing       partial       2,0

Here `grep` returned 1 for no matches and 2 for a read error. The final
zero in each row is the exit code of `wc`, which is also the exit code
of the pipeline by default.

### Journal contents

A goal groups labelled commands under a name. The journal stores the command,
directory, time, duration and exit codes of each attempt. It omits stdout
and stderr. To inspect these attempts in another session on the same host,
run `goal logcheck` and `compare`. Use `work json` for one JSON object per
attempt.

[Flow](https://genomewalker.github.io/rlsh/flow.html) stores query results separately in SQLite.
The [snapshot example](https://genomewalker.github.io/rlsh/guide.html) compares two JSON files by key.
Local commands work without Relay or Chitta.

## Build from source

On macOS or Linux, install Go 1.24+, stable Rust and Cargo, Make, pkg-config, a C compiler and SQLite development headers. The compatibility prompt and direct Zsh mode require Zsh. Use a fresh checkout.

```sh
git clone https://github.com/genomewalker/rlsh.git
cd rlsh
make build
export PATH="$PWD/dist/bin:$PATH"
rlsh --help
relay-sh --json 'files | count'
```

## Documentation

Use [the online manual](https://genomewalker.github.io/rlsh/) or `rlsh --manual | less` offline.
Use `rlsh -c 'COMMAND'` for agent commands without startup files and
`rlsh run FILE` for [native scripts](https://genomewalker.github.io/rlsh/native.html).
[Flow](https://genomewalker.github.io/rlsh/flow.html) handles structured data.

## Development

Run `make test` with Python 3 and Zsh installed. The terminal checks exercise real pseudo-terminals. To regenerate the static site, install `Markdown==3.8.2` in a Python virtual environment and run `make docs`. Commit the generated pages alongside the manual.
