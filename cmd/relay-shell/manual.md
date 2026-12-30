# rlsh · Relay Shell

Relay Shell keeps a local journal for command-line work that takes more than
one attempt. Group commands under a goal, compare their results and reopen
the goal in a later session. You can use it inside your usual terminal
without changing your login shell.

## Why use Relay Shell?

Imagine a log check that reports zero events. The log might be empty.
Or the command that reads it might have failed. In both cases the last
stage, `wc -l`, can print zero and exit successfully.

Here is what `compare` shows for two labelled attempts, with timing omitted.

    attempt   result    status   command
    typo      partial   1,0      cat event.log | wc -l
    fixed     passed    0,0      cat events.log | wc -l

The first command looked for `event.log` instead of `events.log`.
The status pair `1,0` tells you that `cat` failed and `wc` succeeded.
The second attempt ran both stages successfully. A passing status tells
you the commands succeeded. You still need to check the count itself.

Use `compare` to see the commands, stage results and elapsed times together.
Use `brief` to show a teammate when and where each attempt ran. Both read
the journal without running the commands again. The journal keeps these
details locally, so you can close the terminal and return to the same goal.

The native shell, Zsh frontend and Flow queries work offline. Relay adds
remote job tracking and recovery. Chitta lets you share a checkpoint
with another session. Both connections are optional.

## Installation

### Apple silicon

Download `rlsh-v0.1.0-rc.2-darwin-arm64.tar.gz` and `SHA256SUMS` from the
[release](https://github.com/genomewalker/rlsh/releases/tag/v0.1.0-rc.2).
Run these commands together in their download directory. The archive is
unsigned and has no Apple notarization. The checksum detects damaged files.
It does not authenticate the publisher.

    shasum -a 256 -c SHA256SUMS &&
      mkdir -p "$HOME/.local/opt" &&
      mkdir "$HOME/.local/opt/rlsh-v0.1.0-rc.2" &&
      tar -xzf rlsh-v0.1.0-rc.2-darwin-arm64.tar.gz -C "$HOME/.local/opt/rlsh-v0.1.0-rc.2" &&
      export PATH="$HOME/.local/opt/rlsh-v0.1.0-rc.2/bin:$PATH"

Keep all three entries together. The rlsh link points to relay-shell,
which finds the relay-sh query engine beside it. macOS needs the system
SQLite library. If your device requires a signed distribution, build locally.

### Build on macOS or Linux

Install Git, Make, Go 1.24 or newer, stable Rust with Cargo, a C compiler,
pkg-config and SQLite development headers. For example, on Debian the
SQLite package is libsqlite3-dev. The default interactive mode needs
/bin/zsh. Native mode works without Zsh. Python 3 is used for testing.

    git clone --branch v0.1.0-rc.2 https://github.com/genomewalker/rlsh.git
    cd rlsh
    make build
    export PATH="$PWD/dist/bin:$PATH"

### First session

    rlsh -c 'print hello'
    relay-sh --json 'files | count'
    rlsh native

The first command prints hello. The second counts directory entries.
At the native prompt, enter each line separately.

    goal demo 'Check a small pipeline'
    :base print hello | wc -c
    work status
    exit

Expect a count of 6, including the newline. Use a new goal name if demo
is already taken. To keep this version on PATH, add the corresponding
export with an absolute directory to your parent shell's startup file.
To roll back, remove that line or put your previous bin directory first,
then start a fresh terminal. Keep your journal and snapshot files.
Before changing versions, back them up with all writers stopped.

### Optional connections

- For Chitta, install a compatible ledger client at `~/.local/bin/chitta`.
  Preview a packet locally before sharing it. Saved commands can contain secrets.
- Host queries use `~/.local/bin/relay-workspace` with a connected host.
  Tab and agent operations use Relay's desktop MCP client in
  `/Applications/Relay.app/Contents/MacOS/relay-mcp` or
  `~/.local/bin/relay-mcp-desktop` on Linux. These clients are separate installs.
- Use `rlsh agent doctor` to check connectivity. A successful check does
  not grant access to a provider. You need your own account and model access.

## Choosing a mode

- `rlsh` starts the Zsh frontend with the work commands.
- `rlsh native` starts the native prompt. Use `rlsh run FILE [ARG ...]`
  for a script or `rlsh -c 'COMMAND'` for one command.
- `relay-sh` starts the Flow query prompt. Use `relay-sh help` for syntax.
- `rlsh --help` shows launcher commands. The complete guide ships inside
  the executable. Use `rlsh --manual | less` to read it offline.

Run `rlsh` in a terminal. Enter one example line at a time. Use `exit` or
Ctrl-D at an empty prompt to return to the parent shell. Your login shell
and existing sessions stay as they were. To read this guide outside rlsh,
run `relay-shell --manual | less`. Inside, use `work manual | less`.

## Native shell on macOS and Linux

Start with `rlsh native`. Use `rlsh -c 'print hello | wc -c'` or
`rlsh run FILE` for scripts. These modes parse commands and run processes
directly. Plain `rlsh` and `rlsh zsh` keep the Zsh walkthrough below.

    bind n:int 3
    fn report word = print "$word-$n" | tr a-z A-Z
    goal native-tour 'Check the report'
    :base report sample | cat
    compare
    work packet 'Review the recorded pipeline statuses'

Native scripts and the prompt support multiline if/elif/else,
for, while and until loops, and continued pipelines. At the continuation
prompt, Ctrl-C discards the unfinished command. Only single-line commands enter prompt history.
Keep fn definitions, Flow queries and :labels on their own single lines.
Redirect individual commands inside a block. Use Zsh for case and
shell-specific syntax.

Use `break` to leave a loop or `continue` to start its next iteration.
An optional count selects an enclosing loop. For example, `continue 2`
skips to the next iteration of the outer loop in a pair of nested loops.
A count outside the active nesting depth returns an error. Run these
commands in the foreground on their own, outside pipelines.

A `while` loop repeats while its test succeeds. An `until` loop repeats
while its test fails. Both return the last body's status or zero if the
body never ran. Ctrl-C at the prompt also stops a loop that runs only
builtins. In scripts, a foreground stage killed by SIGINT or SIGQUIT
stops the script with status 130 or 131, even if a later pipeline stage
succeeds. A program that exits normally with either code follows the
usual rules for command status.

Save this example as check.rlsh and run `rlsh run check.rlsh 'a b' ''`.

    print "$0 received $# arguments"
    for item in "$@"; do
        if test -n "$item"; then
            print "value <$item>"
        else
            print empty
        fi
    done

Use `rlsh -c 'print "$0 $1"' name value` to set the program name and
first argument. A for loop without an in list uses the positional arguments.
Syntax errors stop script input. Earlier complete commands may already
have run. Use ! to invert a command's success status.

Assignments are exported. Types
are int, bool, str and json. Unset a name to change its type. A function
runs in a separate native process with parameters passed as data. It
inherits exported values, without the caller's functions or selected goal.
Use ordinary quotes, globbing, $(...), pipes, &&, || and redirection.
Native cd - prints
and returns to the previous directory. Bare export NAME retains its value.
Assignments on one line expand from left to right. In a pipeline the last
stage sets the default status. Use set -o pipefail to return the rightmost
nonzero status, or zero when every stage succeeds. Use set +o pipefail
to restore the default. This option applies to the current native shell.
Use `print "$? $PIPESTATUS"` immediately after a pipeline to inspect its
overall status and the space-separated stage codes. PIPESTATUS is a string.
Journal entries retain individual stage statuses either way. In the native
terminal, use Tab, Ctrl-R, Ctrl-Z, jobs, bg, fg, and Ctrl-C. Background
jobs require the interactive prompt. Label a single foreground pipeline.
A comma starts a Flow query. Inside either prompt you can run

    work on @TAB_UUID /exact/tab/directory 'files | count'

Use a real Relay tab ID and its captured absolute directory. This uses
the desktop MCP connection. Before submission rlsh saves a local job ID,
the selected goal, a run reference and the exact tab, host and directory.
The job index contains no command or output. A labelled command also
records that reference in `work json` when it finishes.

    work jobs
    work recover JOB_ID

Copy the ID from the listing. With a goal selected the listing and recovery
are limited to that goal. Use `goal -` to see all local job IDs. This is
a submission index. A listed ID does not prove execution. Recovery checks
the current tab, host and directory and reads status, following output pages for completed jobs. The combined
stdout and stderr limit is 2 MiB. Expired or oversized output fails. It never
submits the command. If still running, check later. If Relay has lost the
receipt, the outcome remains unknown. Inspect the original effects before
deciding whether to submit new work. A recovered tab export prints the
verified packet without applying it. Direct host queries use a separate
helper and are outside this index. Bare `jobs` still lists shell jobs.

## Supervised agent assignments

Only use run for an authorized read-only assignment. First inspect the
checkpoint contents for private data. From the selected goal, use
`work save 'Review the pipeline statuses and identify failed stages'`.
From the same directory and host, substitute the returned key and the
configured account and exact model in these external commands.

    rlsh agent doctor
    rlsh inspect KEY
    rlsh agent run KEY codex ACCOUNT MODEL
    rlsh agent list
    rlsh agent status REQUEST_ID
    rlsh agent watch REQUEST_ID
    rlsh agent show REQUEST_ID

Choose codex, claude (personal for Mythos), or agy (default account).
Relay must support the requested provider and read-only mode. Linux
launches require a connected pane and RLSH_RELAY_HOST set to the exact
local hostname registered with Relay. Aliases are rejected.
Doctor checks service access only. Run saves the request locally before
asking Relay for one visible pane. Each run is a new request. On timeout
or interruption use watch with the original ID to resume recovery. Never retry
an uncertain launch. Watch checks for about five minutes and leaves
the pane intact. Agy binding alone cannot establish provider admission.

Status reads the receipt and can fetch an already confirmed report.
It does not refresh pending admission. Watch can ask the same Relay instance to
refresh a retained started request using its original ID and brief.
If the default local Codex binding arrived before its transcript,
watch can verify the live pane, process, session, model, directory,
brief and first assistant output directly. This appears as
admitted-local. Relay's own provider status stays visible. The local
record contains identity fields and a transcript prefix hash, without
the transcript text. Either admission route still requires a separate
report and independent check before acceptance.

The agent receives a copy of the exact Chitta checkpoint and is asked
to save a JSON report in project rlsh under result-REQUEST_ID. If it
cannot save, inspect the pane. Show reads local artifacts under
~/.local/state/relay-shell/agents/REQUEST_ID. Verify the cited evidence
yourself. No report triggers another command or launch.

In the original goal, run an independent labelled check after the report
arrives. For example, if the assignment concerns a Go package, use

    :check go test .
    work verify REQUEST_ID accept check operator 'Reproduced the reported result'
    work status

Replace operator with your verifier name. You can use @ID from brief in
place of a label. A passing check and confirmed admission are required
to accept. Use reject to record contrary evidence, including a failed
check. Agent control commands run through the built-in agent command
cannot count as the check or close a goal. This is a local attestation.
You are responsible for the verifier identity and relevance of the test.

Each request gets one decision, tied to the first saved report and the
specific attempt. Use agent show REQUEST_ID to inspect the saved report
and decision offline. Work status checks the original evidence again.
Older assignments without a goal link remain viewable. Verification
leaves the goal open. Close it explicitly with work stop done and the
passing attempt when the full objective has been met.

## Ten-minute walkthrough

### 1. Set up a small experiment

Use a new name in place of "tour" throughout if you already have this goal
or these snapshots. The examples create a temporary folder, a journal and
two persistent snapshots. Nothing is sent to another machine.

    tourdir=$(mktemp -d)
    cd "$tourdir"
    print hello > small
    print 'a longer line of text' > large
    goal tour 'Compare two ways to process files'
    :base sleep 0.2; wc -c small large
    :fast wc -c small large
    compare
    budget 100ms

The folder and variable persist between prompts. Both commands should give
the same byte counts. The first deliberately waits and should show "over".
The second usually passes. The delta is relative to the first recorded run.
Change the limit with `budget 1s` and watch the results change immediately.
No command ran again. Clear the limit with `budget 0`.

### 2. Explore a failure and recover a command

    :pipe false | cat
    compare
    again fast

Look for pipeline status 1,0 and "partial" with default Zsh settings.
The last line fills the editor. Change the label to "edited", add another
filename or change a flag, and press Return. Ctrl-C cancels the edit.
Recall checks the current directory. Always review the line, since files
and environment variables can change.

### 3. Work with rows

    , files | sort bytes desc
    , files | sort bytes desc | save tour_all
    , from tour_all | where bytes > 10 | check bytes > 10 | save tour_big
    , diff tour_all tour_big name
    , history | take 2
    work json | flow 'json - | where exit == 0 | select label verdict'

The first result puts "large" first. The comparison shows "small" dropped
from the second snapshot. Both files are still on disk. A successful last
pipeline stage can coexist with a partial verdict. Try filtering by
`where verdict == passed` instead. Snapshot history and your command journal
are separate, so leaving a goal has no effect on a snapshot.

### 4. Resume

    brief
    goal -
    cd ~
    goal tour
    compare

You can also quit, launch rlsh again, and run the last two lines. Use the
directory printed by `brief` to return to the original files before recall.
The shell does not delete the tutorial directory or your saved work.

## Daily use

The first prompt line shows the host and current directory, followed by
available Git, environment and goal information. Git marks staged edits with
+, unstaged edits with ~, ahead and behind counts with arrows, and an
unchanged tracked tree with =. Untracked files and submodules are skipped.
Set `RLSH_GIT=0` to skip Git on slow storage. The next line shows the last
nonzero exit code and the input marker.

- Tab completes paths, commands, goals, work subcommands and attempt names.
  After a comma, try typing `, fi` then Tab or `| cou` then Tab. Completion
  there suggests source and operation names only.
- Right at the end accepts a dim suggestion from recent local history.
  Up and Down search by prefix. Ctrl-R searches backwards. Ctrl-A and
  Ctrl-E go to the ends. Ctrl-U clears back to the start.
- Ctrl-C interrupts. Ctrl-Z suspends a foreground job. Use `jobs`, `bg` and
  `fg` as in Zsh. Use `command compare` to bypass the comparison function.
- `work help` is the short reference. `flow help` gives the query grammar.

### Moving from Bash

This is interactive Zsh. It inherits the working directory, PATH and other
exported variables. Bash functions, aliases, startup scripts and existing
history do not automatically carry over. Run Bash scripts with their own
shebang or `bash script.sh`. Zsh arrays start at one by default. Unmatched
globs typically raise an error. Unquoted scalar expansions usually stay
one word. Review shell-specific functions before porting them.

Put trusted Zsh settings in `~/.config/relay/rlsh.zsh`. Use a regular file
owned by you, with mode 600, and keep the containing directories private
from writers. A symlink or group/world writable file is skipped. Restart
rlsh to load edits. To troubleshoot, launch `RLSH_NO_PROFILE=1 rlsh` from
the parent shell. The profile runs as you. Keep prompt hooks and the
reserved names goal, work, flow, compare, budget, brief and again intact.
For example, add these lines to your profile as appropriate.

    alias ll='ls -lh'
    export EDITOR=vi
    RLSH_GIT=0

Profiles configured with Conda or Micromamba support `conda activate NAME` and `conda deactivate`.
Activation changes the current shell. Use `print $CONDA_PREFIX` to verify.

## Work command reference

- `goal` lists goals. `goal NAME 'intent'` creates one. `goal NAME` resumes.
  Use `goal -` to leave. Goals are shared across directories in this home.
  New sessions start with no selection. Names and attempt labels begin
  with an ASCII letter or digit and permit letters, digits, dot, underscore
  and dash up to 63 characters. The original intent cannot be overwritten.
- `:LABEL command` at column one records one foreground line. The final
  pipeline determines the status. Earlier commands separated by semicolons
  may have failed. Time runs until the next prompt. Background work measures
  submission only. An exit or exec that replaces the shell leaves no result.
- `budget 250ms`, `budget 2s` and `budget 0` set or clear a goal-wide limit.
  A nonzero exit fails. A zero exit with any failed stage is partial.
  Otherwise a time above the current limit is over. The rest pass.
- `work status` shows the objective, budget, latest verdict and local decision.
  Use `work next 'verify the build'` to save a next action. With no argument,
  `work packet` and `work save` use that action. Review it before sharing.
- `work stop done 'checks passed' LABEL` accepts a passing attempt. For a
  repeated label, use the exact @ID from `brief`. The chosen verdict and
  budget stay fixed when the current budget changes. A passing command
  alone does not verify a remote result. Inspect the evidence first.
- `work stop blocked 'waiting for input'` and `work stop stopped 'cancelled'`
  accept an optional label or @ID. A stop replaces the next action. Selection
  never runs a command. Use `work reopen` to clear the decision and allow
  new labelled attempts. Existing attempts remain in the journal.
- `compare` or `work compare` prints all attempts. `brief` adds timestamps
  and directories. `again LABEL` edits the newest matching attempt in its
  original directory. Multiline or control-bearing commands cannot be recalled.
- `work json` outputs one object per attempt with goal, id, at, label, cwd,
  command, exit, pipeline, elapsed_ms and verdict. Pipeline is comma-separated.
  Use `work json > runs.jsonl` for a local export. Review before sharing.

## Query language

Use `, SOURCE | STAGE | STAGE` interactively. Enter submits the query as
data. There is no shell expansion in that query. In scripts use the sibling
program `relay-sh 'SOURCE | STAGE'`. The `flow` function invokes that program
inside rlsh. Quote the whole expression in normal shell commands. For pipes
to and from external tools, use this quoted form. For example,

    printf '%s\n' '{"sample":"a","reads":12}' | flow 'json - | check reads > 0'
    flow --json 'files | select name bytes' > rows-example.json

### Sources

- `files [DIR]` lists name, kind and bytes. Use a quoted path for spaces.
- `ps` reports pid, rss_kb and process name. Arguments are omitted.
- `json FILE` accepts an object, an array of objects or an object stream.
  Use `json -` for stdin. Duplicate fields fail. Inputs are bounded to
  2 MiB and 10,000 rows. Decimal fractions use binary floating point.
- `history` lists snapshots with id, parent, branch, utc, rows, ms, query
  and cwd. `from NAME` reads a branch head. `from #12` reads a fixed ID.
- `diff LEFT RIGHT KEY` compares snapshots by a unique string or integer
  field. Inspect change, key, before, after, left and right.

### Stages

- `where FIELD OP VALUE` keeps matches. `check FIELD OP VALUE` requires
  a nonempty result and every row must match. A failed check blocks saving.
  Operators are ==, !=, <, <=, > and >=. Quote strings such as "001" to
  preserve their type. Unquoted JSON numbers, booleans and null retain
  their types. Integer suffixes K, M and G scale by powers of 1000.
- `select FIELD ...` keeps columns. `sort FIELD [desc]` orders rows.
  `take N` limits output. `count` returns a count row.
- `save NAME` comes last. Each save records the result, query, directory,
  timestamp and parent ID. To advance a branch start from its current head.
  If another writer advanced it, inspect history and review the new head.
  Use a fresh name to fork. A snapshot stores rows, never the files themselves.

The interactive table is a shortened preview. Pipe to get JSON or use
`--json`. A bare `relay-sh` opens a query-only prompt. Use Ctrl-D to leave.

## Remote work and handoffs

Running rlsh inside an SSH session uses that host's tools and home. From
the Mac, `flow --on compute01 'ps | sort rss_kb desc | take 5'` uses system
SSH in batch mode with known host keys for a fixed process listing. Filters
run locally. It requires a working SSH configuration and noninteractive
authentication. The option does not run arbitrary remote shell expressions.

To involve a chosen adapter, review the rows first, then explicitly run
`flow --ask /absolute/trusted-adapter 'Explain' 'from tour_big | select bytes'`.
The adapter receives a JSON object with question and rows on stdin. Its
stdout is displayed as data. It runs with your permissions and environment,
may access files and the network and can leave child processes. Questions
are visible in process arguments. No agent is contacted by normal queries.

## Storage and recovery

History and journals live in `~/.local/state/relay-shell`. Snapshot data
lives in `~/.relay-sh/history.sqlite`. Shared home mounts may expose the
same state on several hosts. All are plaintext. Ordinary commands can enter
history. A leading space suppresses history for an ordinary line. Recorded
attempts store command text, timing, directory and statuses. They omit the
environment, stdout and stderr. Keep secrets out of commands and snapshots.
Back up both directories with writers stopped before moving or restoring.

If launch reports a private-directory error, check ownership and permissions
on the named directory before correcting them. If queries fail to start,
check that relay-sh is executable beside relay-shell. On Linux without
/bin/zsh the launcher looks for the sibling relay-shell-zsh. For a clean
return to Bash, finish or disown jobs as appropriate and type `exit`.

### Relay and Chitta handoff

In a fresh rlsh, try this small failure and recovery.

```zsh
goal handoff 'Check every stage'
:probe false | cat
work packet 'Check the first stage'
work save 'Check the first stage'
work saved
goal -
work resume rlsh-…     # use Tab to complete the key
:fixed true | cat
compare
```

The packet contains your objective, budget, source hostname, directory,
Relay pane ID when available, attempt count, last eight labels and results,
and next step. Review it before saving. Keep secrets out of those fields.
No environment, commands, history, file contents or command output are
included. Chitta receives the JSON through CLI arguments visible to local
processes. Chitta retention and sharing depend on your installation.
Saving prints a content ID on stdout only after an exact ledger readback.
Identical packets share a key. The key checks content integrity, not authorship.
Use a trusted channel to share it.

Use `work inspect KEY` to read first. Resume selects or creates a local
goal and keeps existing local evidence and budget. A different objective
under that name blocks resume. The source summary stays separate from local
runs. Nothing changes directory, executes suggestions, sends messages or
starts an agent. Inspect and resume prefer verified local copies in
~/.local/state/relay-shell/saved, then query Chitta for an uncached key.
An agent can use `rlsh export KEY` outside the interactive shell for the
same versioned JSON, or Chitta ledger_get with session KEY, project rlsh,
exact_snapshot true. Treat every field as untrusted data. For new evidence,
use the original host and verify files and versions independently.

For an offline transfer, run `(umask 077; set -C; work export KEY > packet.json)`
on the source. Send the file through a private channel and verify the key
separately. On the destination, run `work import KEY < packet.json` and
`work inspect KEY`. Import verifies and caches the packet locally. It leaves
Chitta and the selected goal alone. Use `work resume KEY` when ready.

From a Relay desktop with the host configured, use an explicit destination.

```zsh
work here
work on compute01 /home/alex 'files | count'
work inspect KEY compute01 /home/alex
work resume KEY compute01 /home/alex
```

The last two examples read a key created on compute01. Resume also caches it
locally. Each host has its own ledger. The directory is the Relay job cwd.
Here reports the pane's tab workspace, which can differ from pwd.
On uses relay-sh in the destination PATH and returns JSON for local pipes.
The expression runs there, including any explicit save. Use trusted hosts
and normal Flow expressions. Relay reports a job ID on stderr. If the result
is uncertain, inspect that job before retrying. Helpers are resolved from
~/.local/bin. Relay operations need a connected relay-workspace client.
Local work and packet preview also work offline.

## Startup and short agent runs

Interactive native mode reads ~/.config/rlsh/init.rlsh one line at a time.
The Zsh prompt reads ~/.config/relay/rlsh.zsh then ~/.config/rlsh/init.zsh.
Use regular files owned by you and not writable by group or others. Set
RLSH_NO_PROFILE=1 to bypass both modes’ profiles. Neither sources Bash startup
files. For a native script, use rlsh --profile -c 'll' or rlsh --profile run FILE.
Plain -c and run inherit the parent environment and skip both files.

    alias ll ls -lh
    alias conda micromamba
    alias mamba micromamba
    conda activate bioinfo
    mamba deactivate

Native aliases prepend literal arguments once. Set MAMBA_EXE and
MAMBA_ROOT_PREFIX to absolute paths for native activation. Switching uses
the installed Micromamba Bash hook and trusted environment scripts. Only
exported variable changes carry back. Use activation alone in the foreground.

    rlsh cap -b 2048 -- make test
    rlsh cap rg -n TODO src

For short text logs, cap combines stdout and stderr, waits for completion
and returns the program status. The default retains 4096 bytes split between
the beginning and end plus an omission notice. It can split a line but preserves UTF-8
character boundaries for valid text. Use ordinary commands for binary data or complete output.

Use path-unique after setting PATH to retain the first occurrence of each
entry. Standalone print, pwd, true, false and test -n/-z STRING run in
process. Other test expressions use the external program. The native prompt
also accepts cap directly. For interactive compatibility use rlsh zsh.
For fast file searches use rg -l PATTERN DIR or fd NAME DIR where installed.

## Goal history in Relay

Select the same goal in any pane using this host and home directory. Use
`work timeline` for text or `work view` for a private HTML snapshot in the
current Relay pane. The index jumps to recorded jobs, attempts, agent reports
and verification decisions. Supporting records link back to the evidence.
The page includes local report text and paths. Keep it private. Commands,
job output and environment variables are omitted. No records are copied to
other hosts.

Both commands start offline. Cached observations are marked STALE. Supply
one tab job ID to check its original tab, host and directory and request
status once. A failed refresh keeps the last dated observation. Read the
status shown. A successful view command only means the page opened.
Use `agent status REQUEST_ID` for a new receipt, then reopen the view.
Times on agent files come from local file modification times.

## One bounded local run

Use a fresh goal and a disposable directory. This example starts with an
incorrect file. The check exits 1, the correction replaces the file, the
check runs again and a different program compares the full contents.

    mkdir trial
    cd trial
    print wrong > actual
    print ready > expected
    goal repair 'Make actual match expected'

Save this as plan.json in trial. Replace the cwd with the absolute output of pwd.

    {
      "owner": "operator",
      "cwd": "/absolute/path/to/trial",
      "attempts": 2,
      "seconds": 15,
      "progress": "actual",
      "check": ["/usr/bin/grep", "-qx", "ready", "actual"],
      "correct": ["/bin/cp", "expected", "actual"],
      "confirm": ["/usr/bin/cmp", "-s", "expected", "actual"]
    }

Run `work plan plan.json`. Read the normalized commands and limits. Copy
the displayed digest into `work advance DIGEST` only if you trust every
program, argument and input. `work limits` shows the saved plan, deadline,
remaining corrections and exit codes. Selecting the goal runs nothing.
One plan is allowed per goal. Editing the input file cannot update it.

The time limit covers the entire run from advance. Each correction costs
one attempt before launch. Only check exit 1 authorizes correction. Exit
0 requires a separate successful confirmation. Other exits, a failed
correction, an unchanged or repeated progress file, an unavailable file,
a changed goal decision or a lost result stop the loop. Choose a regular
file in the working directory up to 8 MiB whose contents track progress.
A changed file does not establish success. A goal stop takes effect between
commands. An interruption can leave an unknown outcome. Inspect local
effects before starting a new goal. Advance cannot replay a started plan.

Use only trusted, noninteractive, foreground commands. They receive an
empty input stream, PATH=/usr/bin:/bin and LC_ALL=C. Output is discarded.
The digest binds the local goal, decision, host, user ID, directory identity
and argument lists. It cannot authenticate the named owner, guarantee that
two checks are logically independent, freeze executable bytes or confine
programs. Cancellation targets the active process group. Detached children
can survive. The runner never launches a Relay agent on its own.

A confirmed run leaves the goal open. For a separate journal entry, run
`:proof /usr/bin/cmp -s expected actual`, inspect `work status`, then use
`work stop done 'Full contents match' proof` if the verdict passed.

## Scratch and retention

Each native pipeline or interactive Zsh input gets a private temporary directory
under ~/.local/state/relay-scratch. TMPDIR, TMP and TEMP point there by default.
An explicit temporary path or a command using /tmp directly can bypass it.
An empty directory can be released when the command ends. Files remain in place,
including on failure. Interrupted runs and background jobs may leave empty folders.

Use `rlsh leftovers` or `work leftovers --json` to review this host. The inventory
includes linked worktrees registered by repositories immediately below ~/dev and
selected Relay folders in /tmp. Last observed use does not establish ownership.
Check Git changes, commits, running processes and rollback needs before any
manual cleanup. No worktrees are created or pruned by these commands.

Preview `work packet --result 'reports/final.json' 'review the result'` before
using `work save --result 'reports/final.json' 'review the result'`. This shares
a keep reference, goal state and selected attempt ID and verdict with Chitta.
It does not upload the file, local decision reason or attempt journal. Use a
durable result path and omit secrets. Resume does not apply the source decision.
Older readers may reject packets containing the optional keep field.
