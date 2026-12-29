---
worth: later
added: 2026-12-06
where: pkg/processor/phase/finalize.go:102
finding_key: finalize-restart-after-head-moved
priority: P3
---
# A finalize that died after its rebase or squash starts a fresh session

## Evidence

Decision 7 of Story 5 (`docs/plans/20261206-plan-creation-external-review-finalize-resume.md`) of the epic `docs/designs/completed/20261203-persistent-session-resume.md`.

`FinalizePhase.newRound` (`pkg/processor/phase/finalize.go:102`) runs the finalize session in a `sessionRound` that keeps a session record. A restarted run resumes it only when `Record.Mismatch` (`pkg/session/session.go:108`) finds the same HEAD. The default `finalize.txt` rebases onto `origin/{{DEFAULT_BRANCH}}` and can squash commits. Both change HEAD. A finalize that is killed after the rebase or the squash, and before it ends, therefore never matches its record. The restarted run starts a fresh finalize session with the full prompt, which checks the repository state and repeats the remaining work. This is conservative: the record cannot tell a HEAD change made by the finalize session itself from a change made outside ralphex.

The value decision is open: it depends on how often a finalize dies between its rebase and its end, and on whether a fresh finalize session costs much more than a resume. Settle it with progress logs of real restarts.

## Acceptance criteria

- [ ] A finalize killed after its own rebase or squash resumes its session on restart, when the new HEAD comes from that session
- [ ] A HEAD change made outside ralphex (another commit, a reset, a branch switch) still starts a fresh finalize session
- [ ] A changed rebase target (`--base-ref`, `default_branch`) still starts a fresh session

## Related work

- None recorded.
