---
worth: yes
where: pkg/processor/phase/round.go:93
added: 2026-12-02
---
# session ids live only in memory, so a restarted process repeats the whole phase

A review round that waits on a limit continues its own session (`RunSession` with `Resume: true`,
`pkg/processor/phase/round.go:93`), but the session id is held only in the running process. When the
process dies (killed with its parent, a host restart, a crash), the next `ralphex` run starts the phase
again with a fresh session and the full prompt. Plan creation and task iterations never resume at all:
each retry is a new session.

Seen on 2026-12-01/02 in an autopilot run (cc-stuff, autopilot 2.0.0 plan): the supervisor died with its
chat five times, each time during a usage-limit wait. Every restart repeated the current task iteration
or the review round from the start; one `claude review 0` at xhigh effort spent the whole 5-hour quota
in 8 minutes after a restart.

## Wanted

- Persist the session id of every phase on disk, beside the progress file: plan creation, each task
  iteration, each review round (claude and external), finalize. Record phase, round, executor, session
  id, start time and the plan file hash.
- On start, a phase whose record matches the current plan, branch and executor continues that session
  (`--resume <id>` for claude, `codex exec resume <id> -` for codex) with the short resume prompt, instead
  of a fresh session. A record that does not match, or a resume the CLI refuses, falls back to today's
  fresh session and says so in the log.
- Both setups: the claude executor (also through `agrouter` with `exec claude` first) and the codex
  executor. Today `CodexExecutor.CanResume` is false for wrapper scripts such as `codex-agrouter.sh`
  (`pkg/executor/codex.go:184`); the routed codex setup needs a way to resume too (for example a
  wrapper flag that forwards `exec resume <id>`, or agrouter keeping the chosen model for a resume).
- Clear the record when the phase completes, so a later run never resumes a finished session.
- Tests: a killed process between rounds resumes the same session id for plan, task and review; a
  changed plan or branch starts fresh; a refused resume falls back once.

The autopilot side of the same failure (its supervisor dying with the chat) is tracked in cc-stuff
`docs/backlog/20261202-autopilot-supervisor-dies-with-chat.md`.
