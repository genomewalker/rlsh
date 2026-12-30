# Release candidate review

The standalone tree starts from Relay revision `d5df4a469f8f91f6106d6aaffd89fe8d31947960`.
The launcher and journal came from `remote/relayd/cmd/relay-shell`, scratch
management from `remote/relayd/internal/housekeeping` and Flow from
`native/relay-sh`. This repository has an independent Go module, a portable
Linux host check, updated recovery code, installation instructions and a static manual.

## Review coverage

Carbon reviewed the frozen Relay revision read-only. Its report arrived
after rc.1. The installer and standalone changes were outside that review.
Mythos and Opus were asked to review the same revision. Neither report
was available for rc.2.

### Changes after rc.1

- A failed job with no exit code was reported as uncertain. The shell
  now records the failure and shows the startup error. Tab IDs accept
  either case. See TestTabTerminalFailure.
- Watch now saves refusals on matching refresh receipts and checks
  pending Antigravity bindings. A binding alone cannot prove admission.
  See TestWatchRecordsRefusal. Status stays passive. Use watch to recover.
- An existing local Codex proof survives exit with the same process
  identity. No new proof can be collected after exit. See TestLocalTurnRecovery.
- Worktree inventory resolves the nearest existing parent of a missing
  checkout so aliases retain last-use information. See TestProtectedInventory.

### Limits

Refresh still requires the original durable instance. Local fallback
only supports default Codex storage and a strict first-turn transcript.
Custom configurations, missing instruction headers in environment messages
and repeated turn contexts may prevent confirmation. These cases need
provider evidence before broadening admission. Refusals remain failures
and cannot serve as verified reports.

## Findings and checks

- **Truncated remote output.** A completed job could return just the first
  256 KiB. Status reads now advance stdout and stderr independently, wait
  for completion during initial execution and reject inconsistent offsets,
  expired output and combined streams over 2 MiB. TestTabOutputPages uses
  a simulated Relay endpoint and checks that every request is a status read.
- **Late agent admission.** A static launch receipt can lag a provider's
  first turn. The source already includes a guarded watch refresh for a
  retained request and a local Codex check for supported bindings.
  TestRefreshRetainedLaunch and TestLocalTurnRecovery cover those paths.
  Other providers or lost receipts can still leave admission unconfirmed.
  Keep the original request ID. Never submit the launch again to check it.
- **Linux targeting.** Agent launch now requires an explicit exact local
  hostname pin. TestReceipt checks valid, missing and mismatched pins.

The Go tests, seven Rust integration tests, native shell, profile and Zsh
terminal checks passed on Apple silicon. The unpacked preview passed the
first-session example, embedded manual comparison and terminal walkthrough.
The Go launcher cross-compiled for Linux amd64. A complete Linux runtime
and live multi-provider recovery were not tested for this candidate.

Weakening: none
