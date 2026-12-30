# rlsh

Relay Shell records what you tried, the status of each pipeline stage and the evidence behind a decision. Start with a native script, use the interactive Zsh frontend, or query files and JSON with Flow. Local work runs without a Relay desktop or Chitta account.

[Read the manual](https://genomewalker.github.io/rlsh/) · [Download the Apple silicon preview](https://github.com/genomewalker/rlsh/releases/tag/v0.1.0-rc.2) · [Review status](REVIEW.md)

## Build from source

On macOS or Linux, install Go 1.24+, stable Rust and Cargo, Make, pkg-config, a C compiler and SQLite development headers. The default prompt also requires Zsh. Use a fresh checkout.

```sh
git clone https://github.com/genomewalker/rlsh.git
cd rlsh
make build
export PATH="$PWD/dist/bin:$PATH"
rlsh -c 'print hello'
relay-sh --json 'files | count'
rlsh native
```

At the native prompt, try the following commands one line at a time.

```sh
goal demo 'Find the stage that failed'
:before false | cat
print "$? $PIPESTATUS"
:after print ready | cat
work status
exit
```

The first pipeline ends successfully even though its first stage fails. Use `set -o pipefail` when you want a failed stage to affect the overall result.

## Find a topic

- [Installation and rollback](https://genomewalker.github.io/rlsh/#installation)
- [Native language and scripts](https://genomewalker.github.io/rlsh/#native-shell-on-macos-and-linux)
- [Interactive walkthrough](https://genomewalker.github.io/rlsh/#ten-minute-walkthrough)
- [Work commands](https://genomewalker.github.io/rlsh/#work-command-reference) and [Flow queries](https://genomewalker.github.io/rlsh/#query-language)
- [Relay and Chitta handoffs](https://genomewalker.github.io/rlsh/#relay-and-chitta-handoff), [agent assignments](https://genomewalker.github.io/rlsh/#supervised-agent-assignments) and [recovery](https://genomewalker.github.io/rlsh/#storage-and-recovery)

Read the [source manual](cmd/relay-shell/manual.md) offline with `rlsh --manual`. Local history and journals can contain sensitive commands. Review packets before sharing them. External tools, adapters and plans run with your permissions.

## Development

Run `make test` with Python 3 and Zsh installed. The terminal checks exercise real pseudo-terminals. To regenerate the static site, install `Markdown==3.8.2` in a Python virtual environment and run `make docs`. Commit the generated page alongside the manual.
