---
worth: later
where: pkg/executor/procgroup_unix.go:34
added: 2026-12-06
---
# a killed ralphex can leave its executor running, and a restart can resume the same session

On Unix, `setupProcessGroup` starts the claude or codex child in its own session (`Setsid`). When
ralphex is killed with `SIGKILL` (or crashes), the progress lock is released but nobody sends a signal
to that child. The child can keep running and keep changing the worktree.

The review-phase session record (`pkg/processor/phase/round.go`) then matches on the next run, and the
restart resumes the same session id while the old process still works in it. Two processes then write
to one session and one worktree.

Found by the codex review of Story 3. It is not new in Story 3, because a restart without a record also
starts a second review next to the orphan. The record makes the overlap more likely, because the second
process now joins the same session.

## Wanted

- Decide how a restart finds out that the recorded session still runs: the executor pid in the record,
  or a check for a live process that holds the session id.
- A live session must not be resumed. Wait for it, or start a new session, and say so in the log
  (no id).
- Keep the Windows Job Object behavior: there the child dies with the job.
