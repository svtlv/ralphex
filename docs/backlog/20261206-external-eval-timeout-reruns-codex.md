---
worth: later
added: 2026-12-06
where: pkg/processor/phase/external_review.go:336
finding_key: external-eval-timeout-reruns-codex
priority: P3
---
# An evaluation timeout makes the next iteration run the external codex review again

## Evidence

Existing behavior, kept by decision 6 of Story 5 (`docs/plans/20261206-plan-creation-external-review-finalize-resume.md`) of the epic `docs/designs/completed/20261203-persistent-session-resume.md`.

`ExternalReviewPhase.evaluate` (`pkg/processor/phase/external_review.go:336`) calls `round.Done()` when the claude evaluation times out, and the iteration returns `externalReviewRetry`. The retry iteration starts again at the external review step, so codex reviews the diff again before a new evaluation session starts. The codex run of the timed-out iteration is lost, and the new evaluation session repeats the checks of the old one. Story 5 did not resume the evaluation session here, because that session would never see the new codex output.

The value decision is open: it depends on how often an evaluation times out, and on what a codex run costs compared to the evaluation it serves. A fix must keep the codex output of the timed-out iteration and resume the evaluation with it.

## Acceptance criteria

- [ ] A timed-out evaluation is retried without a new external codex review of the same diff
- [ ] The retried evaluation resumes its session once, as a timed-out review round does, and a second timeout starts a new evaluation session with the kept codex output
- [ ] A HEAD that moved during the timed-out evaluation still runs the external codex review again

## Related work

- None recorded.
