# Relay Shell (rlsh)

**Pick up a debugging session where you left it.** Group commands by goal,
compare attempts and keep the data behind a decision. Start `rlsh` in your
terminal. Your login shell stays as it is.

[Get started](https://genomewalker.github.io/rlsh/install.html) · [Walkthrough](https://genomewalker.github.io/rlsh/guide.html) · [Command reference](https://genomewalker.github.io/rlsh/work.html) · [Apple silicon preview](https://github.com/genomewalker/rlsh/releases/tag/v0.1.0-rc.3)

## Would you ship this API?

Two smoke reports. Two endpoints in each. Every response is HTTP 200.
The new router dropped refunds and added invoices. The pass count hid the change.

In `rlsh native`, label each check and save the rows it tested.

```sh
goal routes 'Preserve every live API route'
:live flow 'json live.jsonl | check code == 200 | save prod'
:build flow 'json build.jsonl | check code == 200 | save rc'
flow 'diff prod rc path | select change key'
```

```text
change     key
"added"    "/invoices"
"removed"  "/refunds"
```

Turn the release rule into a check. It fails with exit 1.

```sh
:contract flow 'diff prod rc path | count | check count == 0'
work next 'Verify /refunds in the router and check the probe list'
```

Tomorrow, open a fresh shell and run `goal routes`, `work status` and `compare`.
The journal shows both passes, the failed contract and your next step.
The snapshots still hold the rows even if CI overwrote both files.

[Run the example with sample reports and verify the fix](https://genomewalker.github.io/rlsh/guide.html).

## When to use it

- **Debug a failing test.** [Replay a shuffle seed](https://genomewalker.github.io/rlsh/guide.html#record-a-test-run) and keep the passing and failing commands together.
- **Reconnect after a dropout.** With Relay, [recover the original job](https://genomewalker.github.io/rlsh/jobs.html) before deciding whether another submission is safe.
- **Hand off an investigation.** With Chitta, [save a reviewed summary](https://genomewalker.github.io/rlsh/handoff.html). The source files and command output stay behind.

Local use works offline. A labelled command records timing, directory and exit codes.
Save important output separately. Journals and snapshots are plaintext.

## Build from source

On macOS or Linux, install Go 1.24+, stable Rust and Cargo, Make, pkg-config, a C compiler and SQLite development headers. The default prompt also requires Zsh. Use a fresh checkout.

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
The default prompt uses Zsh. Use `rlsh native` for the built-in shell and
`rlsh run FILE` for [native scripts](https://genomewalker.github.io/rlsh/native.html).
[Flow](https://genomewalker.github.io/rlsh/flow.html) handles structured data.

## Development

Run `make test` with Python 3 and Zsh installed. The terminal checks exercise real pseudo-terminals. To regenerate the static site, install `Markdown==3.8.2` in a Python virtual environment and run `make docs`. Commit the generated page alongside the manual.
