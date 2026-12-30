#!/usr/bin/env python3
"""Independent bounded differential test harness comparing /bin/zsh -f and native rlsh.

Focuses on concrete common shell behaviors beyond arrays, word splitting,
source, variable exports, and print:
  1. command_subst  - $(...), backticks, exit statuses, functions/stdin/PID/$? in $(...)
  2. branches       - if/elif/else, !, &&/||, case patterns & fallthrough, [[ ... ]], subshells
  3. quoting        - single, double, $'...', line continuations, ~, braces, glob escapes, =cmd
  4. scripts        - -c argv, stdin scripts, direct FILE invocation, #! shebang, PATH vs builtins
  5. redirection    - >, >>, <, :>, fd dup order, heredocs/herestrings, &>, >|, <>, fd>=3, blocks, multios
  6. loops          - for/while/until, break/continue levels, C-style for, Zsh short for, piped loops, nomatch

Every execution is isolated in a fresh temporary directory tree (HOME, ZDOTDIR,
TMPDIR, script dir, and empty working directory) with bounded timeouts and
process-group cleanup. No differences are masked or normalized away.
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass, field
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from typing import Dict, List, Optional, Sequence, Tuple

CATEGORIES: Tuple[str, ...] = (
    "command_subst",
    "branches",
    "quoting",
    "scripts",
    "redirection",
    "loops",
)


@dataclass(frozen=True)
class Case:
    category: str
    name: str
    description: str
    code: str
    mode: str = "c"  # "c" (-c), "stdin", "direct_file", "shebang"
    args: Tuple[str, ...] = ()
    stdin: bytes = b""


@dataclass(frozen=True)
class Outcome:
    timed_out: bool
    returncode: Optional[int]
    stdout: bytes
    stderr: bytes
    files: Dict[str, bytes] = field(default_factory=dict)

    def to_json(self) -> Dict[str, object]:
        return {
            "timed_out": self.timed_out,
            "returncode": self.returncode,
            "stdout_text": self.stdout.decode("utf-8", errors="surrogateescape"),
            "stdout_repr": repr(self.stdout),
            "stderr_text": self.stderr.decode("utf-8", errors="surrogateescape"),
            "stderr_repr": repr(self.stderr),
            "files": {k: repr(v) for k, v in self.files.items()},
        }


CASES: Tuple[Case, ...] = (
    # -------------------------------------------------------------------------
    # 1. Command substitutions
    # -------------------------------------------------------------------------
    Case(
        category="command_subst",
        name="nested_double_quotes",
        description="Nested $(...) substitutions with independent inner double quoting",
        code=r"""printf '<%s>\n' "$(printf 'outer:%s' "$(printf 'inner space')")" """,
    ),
    Case(
        category="command_subst",
        name="backticks_and_quotes",
        description="Backtick command substitution preserving multi-word output in quotes",
        code=r"""x=`printf '%s-%s' one "two words"`; printf '<%s>\n' "$x" """,
    ),
    Case(
        category="command_subst",
        name="trailing_newline_stripping",
        description="Strip all trailing newlines from $(...) while keeping internal newlines",
        code=r"""x=$(printf 'line1\n\nline2\n\n\n'); printf '<%s>\n' "$x" """,
    ),
    Case(
        category="command_subst",
        name="exit_status_assign_vs_arg",
        description="Bare assignment keeps $(...) exit code; command call uses command exit code",
        code=(
            r"""x=$(printf 'v'; exit 7); s1=$?; """
            r"""printf '%s:%d:' "$x" "$s1"; """
            r"""printf '%s:' "$(printf 'w'; exit 9)"; """
            r"""printf '%d\n' "$?" """
        ),
    ),
    Case(
        category="command_subst",
        name="case_paren_and_comment",
        description="Unbalanced case pattern ')' and '#' comment inside $(...)",
        code=(
            "x=$(case b in a) printf no;; b) printf yes # comment inside subst\n"
            ";; esac)\n"
            'printf "<%s>\\n" "$x"\n'
        ),
    ),
    Case(
        category="command_subst",
        name="inherit_shell_function",
        description="Command substitution calling a shell function defined in the parent shell",
        code=r"""greet() { printf 'hi:%s' "$1"; }; out=$(greet world); printf '<%s>\n' "$out" """,
    ),
    Case(
        category="command_subst",
        name="inherit_prior_status",
        description="Command substitution sees parent's prior $? at entry",
        code=r"""(exit 17); out=$(printf '%d' "$?"); printf '<%s>\n' "$out" """,
    ),
    Case(
        category="command_subst",
        name="preserve_parent_pid",
        description="$$ inside $(...) expands to the parent shell PID",
        code=r"""p=$$; c=$(printf '%s' "$$"); if [ "$p" = "$c" ]; then printf 'same\n'; else printf 'different\n'; fi""",
    ),
    Case(
        category="command_subst",
        name="inherit_standard_input",
        description="Command substitution inherits standard input when unredirected",
        code=r"""out=$(cat); printf '<%s>\n' "$out" """,
        stdin=b"piped-into-cmdsub\n",
    ),
    Case(
        category="command_subst",
        name="chained_inline_assignment",
        description="Later inline assignment $(...) observes earlier assignment on the same line",
        code=r"""A=alpha B=$(printf '%s-beta' "$A"); printf '<%s><%s>\n' "$A" "$B" """,
    ),

    # -------------------------------------------------------------------------
    # 2. Branches
    # -------------------------------------------------------------------------
    Case(
        category="branches",
        name="if_elif_multi_stmt_cond",
        description="Multi-statement if/elif conditions and zero status on untaken if",
        code=(
            r"""if true; false; then printf 'bad\n'; """
            r"""elif false; true; then printf 'elif-hit\n'; """
            r"""else printf 'else\n'; fi; """
            r"""if false; then printf 'nope\n'; fi; """
            r"""printf 'status=%d\n' "$?" """
        ),
    ),
    Case(
        category="branches",
        name="negation_and_or_shortcircuit",
        description="Negation (!) pipeline status and left-associative && / || short-circuiting",
        code=(
            r"""! true | false; s1=$?; """
            r"""! false && printf 's1=%d,neg=%d ' "$s1" "$?"; """
            r"""false && touch skipped || printf 'or '; """
            r"""true || touch skipped && printf 'and\n'"""
        ),
    ),
    Case(
        category="branches",
        name="case_glob_and_leading_paren",
        description="case matching with leading '(' alternation, char classes, and quoted '*'",
        code=(
            r"""for w in b 7 '*' other; do """
            r"""case "$w" in """
            r"""(a|b) printf 'ab ';; """
            r"""([0-9]) printf 'num ';; """
            r"""('*') printf 'star ';; """
            r"""(*) printf 'rest ';; """
            r"""esac; done; printf '\n'"""
        ),
    ),
    Case(
        category="branches",
        name="double_bracket_logic_and_regex",
        description="[[ ... ]] pattern vs literal comparison, regex =~, and short-circuiting",
        code=(
            r"""v='file_12.log'; """
            r"""[[ $v == file_*.log && $v != 'file_*.log' && $v =~ ^file_[0-9]+\.log$ && ( -n $v || -n $(touch bad) ) ]] """
            r"""&& printf 'matched\n'"""
        ),
    ),
    Case(
        category="branches",
        name="case_fallthrough_amp",
        description="Unconditional case fallthrough with ;&",
        code=r"""case x in x) printf 'first:' ;& y) printf 'second\n' ;; *) printf 'other\n' ;; esac""",
    ),
    Case(
        category="branches",
        name="case_continue_zsh_bar",
        description="Zsh case pattern continuation with ;|",
        code=r"""case ab in a*) printf 'prefix:' ;| *b) printf 'suffix\n' ;; *) printf 'none\n' ;; esac""",
    ),
    Case(
        category="branches",
        name="subshell_inherits_func_and_status",
        description="Subshell (...) inherits parent shell functions and prior $?",
        code=r"""helper() { printf 'fn:%s\n' "$1"; }; (exit 5); (s=$?; helper "$s")""",
    ),

    # -------------------------------------------------------------------------
    # 3. Quoting
    # -------------------------------------------------------------------------
    Case(
        category="quoting",
        name="single_double_backslash_rules",
        description="Single quotes stay literal; double quotes escape only special chars",
        code=r"""v=ok; printf '<%s><%s><%s><%s>\n' '$v\"`\\' "$v\"\`\\" "a\zb" "end$" """,
    ),
    Case(
        category="quoting",
        name="ansi_c_dollar_single_quotes",
        description="ANSI-C $'...' escapes for tab, newline, hex, octal, quote, and backslash",
        code=r"""printf '<%s>\n' $'tab\there\nhex=\x41,oct=\102,q=\'\\'""",
    ),
    Case(
        category="quoting",
        name="backslash_line_continuation",
        description="Backslash-newline elision in double-quoted and unquoted words vs single quotes",
        code="printf '<%s><%s><%s>\\n' \"hel\\\nlo\" wor\\\nld 'lit\\\neral'\n",
    ),
    Case(
        category="quoting",
        name="adjacent_segments_and_empty_words",
        description="Empty quoted arguments and adjacent mixed-quote segments",
        code=r"""v='x y'; printf '<%s>' "" '' a'b c'"$v"'!'; printf '\n'""",
    ),
    Case(
        category="quoting",
        name="tilde_and_brace_quoting",
        description="Unquoted ~ and {1,2} expand while quoted forms remain literal",
        code=r"""printf '<%s>' ~ "~" '~' a{1,2}b "a{1,2}b"; printf '\n'""",
    ),
    Case(
        category="quoting",
        name="backslash_escaped_glob_chars",
        description="Backslash-escaped '*' and '?' match literal filenames without globbing",
        code=r"""touch 'a*b' acb 'a?b'; printf '<%s>' a\*b a\?b "a*b" 'a?b'; printf '\n'""",
    ),
    Case(
        category="quoting",
        name="zsh_leading_equals_command_path",
        description="Unquoted leading =cmd path expansion in Zsh vs quoted '=cmd' and \\=cmd",
        code=r"""printf '<%s><%s><%s>\n' =sh '=sh' \=sh""",
    ),

    # -------------------------------------------------------------------------
    # 4. Scripts
    # -------------------------------------------------------------------------
    Case(
        category="scripts",
        name="positional_ten_and_shift",
        description="Positional parameters $0, $#, $1, ${10}, ${11}, and shift in -c scripts",
        code=(
            r"""printf '0=%s,n=%d,1=%s\n' "$0" "$#" "$1"; """
            r"""set -- p1 p2 p3 p4 p5 p6 p7 p8 p9 p10 p11; """
            r"""printf '%s:%s:%s:%d\n' "$1" "${10}" "${11}" "$#"; """
            r"""shift 9; printf '<%s>' "$@"; printf '\n'"""
        ),
        args=("runner", "first arg", ""),
    ),
    Case(
        category="scripts",
        name="stdin_multiline_early_exit",
        description="Multiline script on stdin stops immediately at exit without running trailing lines",
        mode="stdin",
        code=(
            "# Leading comment\n"
            "v=ready\n"
            "if [ \"$v\" = ready ]; then\n"
            "  printf 'stdin-ok\\n'\n"
            "fi\n"
            "exit 13\n"
            "touch should_not_exist\n"
            "printf 'unreachable\\n'\n"
        ),
    ),
    Case(
        category="scripts",
        name="path_executable_helper_script",
        description="Executing a chmod +x child script discovered via PATH",
        code=(
            "mkdir bin\n"
            "cat >bin/helper <<'EOF'\n"
            "#!/bin/sh\n"
            "printf 'helper:%d:<%s><%s>\\n' \"$#\" \"$1\" \"$2\"\n"
            "EOF\n"
            "chmod +x bin/helper\n"
            "PATH=\"$PWD/bin:$PATH\" helper 'two words' ''\n"
        ),
    ),
    Case(
        category="scripts",
        name="strict_errexit_exempt_and_fatal",
        description="set -euo pipefail suspends errexit inside if-condition function and aborts on failed pipe",
        code=(
            "set -euo pipefail\n"
            "probe() {\n"
            "  false\n"
            "  printf 'in-cond '\n"
            "}\n"
            "if probe; then\n"
            "  printf 'branch-ok '\n"
            "fi\n"
            "false || printf 'recovered\\n'\n"
            "false | true\n"
            "printf 'unreachable\\n'\n"
        ),
    ),
    Case(
        category="scripts",
        name="direct_script_file_invocation",
        description="Standard SHELL script.sh ARG... invocation without 'run' subcommand",
        mode="direct_file",
        code='printf "script:%s:%d:<%s><%s>\\n" "$0" "$#" "$1" "$2"\n',
        args=("hello world", ""),
    ),
    Case(
        category="scripts",
        name="shebang_direct_execution",
        description="Direct execution of a chmod +x script using #!<shell> shebang",
        mode="shebang",
        code='printf "shebang:%d:<%s>\\n" "$#" "$1"\n',
        args=("arg one",),
    ),
    Case(
        category="scripts",
        name="journal_keyword_shadows_path_tool",
        description="External executable named 'compare' on PATH vs native journal builtin interception",
        code=(
            "mkdir bin\n"
            "cat >bin/compare <<'EOF'\n"
            "#!/bin/sh\n"
            "printf 'external-compare:%s:%s\\n' \"$1\" \"$2\"\n"
            "EOF\n"
            "chmod +x bin/compare\n"
            "PATH=\"$PWD/bin:$PATH\" compare left right\n"
        ),
    ),

    # -------------------------------------------------------------------------
    # 5. Redirection
    # -------------------------------------------------------------------------
    Case(
        category="redirection",
        name="truncate_append_input_colon",
        description=">, >>, <, and :> file truncation",
        code=(
            r"""printf 'first\n' >log; printf 'second\n' >>log; """
            r"""tr a-z A-Z <log >upper; : >log; """
            r"""printf '%s:%s' "$(wc -c <log | tr -d ' ')" "$(cat upper)" """
        ),
    ),
    Case(
        category="redirection",
        name="fd_duplication_ordering",
        description="Order-sensitive 2>&1 before vs after >file, plus separate >out 2>err",
        code=(
            r"""sh -c 'printf out; printf err >&2' >all 2>&1; """
            r"""s=$(sh -c 'printf out; printf err >&2' 2>&1 >only_out); """
            r"""sh -c 'printf o2; printf e2 >&2' >o2 2>e2; """
            r"""printf 'all=%s|swap=%s|only=%s|o2=%s|e2=%s\n' "$(cat all)" "$s" "$(cat only_out)" "$(cat o2)" "$(cat e2)" """
        ),
    ),
    Case(
        category="redirection",
        name="heredoc_quoted_dash_herestring",
        description="Expanding <<EOF, quoted <<'EOF', tab-stripped <<-EOF, and <<< here-string",
        code=(
            "v=42\n"
            "cat <<EOF\n"
            "expand=$v\n"
            "EOF\n"
            "cat <<'EOF'\n"
            "literal=$v\\n\n"
            "EOF\n"
            "cat <<-EOF\n"
            "\t\tindented=$v\n"
            "\tEOF\n"
            'cat <<< "herestr=$v"\n'
        ),
    ),
    Case(
        category="redirection",
        name="combined_stdout_stderr_amp_gt",
        description="Combined stdout and stderr redirection with &>file",
        code=r"""sh -c 'printf out1; printf err1 >&2' &>both; cat both; printf '\n'""",
    ),
    Case(
        category="redirection",
        name="clobber_and_readwrite_operators",
        description="Clobber >|file and read-write <>file redirection operators",
        code=r"""printf 'hello\n' >|f; cat <>f""",
    ),
    Case(
        category="redirection",
        name="close_fd_and_high_fd",
        description="Closing stderr (2>&-) and redirecting arbitrary file descriptor 3 (exec 3>file)",
        code=r"""sh -c 'printf "ok\n"' 2>&-; exec 3>out3; printf 'three\n' >&3; exec 3>&-; cat out3""",
    ),
    Case(
        category="redirection",
        name="compound_block_redirections",
        description="Redirecting stdout on brace group { ...; } >g, subshell (...) >s, and if ... fi >i",
        code=(
            r"""{ printf 'g1\n'; printf 'g2\n'; } >g; """
            r"""(printf 's1\n') >s; """
            r"""if true; then printf 'i1\n'; fi >i; """
            r"""cat g s i"""
        ),
    ),
    Case(
        category="redirection",
        name="shell_function_redirection_and_pipe",
        description="Redirecting a shell function to a file and piping a shell function",
        code=r"""emit() { printf 'alpha\nbeta\n'; }; emit >f; emit | tr a-z A-Z; cat f""",
    ),
    Case(
        category="redirection",
        name="zsh_multios_duplicate_outputs",
        description="Multiple >file output redirections on one command (Zsh MULTIOS tee vs last-wins)",
        code=r"""printf 'multi\n' >f1 >f2; printf 'f1=%s,f2=%s\n' "$(cat f1)" "$(cat f2)" """,
    ),

    # -------------------------------------------------------------------------
    # 6. Loops
    # -------------------------------------------------------------------------
    Case(
        category="loops",
        name="for_words_and_implicit_argv",
        description="for NAME in WORDS and implicit 'for NAME; do' iterating positional args",
        code=(
            r"""for x in "one two" "" three; do printf '<%s>' "$x"; done; """
            r"""printf '|'; """
            r"""for y; do printf '[%s]' "$y"; done; printf '\n'"""
        ),
        args=("loop0", "arg a", ""),
    ),
    Case(
        category="loops",
        name="while_until_and_break_exit_status",
        description="Loop exit status for non-zero body, zero-iteration while/until, and break",
        code=(
            r"""n=2; while (( n > 0 )); do (( n-- )); false; done; s1=$?; """
            r"""while false; do false; done; s2=$?; """
            r"""until true; do false; done; s3=$?; """
            r"""for k in a; do false; break; done; s4=$?; """
            r"""printf '%d:%d:%d:%d\n' "$s1" "$s2" "$s3" "$s4" """
        ),
    ),
    Case(
        category="loops",
        name="nested_break_and_continue_levels",
        description="Multi-level continue 2 and break 2 across nested for and while loops",
        code=(
            r"""for a in 1 2 3; do b=0; """
            r"""while (( b < 3 )); do (( b++ )); """
            r"""if (( a == 1 && b == 2 )); then continue 2; fi; """
            r"""if (( a == 3 && b == 2 )); then break 2; fi; """
            r"""printf '%d.%d ' "$a" "$b"; done; """
            r"""printf 'end-%d ' "$a"; done; printf '\n'"""
        ),
    ),
    Case(
        category="loops",
        name="c_style_arithmetic_for",
        description="C-style arithmetic loop: for (( i = 1; i <= 4; i++ ))",
        code=r"""sum=0; for (( i = 1; i <= 4; i++ )); do (( sum += i )); done; printf 'sum=%d\n' "$sum" """,
    ),
    Case(
        category="loops",
        name="zsh_short_for_syntax",
        description="Zsh short loop syntax: for x (alpha beta) { ... }",
        code=r"""for x (alpha beta) { printf '<%s>' "$x"; }; printf '\n'""",
    ),
    Case(
        category="loops",
        name="piped_while_read_with_input_redir",
        description="Redirected and piped while-read loop: while read -r line; do ...; done <in | tr",
        code=(
            r"""printf 'first line\nsecond line\n' >in; """
            r"""while read -r line; do printf '[%s]\n' "$line"; done <in | tr a-z A-Z"""
        ),
    ),
    Case(
        category="loops",
        name="lastpipe_variable_retention",
        description="Variable assignment in final pipeline while-loop stage (Zsh current-shell execution)",
        code=r"""v=initial; printf 'updated\n' | while read -r line; do v=$line; done; printf '%s\n' "$v" """,
    ),
    Case(
        category="loops",
        name="unmatched_glob_in_for_list",
        description="Unmatched glob pattern in 'for f in *.no_such_ext' (Zsh NOMATCH error vs literal word)",
        code=r"""for f in *.no_such_ext; do printf '%s\n' "$f"; done""",
    ),
)


def snapshot_files(work_dir: Path, max_file_bytes: int = 65536) -> Dict[str, bytes]:
    collected: Dict[str, bytes] = {}
    for path in sorted(work_dir.rglob("*")):
        rel = str(path.relative_to(work_dir))
        if path.is_symlink():
            collected[rel] = b"symlink->" + os.readlink(path).encode("utf-8", errors="surrogateescape")
        elif path.is_file():
            data = path.read_bytes()
            if len(data) > max_file_bytes:
                data = data[:max_file_bytes] + f"...<truncated {len(data)} bytes>".encode("ascii")
            collected[rel] = data
    return collected


def build_invocation(
    case: Case,
    shell_exe: Path,
    is_zsh: bool,
    script_dir: Path,
) -> Tuple[List[str], bytes]:
    prefix = [str(shell_exe), "-f"] if is_zsh else [str(shell_exe)]
    if case.mode == "c":
        return [*prefix, "-c", case.code, *case.args], case.stdin
    if case.mode == "stdin":
        return prefix, case.code.encode("utf-8")
    if case.mode == "direct_file":
        script_path = script_dir / "job.sh"
        script_path.write_text(case.code, encoding="utf-8")
        return [*prefix, "../script/job.sh", *case.args], case.stdin
    if case.mode == "shebang":
        script_path = script_dir / "shebang.sh"
        header = f"#!{shell_exe} -f\n" if is_zsh else f"#!{shell_exe}\n"
        script_path.write_text(header + case.code, encoding="utf-8")
        script_path.chmod(0o755)
        return ["../script/shebang.sh", *case.args], case.stdin
    raise ValueError(f"unknown case mode: {case.mode}")


def run_isolated(
    case: Case,
    shell_exe: Path,
    is_zsh: bool,
    slot: Path,
    timeout: float,
) -> Outcome:
    if slot.exists():
        shutil.rmtree(slot)
    home_dir = slot / "home"
    tmp_dir = slot / "tmp"
    script_dir = slot / "script"
    work_dir = slot / "work"
    for directory in (home_dir, tmp_dir, script_dir, work_dir):
        directory.mkdir(parents=True, mode=0o700)

    env = {
        "HOME": str(home_dir),
        "ZDOTDIR": str(home_dir),
        "TMPDIR": str(tmp_dir),
        "PWD": str(work_dir),
        "LC_ALL": "C",
        "LANG": "C",
        "PATH": "/usr/bin:/bin:/usr/sbin:/sbin",
        "TERM": "dumb",
        "GIT_CONFIG_GLOBAL": os.devnull,
        "GIT_CONFIG_NOSYSTEM": "1",
        "RLSH_NO_PROFILE": "1",
    }

    argv, stdin_bytes = build_invocation(case, shell_exe, is_zsh, script_dir)
    proc = subprocess.Popen(
        argv,
        cwd=work_dir,
        env=env,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        start_new_session=True,
    )
    timed_out = False
    try:
        stdout, stderr = proc.communicate(input=stdin_bytes, timeout=timeout)
        returncode: Optional[int] = proc.returncode
    except subprocess.TimeoutExpired:
        timed_out = True
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        stdout, stderr = proc.communicate()
        returncode = None

    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass

    files = snapshot_files(work_dir)
    shutil.rmtree(slot, ignore_errors=True)
    return Outcome(
        timed_out=timed_out,
        returncode=returncode,
        stdout=stdout,
        stderr=stderr,
        files=files,
    )


def diff_fields(expected: Outcome, actual: Outcome) -> List[str]:
    changed: List[str] = []
    if expected.timed_out != actual.timed_out:
        changed.append("timed_out")
    if expected.returncode != actual.returncode:
        changed.append("returncode")
    if expected.stdout != actual.stdout:
        changed.append("stdout")
    if expected.stderr != actual.stderr:
        changed.append("stderr")
    if expected.files != actual.files:
        changed.append("files")
    return changed


def format_files(files: Dict[str, bytes]) -> str:
    if not files:
        return "{}"
    items = ", ".join(f"{k!r}: {v!r}" for k, v in sorted(files.items()))
    return "{" + items + "}"


def resolve_default_native() -> Optional[Path]:
    staged = Path("dist/bin/relay-shell")
    if staged.is_file() and os.access(staged, os.X_OK):
        return staged.resolve()
    installed = shutil.which("rlsh")
    if installed:
        return Path(installed).resolve()
    return None


def parse_args(argv: Sequence[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Bounded differential test harness comparing /bin/zsh -f with native rlsh."
    )
    parser.add_argument(
        "binary",
        nargs="?",
        help="Path to native relay-shell / rlsh executable (defaults to dist/bin/relay-shell or rlsh on PATH).",
    )
    parser.add_argument(
        "--zsh",
        default="/bin/zsh" if Path("/bin/zsh").is_file() else (shutil.which("zsh") or "/bin/zsh"),
        help="Path to reference Zsh binary (always invoked with -f; default: /bin/zsh).",
    )
    parser.add_argument(
        "--category",
        action="append",
        choices=CATEGORIES,
        help="Run only the specified category (may be repeated).",
    )
    parser.add_argument(
        "--case",
        help="Run only cases whose name or category/name contains this substring.",
    )
    parser.add_argument(
        "--timeout",
        type=float,
        default=5.0,
        help="Per-process execution timeout in seconds (default: 5.0).",
    )
    parser.add_argument(
        "--max-seconds",
        type=float,
        default=60.0,
        help="Total wall-clock budget for the suite in seconds (default: 60.0).",
    )
    parser.add_argument(
        "--json",
        action="store_true",
        help="Emit full structured JSON report to stdout.",
    )
    parser.add_argument(
        "--report-only",
        action="store_true",
        help="Exit 0 after reporting all differences instead of failing with exit code 1.",
    )
    return parser.parse_args(argv)


def main(argv: Sequence[str]) -> int:
    opts = parse_args(argv)

    native_path = Path(opts.binary).resolve() if opts.binary else resolve_default_native()
    if native_path is None or not native_path.is_file() or not os.access(native_path, os.X_OK):
        sys.stderr.write(f"error: native shell executable not found or not executable: {opts.binary or 'rlsh'}\n")
        return 2

    zsh_path = Path(opts.zsh).resolve()
    if not zsh_path.is_file() or not os.access(zsh_path, os.X_OK):
        sys.stderr.write(f"error: reference zsh executable not found or not executable: {opts.zsh}\n")
        return 2

    if native_path == zsh_path:
        sys.stderr.write("error: native target resolves to zsh; pass the native relay-shell/rlsh binary\n")
        return 2

    selected = list(CASES)
    if opts.category:
        allowed = set(opts.category)
        selected = [c for c in selected if c.category in allowed]
    if opts.case:
        needle = opts.case
        selected = [c for c in selected if needle in c.name or needle in f"{c.category}/{c.name}"]
    if not selected:
        sys.stderr.write("error: no test cases matched filter\n")
        return 2

    started = time.monotonic()
    deadline = started + opts.max_seconds

    results: List[Tuple[Case, Outcome, Outcome, List[str]]] = []
    budget_exceeded = False

    with tempfile.TemporaryDirectory(prefix="rlsh-zsh-ext-") as temp_root:
        root = Path(temp_root).resolve()
        for idx, case in enumerate(selected):
            if time.monotonic() > deadline:
                budget_exceeded = True
                break
            slot = root / f"case_{idx:03d}"
            expected = run_isolated(case, zsh_path, is_zsh=True, slot=slot, timeout=opts.timeout)
            actual = run_isolated(case, native_path, is_zsh=False, slot=slot, timeout=opts.timeout)
            changed = diff_fields(expected, actual)
            results.append((case, expected, actual, changed))

    elapsed = time.monotonic() - started
    passed = [r for r in results if not r[3]]
    failed = [r for r in results if r[3]]

    if opts.json:
        payload = {
            "oracle": f"{zsh_path} -f",
            "native": str(native_path),
            "elapsed_seconds": round(elapsed, 4),
            "budget_exceeded": budget_exceeded,
            "total": len(results),
            "passed": len(passed),
            "failed": len(failed),
            "categories": {
                cat: {
                    "passed": sum(1 for c, _, _, d in results if c.category == cat and not d),
                    "failed": sum(1 for c, _, _, d in results if c.category == cat and d),
                    "total": sum(1 for c, _, _, _ in results if c.category == cat),
                }
                for cat in CATEGORIES
                if any(c.category == cat for c, _, _, _ in results)
            },
            "failures": [
                {
                    "category": c.category,
                    "name": c.name,
                    "description": c.description,
                    "mode": c.mode,
                    "code": c.code,
                    "args": list(c.args),
                    "stdin_repr": repr(c.stdin) if c.stdin else "",
                    "changed_fields": d,
                    "expected_zsh": exp.to_json(),
                    "actual_native": act.to_json(),
                }
                for c, exp, act, d in failed
            ],
        }
        print(json.dumps(payload, indent=2))
    else:
        print(f"Differential shell comparison: oracle='{zsh_path} -f' vs native='{native_path}'")
        print(f"Executed {len(results)}/{len(selected)} isolated cases in {elapsed:.2f}s "
              f"({len(passed)} matched, {len(failed)} differed)")
        for cat in CATEGORIES:
            cat_rows = [r for r in results if r[0].category == cat]
            if not cat_rows:
                continue
            cat_pass = sum(1 for r in cat_rows if not r[3])
            cat_fail = len(cat_rows) - cat_pass
            print(f"  {cat:<15} {cat_pass:>2} matched, {cat_fail:>2} differed (total {len(cat_rows)})")

        if failed:
            print("\nFailing examples (exact expected /bin/zsh -f vs actual native output):")
            for idx, (case, exp, act, changed) in enumerate(failed, 1):
                print(f"\n[{idx}/{len(failed)}] FAIL {case.category}/{case.name} ({', '.join(changed)})")
                print(f"  description : {case.description}")
                print(f"  mode        : {case.mode}" + (f" args={list(case.args)!r}" if case.args else "")
                      + (f" stdin={case.stdin!r}" if case.stdin else ""))
                print(f"  source      : {case.code!r}")
                print(
                    f"  expected zsh: rc={exp.returncode} timed_out={exp.timed_out} "
                    f"stdout={exp.stdout!r} stderr={exp.stderr!r} files={format_files(exp.files)}"
                )
                print(
                    f"  actual rlsh : rc={act.returncode} timed_out={act.timed_out} "
                    f"stdout={act.stdout!r} stderr={act.stderr!r} files={format_files(act.files)}"
                )

        if budget_exceeded:
            print(f"\nERROR: suite exceeded --max-seconds={opts.max_seconds}")

    if budget_exceeded:
        return 2
    if failed and not opts.report_only:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
