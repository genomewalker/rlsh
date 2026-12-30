# rlsh · Relay Shell

Relay Shell keeps a local record of the commands you try while solving a problem. Give the problem a name, label each attempt, and compare what ran, how long it took and which steps failed. Close the terminal and you can pick up the same investigation tomorrow.

[Read the manual](https://genomewalker.github.io/rlsh/) · [Download the Apple silicon preview](https://github.com/genomewalker/rlsh/releases/tag/v0.1.0-rc.2)

## Why use it?

Suppose a pipeline counts **zero events**. Was the log empty, or did the command that reads it fail? Both cases can give you a zero count and a successful exit code. Shell history can bring back the command. With `rlsh`, you can also see what happened when you ran it.

Here are two attempts from the same investigation, with the timing columns omitted.

```text
attempt   result    status   command
typo      partial   1,0      cat event.log | wc -l
fixed     passed    0,0      cat events.log | wc -l
```

The first filename is missing an **s**. `cat` failed, but `wc` successfully counted the empty input. The second attempt read the intended file. You can show a teammate exactly what changed without rerunning either command.

Run `rlsh` inside your usual terminal when you need that record. It leaves your login shell alone. Local work needs no Relay app, account or network connection. If you use Relay, you can also check a remote job after a disconnect. With Chitta, you can pass a goal and its history to another session.

## Build from source

On macOS or Linux, install Go 1.24+, stable Rust and Cargo, Make, pkg-config, a C compiler and SQLite development headers. The default prompt also requires Zsh. Use a fresh checkout.

```sh
git clone https://github.com/genomewalker/rlsh.git
cd rlsh
make build
export PATH="$PWD/dist/bin:$PATH"
rlsh -c 'print hello'
relay-sh --json 'files | count'
```

## Try the log example

After installation, run these commands in your usual shell. The temporary directory keeps the example separate from your files.

```sh
cd "$(mktemp -d)" && printf 'alpha\nbeta\n' > events.log && rlsh native
```

At the `rlsh native` prompt, enter one line at a time. Use a fresh goal name if `count` already exists.

```sh
goal count 'Count the events in the log'
:typo cat event.log | wc -l
:fixed cat events.log | wc -l
compare
exit
```

Expect a missing-file error and a count of zero, followed by a count of two. Start `rlsh native` again, enter `goal count`, then `compare`. Both attempts are still there. Use `brief` to see when and where they ran.

## Find a topic

- [Installation and rollback](https://genomewalker.github.io/rlsh/#installation)
- [Native language and scripts](https://genomewalker.github.io/rlsh/#native-shell-on-macos-and-linux)
- [Interactive walkthrough](https://genomewalker.github.io/rlsh/#ten-minute-walkthrough)
- [Work commands](https://genomewalker.github.io/rlsh/#work-command-reference) and [Flow queries](https://genomewalker.github.io/rlsh/#query-language)
- [Relay and Chitta handoffs](https://genomewalker.github.io/rlsh/#relay-and-chitta-handoff), [agent assignments](https://genomewalker.github.io/rlsh/#supervised-agent-assignments) and [recovery](https://genomewalker.github.io/rlsh/#storage-and-recovery)

Read the [source manual](cmd/relay-shell/manual.md) offline with `rlsh --manual`. Local history and journals can contain sensitive commands. Review packets before sharing them. External tools, adapters and plans run with your permissions.

## Development

Run `make test` with Python 3 and Zsh installed. The terminal checks exercise real pseudo-terminals. To regenerate the static site, install `Markdown==3.8.2` in a Python virtual environment and run `make docs`. Commit the generated page alongside the manual.
