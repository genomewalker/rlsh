# Relay Shell

`rlsh` starts the built-in shell and keeps a local command journal.
Use `rlsh zsh` for interactive Zsh with the same journal.
The downloadable rc.3 still starts Zsh by default. Run `rlsh native` there.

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

[Flow](#query-language) stores query results separately in SQLite.
The [snapshot example](#ten-minute-walkthrough) compares two JSON files by key.
Local commands work without Relay or Chitta.

## Installation

### Apple silicon

Download `rlsh-v0.1.0-rc.3-darwin-arm64.tar.gz` and `SHA256SUMS` from the
[release](https://github.com/genomewalker/rlsh/releases/tag/v0.1.0-rc.3).
Run these commands together in their download directory. The archive is
unsigned and has no Apple notarization. The checksum detects damaged files.
It does not authenticate the publisher.

    shasum -a 256 -c SHA256SUMS &&
      mkdir -p "$HOME/.local/opt" &&
      mkdir "$HOME/.local/opt/rlsh-v0.1.0-rc.3" &&
      tar -xzf rlsh-v0.1.0-rc.3-darwin-arm64.tar.gz -C "$HOME/.local/opt/rlsh-v0.1.0-rc.3" &&
      export PATH="$HOME/.local/opt/rlsh-v0.1.0-rc.3/bin:$PATH"

Keep all three entries together. The rlsh link points to relay-shell,
which finds the relay-sh query engine beside it. macOS needs the system
SQLite library. If your device requires a signed distribution, build locally.

### Build on macOS or Linux

Install Git, Make, Go 1.24 or newer, stable Rust with Cargo, a C compiler,
pkg-config and SQLite development headers. For example, on Debian the
SQLite package is libsqlite3-dev. Only the compatibility prompt needs
/bin/zsh. Python 3 is used for testing.

    git clone https://github.com/genomewalker/rlsh.git
    cd rlsh
    make build
    export PATH="$PWD/dist/bin:$PATH"

### First session

From the terminal where you set PATH, check that both executables respond.

    rlsh --help
    relay-sh help

The [snapshot example](#ten-minute-walkthrough) uses the native prompt.
Use `rlsh native` for the built-in prompt on any version or `rlsh zsh` for Zsh.
Exit either with `exit`. To keep this version on PATH, add the export with
an absolute directory to your parent shell's startup file.

### Roll back

Remove the PATH entry or put your previous bin directory first, then open
a fresh terminal. Keep the journal and snapshots. Before changing versions,
back up [both state directories](#storage-and-recovery) with writers stopped.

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

- `rlsh` and `rlsh native` open the built-in prompt in a terminal.
  With redirected input, both read native commands from standard input.
- `rlsh zsh` opens interactive Zsh with the work commands.
- `rlsh --zsh` runs Zsh with your own startup files. Arguments after
  `--zsh` go directly to Zsh. For example, `rlsh --zsh -f script.zsh`
  runs a script with user startup files disabled.
- `rlsh zsh -c 'print -rl -- "$@"' job 'a b' c` also runs Zsh directly.

### Choosing a shell for a script

Use `rlsh -c` for native commands. Use `rlsh --zsh` when you need Zsh's
exact parsing, expansion, options or plugins. The launcher replaces itself
with /bin/zsh or the packaged relay-shell-zsh before opening the journal.
It leaves stdin, the working directory and ZDOTDIR alone. This mode does
not add rlsh prompt hooks. Native execution never retries a failed script
in Zsh. A retry could repeat commands that have already run.

For example, this script uses a Zsh associative array and a glob qualifier.

    rlsh --zsh -fc 'typeset -A paths; paths[src]=cmd; print -rl -- $paths[src]/*(N/)'

In native mode a scalar containing spaces stays one argument in ordinary
commands. Export variables explicitly when external programs need them.
Use direct Zsh for advanced parameter flags and glob qualifiers,
completion plugins and exact Zsh diagnostics.

- Use `rlsh run FILE [ARG ...]` for scripts or `rlsh -c 'COMMAND'` for one command.
- `relay-sh` starts the Flow query prompt. Use `relay-sh help` for syntax.
- `rlsh --version` shows the native build and platform. A build without
  version metadata shows `(devel)`. Use `rlsh --zsh --version` for Zsh.
- `rlsh --help` shows launcher commands. The complete guide ships inside
  the executable. Use `rlsh --manual | less` to read it offline.

Run `rlsh` in a terminal. Enter one example line at a time. Use `exit` or
Ctrl-D at an empty prompt to return to the parent shell. Your login shell
and existing sessions stay as they were. To read this guide outside rlsh,
run `relay-shell --manual | less`. Inside, use `work manual | less`.

## Native shell on macOS and Linux

Start with `rlsh` or `rlsh native`. Use `rlsh -c 'print hello | wc -c'` or
`rlsh run FILE` for scripts. These modes parse commands and run processes
directly. Use `rlsh zsh` for Zsh-specific syntax and plugins.

Set native options before the program with `rlsh --pipe-fail -ec 'make | tee log'`
or `rlsh -opipefail -ec 'make | tee log'`. Use `+e` or `+o pipefail` to
turn an option off. Put all flags before `-c`. Apart from the informational
requests `--help` and `--version`, the next argument is always the program.
Pass a fixed name after it for `$0`, then any data for `$1`, `$2` and so on.

    bind n:int 3
    fn report word = print "$word-$n" | tr a-z A-Z
    goal native-tour 'Check the report'
    :base report sample | cat
    compare
    work packet 'Review the recorded pipeline statuses'

On a terminal the native prompt sends OSC 133 prompt and command boundaries
and the last command status. It reports the working directory with OSC 7,
skipping paths with control characters. Set TERM=dumb to suppress these
events. Scripts and command strings do not send them.

Native scripts and the prompt support multiline if/elif/else,
for, while and until loops, and continued pipelines. At the continuation
prompt, Ctrl-C discards the unfinished command. Only single-line commands enter prompt history.
Keep fn definitions, Flow queries and :labels on their own single lines.
Redirect a whole foreground block or individual commands inside it. Use `case` with patterns
separated by | and end each arm with ;;. The first matching arm runs.
Use `;&` to run the next body unconditionally or `;|` to resume matching.

    case "$1" in
        *.go|go.mod) go test ./... ;;
        *) print "skipped $1" ;;
    esac

Group commands in braces to share the current directory and variables.
Compact groups also work in functions and pipelines. For example,
`print hello | {read word; print "$word"}` prints `hello`.
Parentheses run a copy of the native shell. Shell variables, indexed
arrays and ordinary shell function definitions are available inside.
Changes stay in the child. Aliases and the selected goal stay in the parent.

    (cd tools && git status) || { print "check failed"; exit 1; }

Use a quoted here-document delimiter to pass literal code through stdin.
An unquoted delimiter enables expansion. Use <<- to strip leading tabs.

    python3 - <<'PY'
    print("literal $HOME")
    PY

Use `set -e` to stop a script on an unhandled failure. Conditions, negated
commands and the left side of && or || test status without stopping.
Combine it with `set -o pipefail` to catch failures in earlier pipeline
stages. Use `set +e` to disable it. Unsupported set options stop the script.
A temporary PATH assignment controls lookup for that command only.

`set -euo pipefail` also stops on unbound parameters. Use
`${name:-default}` for an optional value. An unset parameter in a native
`[[ ... ]]` condition under `set -u` stops the script with status 1.
Some Zsh versions stop there with status 0. The native options errexit,
nounset and pipefail also accept `setopt` and `unsetopt`.

Use `umask` to print the file creation mask or `umask -S` to show the
permissions it allows. Set it with an octal value or a symbolic mode
such as `umask u=rwx,go=`. To restrict only one command's new files,
use a subshell, for example `(umask 077; print private >new-file)`.
Changing the mask leaves existing files' permissions unchanged.

Use `emulate -L zsh` inside a function to reset the supported options and
restore the caller's settings on return. `setopt localoptions` keeps the
incoming settings until you change them. Test options with
`[[ -o pipefail ]]` or read `$options[pipefail]`. Native mode also supports
GLOB_DOTS, SH_WORD_SPLIT, EQUALS, MAGIC_EQUAL_SUBST and ALIASES. The option list covers the
native subset. LOCAL_TRAPS and LOCAL_PATTERNS record option state only.

Use `zformat -f` to substitute fields and test arithmetic values.
Use `-F` for text conditions and `-a` to align labels in an array.

    zformat -f line '%-8n %2(c.pair.other)' n:files c:2
    zformat -F detail '%(n.name %n.unnamed)' n:report
    zformat -a rows '  ' 'path:src' 'status:ready'
    print -rl -- "$line" "$detail" "$rows[@]"

Arithmetic fields use the same restricted expressions as `let`.
The formatter rejects incomplete conditions, nesting beyond 64 levels,
fields wider than 524288 bytes and output over 16 MiB.

Use `zstyle` to store settings for matching contexts. More specific
patterns win. For equal specificity the first definition wins.

    zstyle ':report:*' fields path size
    zstyle ':report:brief' fields path
    zstyle -a :report:brief fields columns
    print -l -- "$columns[@]"

Read a string with `-s`, a boolean with `-b`, or an array with `-a`.
Use simple variable names for destinations. Test with `-t`, `-T` or
`-m`. Inspect definitions with `-g` or `-L` and remove them with `-d`.
Only use `-e` with trusted shell code. It runs on lookup and sets
`reply`. Contexts use native pattern syntax.

### Directory changes

After `cd link`, `pwd` keeps the link name and `cd ..` returns to the
link's parent. Use `pwd -P` or `pwd -r` to print the physical path.
Use `cd -P link` to follow the physical path for subsequent changes.
With `setopt chaselinks`, use `cd -L` for one logical change. The
`chasedots` option follows physical parents when the path contains `..`.
The `-s` flag checks new path components for symbolic links.

Set `cdpath=(. ~/src)` to search the current directory and then
`~/src` for relative directory names. Its scalar form is `CDPATH`.
Use `cd old new` to replace the first occurrence of `old` in the
current path and enter the resulting directory.

### Directory stacks

Use `pushd /usr` to save the previous directory and `popd` to return.
Bare `pushd` swaps the top two directories. Use `dirs -v` to list the
positions, `dirs -p` for one path per line, or `dirs -l` for full names.
`dirs -c` clears the saved entries. The array `dirstack` excludes the
current directory, which occupies position zero in the listing.

`pushd +2` rotates the stack to position two. `cd +2` takes just
that directory out of the stack. `popd +2` removes it without moving.
Use `~1` for the first saved directory and `~-0` for the last.
Set `autopushd` to save directories on ordinary changes, or
`pushdignoredups` to remove a duplicate of the new directory.
`DIRSTACKSIZE` counts the current directory toward the limit.

### Shell hooks

Register a function by name to run it after a successful directory change.

    report_dir() { print -r -- "$PWD"; }
    chpwd_functions=(report_dir)
    cd /
    cd -q -

The second change skips callbacks. In scripts, `cd -` changes directories
silently. A function named `chpwd` runs before the functions in
`chpwd_functions`. Each sees the previous command status. Entries name
shell functions, so an entry like `print hello` does not run a command.

The same convention applies to `zshexit` on normal shell exit and to
`precmd` and `preexec` in the interactive shell. Use `precmd` before the
prompt and `preexec` before a parsed command. Native `preexec` passes the
command text in all three arguments. Zsh can supply different abbreviated
and expanded forms.

### Option processing

Use `getopts` to read grouped short options. Each function starts with
`OPTIND` at 1 and restores the caller's position when it returns.

    report() {
        local opt output
        while getopts 'vo:' opt; do
            case $opt in
                v) print verbose ;;
                o) output=$OPTARG ;;
                *) return 1 ;;
            esac
        done
        shift $(( OPTIND - 1 ))
        print -r -- "$output" "$@"
    }
    report -vo result.txt input.txt

`set -A name first second` replaces an indexed array. Use `set +A` to
replace its first entries and keep any remaining entries.

Use `zparseopts` inside a function to separate flags from file names.

    report() {
        local -a verbose output
        zparseopts -D -F -- v+=verbose o:=output || return 1
        print -r -- "verbosity=$#verbose output=$output[2] files=$*"
    }
    report -vv -o results.txt -- input.txt

`-D` removes parsed arguments. Add `-E` to scan past operands or `-F` to
reject unknown options. A missing required value or rejected option
leaves the arguments and output arrays unchanged. Use `-a` for a default
array, `-A` for an associative array keyed by option spelling, `-K` to
keep defaults and `-M` to map one option to another. Destinations must
be simple variable names. Put `--` before the descriptions to disambiguate
long names such as `-all` from the parser's own switches.

To load trusted functions, set `fpath` or `FPATH` explicitly. For example,
put a function body in `$HOME/functions/report-status` and run

    fpath=("$HOME/functions")
    autoload -Uz report-status
    report-status build

The first call parses the file and caches the body. A single definition
with the same name also works. Use `autoload -Uz +X report-status` to
load it immediately or `unfunction report-status` to remove it. Only use
directories you trust. Native mode does not search the system Zsh
function tree by default, load compiled .zwc files, or provide ZLE
and the Zsh completion framework. Use `rlsh --zsh` for those.

    set -euo pipefail
    report() {
        local file="$1"
        [[ -f "$file" && "$file" == *.go ]] || return 1
        print -r -- "$file"
    }
    set -- go.mod cmd/relay-shell/main.go
    shift
    report "$1"

A standalone foreground function runs in the current shell. It can change
directories and global variables. Use `local` for names that should revert
when the function returns. In noninteractive foreground pipelines the final function, block or
`read` can update the parent shell. Earlier stages and interactive pipeline
functions run separately. In noninteractive foreground commands, repeated
stdout redirects send the output to each file and to any following pipe.
Use `exec 3>log` and `exec 3>&-` to open and close a file for later commands.
Persistent descriptors are limited to numbers 3 through 9.

    print "alpha beta" | read -r first second
    print "$second"
    for ((i=0; i<3; i++)); do print "$i"; done

Use `IFS= read -r line` to keep whitespace and backslashes. With multiple
names, the last receives the remaining fields. Use `read -A words` for
an array or omit the name for `reply` (array) or `REPLY` (scalar).
Use `-d` to choose a delimiter, `-d ''` for NUL, and `-u` to select
an open descriptor. `-e` prints fields and `-E` prints and assigns them.
A partial record at EOF is assigned with status 1.

Use `pushln` to put a line on the buffer stack and `getln` to take the most
recent line. They share the stack with `print -z` and `read -z`. For example,
`pushln alpha beta` followed by `getln first second` assigns both words.

Use `read -k` for one key from the controlling terminal or `read -k2` for
two. To read from a specific descriptor, use `read -u0 -k2`. An explicit
descriptor keeps the terminal's normal line buffering. Fixed-length reads
keep whitespace and backslashes and assign partial input with status 1.

Use `read -rs value` for a line without terminal echo or `read -sk` for
a single silent key. The shell restores terminal settings when the read
finishes or is interrupted. The `-s` flag has no effect on files or pipes.

    IFS=: read -rA fields <<< 'one::three'
    print -r -- "$fields[3]"

Unmatched patterns stop a script by default. Use `setopt nullglob` to
omit them, `unsetopt nomatch` to keep them literal or `unsetopt glob`
to disable filename generation.

Filter matches with a trailing qualifier. Use `.` for regular files, `/`
for directories, `@` for symbolic links and `*` for executable files.
`N` omits unmatched words and `D` includes hidden entries for that
pattern. Use `^` to negate the following tests or `-` to follow links
when checking a file type. A recursive `**/` skips directory symlinks.

    print -rl -- src/**/*.go(N.)
    print -rl -- *(D/)

Sort by name with `on`, by size with `oL` or by modification time with
`om` (newest first). Replace `o` with `O` to reverse the order. Select
one entry with `[1]`, the last with `[-1]` or a range with `[1,3]`.

    print -rl -- *.log(N.om[1,3])
    print -rl -- src/**/*.(go|rs)(N.)

Use `setopt extendedglob` for component patterns such as `^README`
(any name except README), `*~*.bak` (exclude backups), `a#` (zero or
more copies of a) and `[0-9]##` (one or more digits). The same operators
work in simple `case` and `[[ ... ]]` patterns. Quote literal operators.
The `(#i)` flag enables case-insensitive matching within a component.
Group alternatives with parentheses. Groups can nest and can take a
repetition suffix with `extendedglob` enabled.

    print -rl -- ((src|test)|lib).go(N.)
    [[ $name = (src|lib).go ]] && print "$name"
    setopt extendedglob
    [[ $value = (ab|cd)## ]] && print matched

For substitutions inside groups, exclusions spanning directories, locale-specific
sorting or the full set of glob flags and qualifiers use `rlsh --zsh`.

Native mode supports simple literal
lists in `for x (one two) { print "$x"; }`. Use `rlsh --zsh` for full
Zsh grammar, plugins and advanced redirections.
`set --` and `shift` change the
current positional arguments. Use `<<< "$text"` to send a string with a
trailing newline to a command.

Native `[[ ... ]]` supports string and decimal integer comparisons, common
file checks, glob patterns, Go regular expressions and short-circuit logic.
In `case` and on the right of `[[ ... == ... ]]`, array subscripts select
values before pattern matching. Wildcards in those values are literal
by default. Use `${~p}` to treat a parameter as a pattern. For example,
after `p='*.go'`, `[[ main.go == ${~p} ]]` matches and `print -rl -- ${~p}`
lists matching files. The forms `"${~p}"` and `${~~p}` keep the wildcard
literal. The same switch works in array filters such as `${files:#${~p}}`,
prefix and suffix removal, and replacement. With `s=foo` and `p='f*'`,
`${s##$p}` keeps `foo`, `${s##${~p}}` removes it, and `${s/${~p}/X}` yields `X`.
When you quote an array, these operations act on the joined text. Use
`"${files[@]##${~p}}"` to trim each element separately.
For example, `[[ $file == "$paths[1]"/* ]]` matches a child path even
when the directory name contains brackets.
`(( ... ))` evaluates integer arithmetic. A result of zero returns status 1.
Use a prefix increment if a loop starts at zero under `set -e`.
In ordinary command arguments, `$(( ... ))` returns the decimal result.
It accepts hexadecimal, binary and explicit base literals such as `16#FF`.
Scalar writes take effect in order. With `n=3`, `print $((n++)) $n` prints
`3 4`. The unselected branches of logical and conditional operators skip
arithmetic writes. Explicit nested expansions run before the outer calculation.

Array reads use one-based indexing. With `a=(11 22 33)`, each of `a[2]`,
`$a[2]` and `${a[2]}` gives 22 inside an arithmetic expression. Use
`(( $a[(I)$value] ))` to test for a match. The last matching position
is positive and a failed search returns zero.

    n=0
    while (( n < 3 )); do
        (( ++n ))
        print "$n"
    done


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

### Variables, arrays and paths

Ordinary assignments create shell variables. Use `export NAME` to pass
one to external commands. A name inherited from the environment stays
exported when reassigned. Use `unset NAME` to remove it. In a function,
`local` and `typeset` give the function and its callees a temporary binding.

Declare an integer with `integer n=2`, `typeset -i n=2` or
`local -i n=2`. Assignments such as `n='(n + 1) * 3'` use arithmetic and
`n+=4` adds four. Use `typeset +i n` to return to string assignments.
Use `typeset -i 16 n=255` to print `16#FF`. Bases 2 through 36 work with
`-i BASE` and `-iBASE`. Without a specified base, an explicit literal such
as `0xff`, `0b11` or `8#17` sets the output base for later assignments.
Ordinary leading zeroes stay decimal. A sign can follow the base marker,
as in `16#-ff`. Bare `0x`, `0b` and `16#` select zero in the specified base.
A following sign is an operator, so `0x-10` subtracts decimal ten.
When the magnitude exceeds the signed integer range,
literal input warns and keeps the longest prefix that fits. Computed
integer results still wrap. Assignment expressions can use numeric
scalar names. They cannot run commands, write other variables or evaluate
expressions stored in those names. The separate `bind n:int`
command still requires a decimal value.

Use `bindkey` in your native profile to configure the line editor.
For example, `bindkey '^Xb' backward-char` moves left on Ctrl-X then b.
The macro `bindkey -s '^Xg' 'git status'` inserts text. Adding `^M`
to the macro accepts the line. Use `bindkey -r '^Xg'` to unbind it
or `bindkey -d` to reset the keymaps. Select basic vi editing with
`bindkey -v` and switch back with `bindkey -e`.

Keymap listings describe the Zsh 5.9 tables and your changes. The native
editor uses Readline defaults plus explicit main-map bindings for
cursor movement, deletion, history, completion, search and macros.
It waits up to 400 ms for a longer binding. Ctrl-C remains available
to cancel input.

In Emacs mode, Up and Down (Ctrl-P and Ctrl-N) visit consecutive
identical commands separately during the session. Each position
retains its edits until you submit or cancel the line. Moving
forward past the newest command restores your draft. Incremental
search, vi mode and the saved history file use Readline's duplicate
handling.

Use `zle -A .backward-char left` and `bindkey '^Xb' left` to bind
an alias of a supported editor action. The dotted name refers to the
original built-in. Inspect definitions with `zle -lL` or
`print $widgets[left]` and remove an alias with `zle -D left`.

In the main Emacs keymap, bind a shell function to edit a single
line. For example, press Ctrl-X followed by 'p' to insert the current
directory as a quoted word at the cursor.

~~~zsh
insert_dir() { LBUFFER+=${(q)PWD}; }
zle -N insert_dir
bindkey '^Xp' insert_dir
~~~

Change `BUFFER`, `LBUFFER`, `RBUFFER` or `CURSOR` inside a widget.
The cursor counts characters from zero. Assigning `LBUFFER` moves
it to the end of the new prefix. Inspect `WIDGET`, `WIDGETFUNC`,
`KEYS`, `KEYMAP` and `CONTEXT` during the call. Use `zle accept-line`
to submit the result or `zle send-break` to cancel. Ordinary control
characters and newlines in assignments are rejected. The terminal
stays in editor mode, so use functions that do not read terminal input.

Use `zle -N zle-line-init prepare` to call a function named `prepare`
before editing starts. Register `zle-line-finish` to edit the accepted
line before the shell parses it. Canceling a line skips the finish
widget. Check `CONTEXT` for `start` at the main prompt, `cont` at a
continuation prompt or `vared` when editing a parameter.

A widget can call another user widget with `zle name -- arg1 arg2`.
Both edit the same line. The call returns the function's status.
By default, `WIDGET` and `WIDGETFUNC` describe the original binding.
Use `zle name -w` to expose the called widget's name and function
during the call. Use `-K keymap` to set the temporary `KEYMAP` value,
`-n count` to set `NUMERIC` or `-N` to clear it. Character movement
and deletion use this count. For example, `zle backward-char -n 2`
moves up to two characters left.

Use `zle up-history -n 2` to recall the second most recent command
or `zle down-history` to move forward. The count is independent of
the line length. A move past either end leaves the line unchanged.
Use `zle beginning-of-history` for the oldest available command
and `zle end-of-history` to recover the draft.

In Emacs mode, press Meta-P to search backward and Meta-N to search
forward. Type `git ` first to match commands that start with that
word and a space. The cursor moves to the end of each match.
For a search that keeps the cursor in place and matches everything
to its left, bind a key with
`bindkey '^Xb' history-beginning-search-backward`.
Use `history-beginning-search-forward` for the other direction.

In Emacs mode, you can bind a completion function to a key. For
example, type `print st` and press Ctrl-X followed by C (lowercase)
to complete `staging`.

```zsh
environments() { compadd -- staging production }
zle -C select-environment complete-word environments
bindkey '^Xc' select-environment
```

For simple command words, `compadd` inserts a unique match or
extends the common prefix. Use `-a` for array values and `-k` for
associative keys. Add a prefix with `-P` or a suffix with `-S`.
With `-q -S :`, typing a letter keeps the colon and pressing Enter
removes it. Use `-f` for file names and `-W` for their base directory.

The function can read `words`, `CURRENT` and `compstate[nmatches]`.
It can change `PREFIX` and `SUFFIX` before matching or use `-U` to
skip matching. Set `compstate[insert]` to a positive match number
or `all` to choose what goes into the line. A `-J` group sorts its
matches by text and a `-V` group preserves their order. Display
options such as `-d` and `-X` do not render a choice list.

The registry lists Zsh 5.9 names even when Readline has no matching
action. Use explicit Zsh for the full completion framework, menu
selection, file descriptor handlers and custom vi command maps.

Use `vared -p 'Title> ' title` to edit a parameter at the prompt.
Press Enter to store the edit or Ctrl-C to keep the original value.
Ctrl-D on an empty line offers completion. With `-e` it returns
status 1 and leaves the parameter unchanged. By default, Up and Down stay on
the parameter. Explicit history widgets such as `up-history` can
recall earlier commands. Use `-h` to let Up and Down recall
printable, single-line commands too. The current command then
counts toward `HISTSIZE`.
The editor does not save parameter edits to command history.

Use `-c` to create a scalar, `-ca` for an indexed array and `-cA`
for an associative array. Array edits use `IFS` separators. Within
a word, a backslash quotes a separator or another backslash.
At the start of the line or after separating whitespace, Zsh
consumes one leading backslash and skips any following IFS
whitespace. For example, with the default IFS, `a \ b` gives two
words, while `a\ b` gives one. Quotes are literal.
An associative array needs alternating keys and values.

To keep spaces or empty values intact, edit one entry with
`vared 'items[-1]'` or `vared 'colors[sky]'`. Integer subscripts
also select characters in scalars. The native editor accepts
printable single-line values and uses the main keymap. Widgets
see `CONTEXT=vared`.

Use `vared -i prepare -f finish title` to run a widget before editing
and another before saving. For example, `vared -i beginning-of-line title`
starts at the first character. The finish widget sees the cursor where
you pressed Enter and can change the saved value. Cancelling skips it.
By default, `vared` uses `zle-line-init` and `zle-line-finish` if defined.
An empty widget name skips that hook for this edit.

Use explicit Zsh for computed subscripts, ranges, alternate terminals
and right prompts.

Set `PROMPT` (also `PS1` or `prompt`) to customize the native prompt.
Use `PROMPT2` or `PS2` for continuation lines. For example, put
`PROMPT='%F{green}%1~%f %(?.ok.!%?) > '` in your native profile.
The editor expands these single-line templates after prompt hooks.
It allows generated colors and text styles, filters other terminal
controls and leaves command substitutions literal. Setting an empty
template hides that prompt. Use explicit Zsh for multiline prompts,
right prompts and prompt widgets.

Use `print -P` to expand prompt escapes. For example, after a command,
`print -P '%(?.ok.failed with status %?) in %~'` shows its result and
the current directory. For a parameter, `print -r -- ${(%)message}`
expands percent escapes. The double flag `${(%%)message}` and `print -P`
respect `promptpercent` and `promptbang`. Prompt text stays data.
These forms support common paths, status tests, colors and date formats.
To shorten a path, use `print -P '%12<..<%~%<< ready'`. If the path
exceeds twelve columns, the leading directories give way to `..`.
The closing `%<<` leaves the suffix outside that limit. Use `%12>..>`
to keep the beginning instead. Width tests such as `%(10l.long.short)`
use display columns. Set `COLUMNS` explicitly for predictable wrapping
in scripts without a terminal.
Shell and host names reflect rlsh and the local host. Terminal attributes,
history and widths of complex Unicode text can differ from Zsh. The interactive
editor still uses its own prompt.

Inspect a binding with `typeset -p name` or list matching bindings with
`typeset -mp '*_functions'`. Quote the pattern to keep it intact.
Inspection leaves the binding in its original scope. The listing covers
ordinary scalars, integers, arrays and associative arrays. Ordering may
differ for hash collisions, large parameter tables and associative keys.

Use `typeset -g` inside a function to update a surrounding binding.
Use `typeset -U` to keep the first occurrence of each array element,
including on subsequent appends. `typeset +U` allows duplicates again.
The arrays `path` and `fpath` share values with the colon-separated
scalars `PATH` and `FPATH`. Set `-U` on both names to remove duplicates
when assigning through either name.

    typeset -U path PATH fpath FPATH
    path=(/usr/local/bin $path)
    typeset -gaU plugins=(git git history)

    files=(go.mod "build notes.txt")
    files+=(cmd/relay-shell/main.go)
    print -r -- "$files[2]"
    print -r -- "$files[-1]"
    print -rl -- "${files[@]}"

Indexes start at one. Use negative indexes to count from the end. Use
`$#files` for the element count. A scalar subscript selects a character.
Use decimal indexes, variables or integer expressions such as `$files[i+1]`.
On reads, `$files[i++]` selects the current element and then increments
`i`. Use `$files[$((i+=2))]` to advance by two before selecting an element.
Explicit `$((...))` expansions use the shell's integer arithmetic. The
surrounding index expression supports parentheses, arithmetic and bitwise
operators with signed 32-bit intermediate results.
A variable used as an index must hold a number. Native arrays hold up to
65,536 elements. Use a standalone assignment to update an element.

For an associative array, use an element of another array as the key.
For example, after `typeset -A colors` and `names=(sky grass)`, set
`colors[$names[1]]=blue` and read it with `print -r -- "$colors[$names[1]]"`.
The inner index can be a positive or negative decimal integer.

Use `${files[(r)*.go]}` for the first matching element and
`${files[(R)*.go]}` for the last. The corresponding `(i)` and `(I)`
forms return a one-based index. A failed forward search returns one
past the end and a failed backward search returns zero. A pattern can
come from a variable, as in `${files[(i)$pattern]}`.

For associative arrays, `(i)` matches keys and `(r)` matches values.
Use `(k)` to treat each key as a pattern and return the first matching
value. The uppercase forms return all matches. For example,
`${handlers[(K)$service][1]}` selects the first matching handler.
A second numeric subscript can select a range such as `[1,2]`.
Matches follow the table's enumeration order. Scalar
searches support literal substrings. Search subscripts are read-only.
Use a variable for patterns that need shell quoting or substitutions.

    typeset -A builds=(mac ready linux pending)
    key=linux
    builds[$key]=running
    print -r -- "$builds[mac]" "$builds[$key]"
    print -rl -- "${(ok)builds}"
    print -r -- "${builds[other]:-unknown}"

Associative arrays accept key/value pairs and individual updates. A bare
key is literal. Use a variable for keys containing spaces or punctuation.
Use `unset 'builds[linux]'` to remove one entry. Use `${+builds[mac]}`
to test whether a key exists. Native enumeration uses key order, which can
differ from Zsh. Use `(ok)` for sorted keys or `(ov)` for sorted values.

Common parameter flags include `(U)` and `(L)` for case conversion,
`(o)` and `(O)` for sorting, `(u)` for unique values and `(@)` to
preserve separate quoted fields. Use `${(j:,:)files}` to join with commas
or `${(s:,:)text}` to split. The flags `(F)` and `(f)` join and split on
newlines. Defaults run only when selected. For example, `${(U)name:-guest}`
returns `GUEST` if `name` is unset or empty. Use `${name:=guest}` to
assign a scalar default, or `${name:?missing name}` to stop with an error.

Use `${(C)name}` to capitalize each word. For example, `foo_BAR` becomes
`Foo_Bar`. Digits continue a word. When you combine `U`, `L` and `C`,
the last flag selects the conversion. Native case conversion uses Unicode
rules. Use `rlsh --zsh` for locale-specific byte handling.

With `text='one  two'`, `${(w)#text}` counts two words and `${(W)#text}`
counts three fields, including the empty field between spaces. The count
uses `IFS` unless you specify a separator. For `text='a,,b,'`,
`${(ws:,:)#text}` counts three fields including the last empty one, and
`${(Ws:,:)#text}` counts all four. Array counts sum across elements.
Put `p` before `j` or `s` to decode escapes in a literal separator.
For example, `"${(pj:\t:)files}"` joins names with tabs.

With `files=(run10 run2 run1)`, `${(on)files}` gives `run1 run2 run10`.
Use `(On)` for descending numeric order, `(oi)` to ignore case, and
`(Oa)` to reverse the array in its original order. Use `(o-)` to include
minus signs in numbers. Native sorting compares each digit group in
turn and keeps the input order for equal keys. Use `rlsh --zsh` for
locale-specific ordering or to match Zsh exactly on case ties and
strings with multiple signed numbers such as `-10-1`.

Use `${(t)name}` to inspect a parameter. For example, a local indexed
array reports `array-local` and an exported scalar reports `scalar-export`.
An unset name returns an empty string unless `nounset` is active.

Use `${(P)ref}` for indirect lookup. With `ref=files` and `files=(one two)`,
`${(Pt)ref}` reports `array` and `${(P)${ref}[2]}` returns `two`.
For an array of names, `${(P)refs[2]}` looks up the second name.
Native lookup reads the leading name, positional or special parameter and
one adjacent subscript. For example, a reference containing files[2] selects
the second element. Numeric indices support read-only arithmetic. Lookup
does not run commands or update counters embedded in a reference.
Use Zsh for complete special parameter attributes.

Use `${(z)line}` to split command text into words and operators, keeping
the original quotes. Use `${(Q)${(z)line}}` to remove one layer of quoting
from each word. With `line='echo "two words"'`, this returns two fields,
`echo` and `two words`. The text is never executed. Native splitting
handles common operators, quotes and balanced substitutions up to 128
levels. Use Zsh for complete shell grammar, heredocs and advanced escapes.

Use a nameless default to transform a literal or an expansion. For example,
`${(U):-guest}` returns `GUEST` and `${${:-foo}#f}` returns `oo`.
Filter an array with `${files:#*.tmp}` to drop matches or `${(M)files:#*.go}`
to keep matches. Inside double quotes, use `${(@M)files:#*.go}` to match
each file separately. With a second array named `skip`, `${files:|skip}`
excludes its members and `${files:*skip}` keeps them.

An array range such as `${items[2,-1]}` includes both endpoints. A slice
such as `${items:1:2}` uses a zero-based offset and a length. Use
`${items##*/}` to strip directory prefixes from each element.

Nest braced parameters to combine transformations. For example,
`${(j:,:)${(o)files}}` sorts the array and joins its elements with commas.
`${${file:t}:r}` removes the directory and the final extension.
Double quotes can join the inner array before the outer operation.
Use `(@)` on the inner array to preserve separate fields inside quotes.

Native nesting accepts simple parameter operands up to 16 levels deep
and 4,096 bytes. Use Zsh for quoted source or command substitutions
inside a nested operand, side effects in write subscripts, assignment to
an array element through a default, and full locale semantics.

    file=logs/build.out
    print -r -- "${file:h}" "${file:t}" "${file:r}" "${file:e}"

This prints `logs build.out logs/build out`. The modifiers select the
directory, filename, path without the last extension and extension.
Use `:a` to make a nonempty path absolute and clean up `.` and `..`.
Use `:A` to also follow symbolic links in the existing part of the path.
For example, if `link` points to `src`, then with `p=link/new`,
`${p:a}` ends in `/link/new` and `${p:A}` ends in `/src/new` even if
`new` does not exist.

Use `:q` to quote special characters and `:Q` to remove one quoting
layer. The flags `${(q)x}`, `${(qq)x}`, `${(qqq)x}` and `${(qqqq)x}` use
backslashes, single quotes, double quotes and dollar-single quotes,
respectively. For an empty value, `:q` leaves it empty and `(q)` emits
two single quotes.

Use `${(q-)x}` to quote only where needed. `${(q+)x}` also makes
control bytes such as tabs and newlines visible. In a C locale this
can escape individual bytes in UTF-8 text.

Use `${(b)x}` to escape pattern characters while leaving spaces alone.
For example, `x='a*b'; pat=${(b)x}; [[ $x = ${~pat} ]]` matches a
literal asterisk. This flag does not quote a command for execution.

Use `:s/old/new/` to replace the first literal match and `:gs/old/new/`
to replace every match. Use `&` in the replacement for the matched text.
For example, with `p=src/src`, `${p:gs|src|lib|}` yields `lib/lib`.
Replacement text is data. Command-like operands can produce different
diagnostics in Zsh. Use `:&` or `:g&` to repeat the previous substitution
once or globally. Use `:s//new/` to reuse just the search text. A function
shares this history with its caller. A subshell gets its own copy.

Use `:u` for uppercase and `:l` for lowercase. These modifiers also work
after array subscripts. For example, with `files=(logs/build.out src/main.go)`,
`"$files[1]:t:r"` gives `build`. Use `"$files[@]:t"` to get each filename
separately. With `"$files[*]:t"`, Zsh joins the paths before taking the
filename, so the result is `main.go`.
Use `print -r -- "$value"` to preserve backslashes and leading dashes.
Use `print -rl -- "$@"` to print one argument per line.

Use `source ./settings.rlsh` or `. ./settings.rlsh` to run a trusted file
in the current shell. Use `return` to leave the sourced file. `eval`
executes text as code. Pass untrusted values as arguments instead.

The separate `bind` command supports int, bool, str and json. Unset a
name to change its type. The single-line `fn` form runs in a separate
native process and passes parameters as data.

### Pipeline status

The last stage sets the default status. Use `set -o pipefail` to return
the rightmost nonzero status, or zero when every stage succeeds. Use
`set +o pipefail` to restore the default. Immediately after a pipeline,
`print -r -- "$? $pipestatus"` shows the overall status and stage codes.
Use `$pipestatus[1]` for the first stage. Native mode also accepts
`PIPESTATUS`.

Journal entries retain individual stage statuses either way. In the native
terminal, use Tab, Ctrl-R, Ctrl-Z, jobs, bg, fg, and Ctrl-C. In scripts, start a pipeline with a trailing `&`. Save `$!` before
starting another job. It identifies the last process in that pipeline.

    check_source >source.log &
    first=$!
    check_tests >tests.log &
    second=$!
    wait "$first" || print -u2 'source check failed'
    wait "$second" || print -u2 'tests failed'

Use `zmodload` to list loaded native modules. A builtin such as
`ulimit` loads just its own feature on first use. To enable the whole
native resource module, run `zmodload zsh/rlimits`. Inspect its features
with `zmodload -Fl zsh/rlimits` or test for an enabled builtin with
`zmodload -Fe zsh/rlimits +b:ulimit`. Removing an active feature with
`zmodload -F zsh/rlimits -b:ulimit` hides the command. Use `+b:ulimit`
to restore it or unload the module with `zmodload -u zsh/rlimits` to
restore automatic loading.

Use `print -s 'print hello'` to add an event and `history -n` to list
events without numbers. `fc -l` accepts event ranges and `-m` patterns.
`fc -R file` reads a regular file up to 16 MiB. Listing or importing an
event does not run it. `r`, `fc -s` and `fc -e -` execute selected commands.
Use `fc -p` and `fc -P` to push and restore a separate history, or
`fc -ap` inside a function to restore on return. Use explicit Zsh for
external history editors, cross-shell history, file export and full
interactive history expansion.

Use `echoti colors` to query color support or `echoti cup 2 3` to position
the cursor. The termcap equivalents are `echotc Co` and `echotc cm 2 3`.
Inspect raw templates in the read-only `$terminfo` and `$termcap` tables.
The native shell uses the system database through `/usr/bin/infocmp`
and expands numeric parameters with `/usr/bin/tput`. It ignores custom
database paths. Use explicit Zsh for private databases.

The native registry covers `zsh/main`, `zsh/rlimits`, `zsh/termcap`,
`zsh/terminfo` and the implemented
features of `zsh/parameter` and `zsh/zutil`. The entries for `zsh/zle`
and `zsh/complete` track dependencies only. No shared objects are loaded.
Use explicit Zsh mode for external modules and the full Zsh line editor.

Use `ulimit -a` to see soft resource limits and `ulimit -Ha` for ceilings.
For example, `ulimit -n 128` sets the open file limit for the shell and
its children. A hard-only change such as `ulimit -Hc 40` takes effect in
children. Setting the soft limit also applies that ceiling to the shell.
An unprivileged shell cannot raise a ceiling once the kernel applies it.
Keep enough descriptors available for the shell's scratch files and pipes.

Use `limit` to list resources by name. For example, `limit cputime 2:30`
sets a CPU budget of 150 seconds for child commands. Size limits default
to KiB and accept `k`, `m` and `g` suffixes. Use `limit -h` for ceilings,
`unlimit cputime` to restore the soft limit to its ceiling, and `limit -s`
to apply all pending limits to the current shell.

Use `wait` without arguments to join all background jobs. Native scripts
retain up to 4,096 completed statuses for later PID waits. Use `jobs`
to list running jobs. Use `kill -0 %1` to check a job, `kill -TERM %1` to
signal it and `wait %1` to collect its status. Script job selectors target
the remaining stages of the pipeline. Terminal job selectors target its
process group. Use `kill -l` for names and `kill -l 143` to decode a status.
Terminal job control via `fg` and `bg` requires
the interactive prompt. Label a single foreground pipeline.
Tab completes commands from PATH, including after a pipe, and quotes
spaces in file names. Type a leading dot to include hidden files.
A comma starts a Flow query.

Use `ttyctl -f` to restore terminal settings after each interactive command
line. Commands on the same line still see one another's changes. Use
`ttyctl -u` to let changes persist again. Run `ttyctl` to see the current mode.

## Recover a Relay job

Suppose your connection dropped during a remote check. If you already submitted it, skip to `work jobs` below. To start a new check from either prompt, use

    work on @TAB_UUID /absolute/build/dir 'json build.jsonl | check code == 200'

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
`work save 'Review router registration for /refunds and cite its source file'`.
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

## Comparing JSON snapshots

### Input files

Each input file contains one JSON object per HTTP path. The check compares
the set of paths and the response code for each path. It requires unique
paths in each file. Start in your usual shell.

The example uses a new directory and persistent local snapshots. If you have
already used `routes`, `prod`, `rc` or `fixed`, substitute fresh names throughout.

    example=$(mktemp -d) && cd "$example"

After the directory change succeeds, create the reports and start rlsh.

    printf '%s\n' '{"path":"/orders","code":200}' > live.jsonl
    printf '%s\n' '{"path":"/refunds","code":200}' >> live.jsonl
    printf '%s\n' '{"path":"/orders","code":200}' > build.jsonl
    printf '%s\n' '{"path":"/invoices","code":200}' >> build.jsonl
    rlsh native

### Capture both reports

Enter each command on its own line at the native prompt. The leading
colon labels an attempt. The name after `save` identifies its data.

    goal routes 'Preserve every live API route'
    :live flow 'json live.jsonl | check code == 200 | save prod'
    :build flow 'json build.jsonl | check code == 200 | save rc'
    compare

Both checks pass because each file contains at least one row and every
row has code 200. Neither check compares the files.

### Check the contract

    flow 'diff prod rc path | select change key'
    :contract flow 'diff prod rc path | count | check count == 0'
    compare

The diff shows two changes. Here are the relevant columns.

    change     key
    "added"    "/invoices"
    "removed"  "/refunds"

The diff command succeeds because it computed the differences. The
`contract` attempt **fails with exit 1** because the release allows zero
differences. The files alone cannot distinguish a missing route from
a missing probe.

    work next 'Verify /refunds in the router and check the probe list'
    exit

### Resume in a fresh shell

Start `rlsh native` again. Select the same goal and read the saved reports.

    goal routes
    work status
    compare
    flow 'diff prod rc path | select change key'

You can run these commands from another directory. The goal remembers
your next step. Flow reads the snapshots, even if a build has since
replaced the reports. Use `brief` to find the original directory.

### Verify the fix

Create a third file with the same rows as live.jsonl in reverse order.
Run these commands in the original example directory.

    printf '%s\n' '{"path":"/refunds","code":200}' > verified.jsonl
    printf '%s\n' '{"path":"/orders","code":200}' >> verified.jsonl
    :retest flow 'json verified.jsonl | check code == 200 | save fixed'
    :parity flow 'diff prod fixed path | count | check count == 0'
    compare

The order changed, but both keys and values match. Look for zero changes
and a passing `parity` attempt. Only then record the decision.

    work stop done 'Verified the same paths and codes' parity
    work status
    exit

The failed attempt remains visible. This proves equality of the supplied
rows. It cannot establish the completeness of your probe list or response
body compatibility. The files, goal and snapshots remain on disk.

### Record a test run

In a Go checkout, use plain `rlsh` to investigate a failure that only
appears when tests run together. Replace the test name with your own.

    goal isolation 'Does TestCheckout depend on test order?'
    :alone go test -count=1 -run '^TestCheckout$' .
    :suite go test -count=1 -shuffle=on .
    compare

If the suite fails, copy the numeric seed printed by Go. Use `again suite`
to edit the command, replace `on` with that seed and give the replay a fresh
label. Keep the seed in the command because the journal omits stdout.
A repeatable suite failure still needs isolation before you can attribute
it to test order.

    work json | flow 'json - | where verdict == failed | select label command'
    work next 'Reduce the failing suite with the same shuffle seed'

To share a summary, [preview a handoff](#relay-and-chitta-handoff).

## Daily use

This section covers the compatibility prompt. Start it with `rlsh zsh`.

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
data. You can also put a standalone comma after a top-level semicolon
on the same line, as in `cd logs; , files | count`. Everything after that
comma through the end of the line is query text, including any further
semicolons. Shell expansions and redirections do not run in that text.
Use a new line for the next command. In scripts use the sibling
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

History queries fail explicitly above 10,000 snapshots. A successful
`save` commits before it prints rows. If the reader closes its pipe early,
Flow warns and treats the save as successful. Check `from NAME` before
retrying a save after an output error.

The interactive table is a shortened preview. Strings appear in quotes.
A bare dot marker (`·`) means the field is missing. Pipe to get JSON or use
`--json`. A bare `relay-sh` opens a query-only prompt. Use Ctrl-D to leave.

## Remote work and handoffs

Running rlsh inside an SSH session uses that host's tools and home. From
the Mac, `flow --on compute01 'ps | sort rss_kb desc | take 5'` uses system
SSH in batch mode with known host keys for a fixed process listing. Filters
run locally. It requires a working SSH configuration and noninteractive
authentication. The option does not run arbitrary remote shell expressions.

To involve a chosen adapter, review the rows first, then explicitly run
`flow --ask /absolute/trusted-adapter 'Explain' 'from rc | select path code'`.
The adapter receives a JSON object with question and rows on stdin. Its
stdout is displayed as data. It runs with your permissions and environment,
may access files and the network and can leave child processes. Questions
are visible in process arguments. No agent is contacted by normal queries.

## Storage and recovery

A stop refuses new attempts. Commands admitted before the stop can still
finish and record their results. An interrupted attempt may leave a hidden
`.pending-rlsh-…` file in the goal’s runs directory. This file is not
evidence of success. Check the original job before running it again.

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

## Relay and Chitta handoff

After a failed contract check, you can ask a colleague to verify the probe
list. In the active goal, inspect the packet locally first.

    work packet 'Verify /refunds against the deployed router and probe list'

If the summary is safe to share and Chitta is configured, save it.

    work save 'Verify /refunds against the deployed router and probe list'
    work saved

In the receiving shell, replace KEY with the returned identifier.

    work inspect KEY
    work resume KEY
    work status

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
Plain `-c`, `run` and piped input inherit the parent environment and skip both files.
`rlsh -lc PROGRAM` loads the same native profile as `rlsh --profile -c PROGRAM`
and sets the shell's `login` option. Use `-flc` to set it without loading the
profile. Neither invocation reads system Zsh login files.

When Relay starts the native shell with its absolute launcher directory
(`RELAY_SHIMS`) first in `PATH`, the shell restores that priority after
`init.rlsh`. To opt out, unset `RELAY_SHIMS` or remove the directory from
`PATH` in the profile.

Use `exit` or `bye` to leave the shell. The `logout` builtin requires the
`login` option. An optional status argument is an arithmetic expression.
Functions and EXIT traps see the signed result. The parent process receives
its low eight bits.

Use `times` to print cumulative user and system CPU time. The first line
covers the shell and the second covers children it has waited for.

Use `rlsh ./check.rlsh arg` to run a script by path or `rlsh -- FILE`
to mark an explicit filename. An executable script can start with
`#!/usr/bin/env rlsh`. Use `rlsh -s -- arg` to read a script from stdin
with arguments. For example, `rlsh -euc 'print -r -- "$1"' job value`
enables errexit and nounset.

For agent tasks, pass the executable and arguments separately. Keep variable
data out of the program text. The first argument after the program sets
`$0`, and the next sets `$1`. For example, this prints one path with spaces.

    rlsh -c 'print "$1"' job 'build logs/result.txt'

For pipelines where every stage matters, start the program with
`set -o pipefail` and check its exit status. Use `&&` to chain dependent steps.

    alias ll ls -lh
    alias conda micromamba
    alias mamba micromamba
    conda activate bioinfo
    mamba deactivate

The space-separated aliases above prepend literal arguments once.
For Zsh syntax, use a simple command as the replacement.

    alias ll='ls -lh'
    whence -w ll
    ll
    unalias ll

New shells define `run-help=man` and `which-command=whence`. Use
`unalias` to remove either one or `unalias -a` to remove all aliases.
Script and profile files expand these aliases as each command is read.
A single `-c` program uses the aliases available at its start. Quote a
command name to skip expansion. Use `alias -g` to expand a word anywhere
in a command or `alias -s` to select a command by filename suffix. Alias
replacements support simple command words only. Use `command -v`, `type`, `which`
or `whence` for lookup. Use `command NAME` to run an executable or
`builtin NAME` to bypass a function with the same name.

Use `disable print` to remove a builtin from command lookup and `enable print`
to restore it. Functions and external programs with the same name remain
available. Run `disable` or `enable` alone to list the corresponding builtins.
Use `-m` with quoted patterns to change several names at once. Subshells
inherit the selection and can change it independently.

Use `disable -r NAME` and `enable -r NAME` to change reserved-word lookup.
A disabled word such as `if` can name a command in a subsequent `eval`,
a new interactive command, or the next command read from a file. A single
`-c` or `eval` string retains the grammar it started with.
List the names with `disable -r` or `enable -r`. The arrays `dis_reswords` and
`reswords` expose the same names in table order.

Use `disable -p '*'` to make the star literal in patterns. The question
mark still matches one character. List disabled operators with `disable -p`
and restore the star with `enable -p '*'`. A function can set
`LOCAL_PATTERNS` to restore the caller's pattern settings when it returns.
The operator list includes KSH_GLOB forms for compatibility. Listing a
form does not enable its syntax.

Use `disable -f NAME` to hide a function or autoload and `enable -f NAME`
to restore it. A builtin or executable of the same name can then run while
the function is disabled. List hidden definitions with `disable -f` or read
them from `dis_functions`. Their source paths appear in `dis_functions_source`.

Use `disable -a NAME` for a regular or global alias and `disable -s EXT` for
a suffix alias. List disabled aliases with `disable -a` or `disable -s`.
Use the same flags with `enable` to restore them. The `dis_aliases`,
`dis_galiases` and `dis_saliases` tables retain the disabled definitions.

Use `print -r -- =cat` to print the executable path or `tools==cat:=ls`
to store two paths separated by a colon. Arrays also accept executable
paths, as in `tools=(=cat =ls)`. Quote the leading equals sign
or run `unsetopt equals` to keep it literal. By default a missing program
stops the command list. With `unsetopt nomatch` the word stays literal.

With `setopt MAGIC_EQUAL_SUBST`, ordinary command arguments also expand
paths after the first unquoted equals sign. For example, `print -r -- tool==cat`
prints `tool=` followed by the path to `cat`. In `dirs=~:~/bin`, both tildes
expand. Quote the value to keep the argument literal.

Plugins can check for names before defining a command.

    if (( $+commands[git] && ! $+functions[git-summary] )); then
        git-summary() { command git status --short; }
    fi

Use a simple name or a variable as the key. The native shell exposes
`commands`, `aliases`, `builtins` and `functions` for lookup. Their contents
reflect native definitions and executable search rules. Function text
formatting can differ from Zsh. Use `rlsh --zsh`
for plugins that modify these tables or require Zsh modules.

Set MAMBA_EXE and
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
