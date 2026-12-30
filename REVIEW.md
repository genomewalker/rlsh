# Release candidate review

The standalone tree starts from Relay revision `d5df4a469f8f91f6106d6aaffd89fe8d31947960`.
The launcher and journal came from `remote/relayd/cmd/relay-shell`, scratch
management from `remote/relayd/internal/housekeeping` and Flow from
`native/relay-sh`. This repository has an independent Go module, a portable
Linux host check, updated recovery code, installation instructions and a static manual.

## Review coverage

The same Relay revision was requested for independent review by Mythos,
Carbon and Opus. No completed report for that revision was available at
the time of this candidate. Earlier feedback informed the checks below.
The standalone changes still need review.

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
