---
worth: later
added: 2026-12-03
where: pkg/processor/runner.go:372
finding_key: restart-repeats-finished-phases
priority: P3
---
# A restarted full run repeats phases that already finished

## Evidence

`Runner.runFull` (`pkg/processor/runner.go:372`) always runs the task phase, `review.First`, `review.Loop` and the external review in order. A restarted full run does not know which phases finished before the process died. `TaskPhase.Run` (`pkg/processor/phase/task.go`) runs one session even when every task is ticked, and a finished first review pass runs again from the start with a fresh session.

The epic "Persistent session resume" resumes only the interrupted session; it lists phase skipping as a non-goal. After a death in the external review, a restart still repeats the full first review pass and the review loop.

## Acceptance criteria

- [ ] A restarted full run skips a review phase that finished in the previous run of the same plan, branch and HEAD
- [ ] A restarted run with every task ticked does not start a task session

## Related work

- docs/designs/20261203-persistent-session-resume.md
