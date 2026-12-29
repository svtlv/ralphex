---
worth: later
added: 2026-12-07
where: pkg/progress/progress.go:1003
finding_key: plan-progress-name-collision
priority: P3
---
# Two plan descriptions can share one progress file and its answers

## Evidence

Existing behavior, found during Story 1 (`docs/plans/20261207-plan-creation-continues-where-it-stopped.md`) of the epic `docs/designs/completed/20261207-native-design-step.md`.

`progressFilename` (`pkg/progress/progress.go:960`) names the progress file of `--plan` from `sanitizePlanName` of the description. `sanitizePlanName` (`pkg/progress/progress.go:1003`) keeps only `a-z`, `0-9` and dashes, and cuts the result to 50 characters. Two descriptions with the same first 50 characters therefore get the same progress file. Descriptions with no such character all get `progress-plan-unnamed.txt`.

A progress file that does not end with `Completed:` keeps its content on the next run. The planner of the second task then reads the questions, answers and `DRAFT REVIEW` lines of the first task as its own. The session record and the plan state keep a hash of the full description, so ralphex does not resume the other session or show its saved question. The second task does replace the plan state of the first task. ralphex then logs `starting plan creation again`, so the model ignores the old `DRAFT REVIEW` lines. It can still read the old questions and answers.

`--design` has the same problem, found during Story 3 (`docs/plans/20261207-design-mode.md`). `progressFilename` makes `progress-design-<task>.txt` from the same `sanitizePlanName`, so two design tasks can share one progress file. The design model then reads the answers of the other task. A plan run and a design run of one text keep separate files, because the name holds the mode.

The value decision is open: it depends on how often a user starts a second, similar description after an interrupted one. A new file name must not break the restart of a run that already has a progress file.

## Acceptance criteria

- [ ] Two different plan descriptions never share a progress file
- [ ] A restart with the same description finds its progress file, session record and plan state

## Related work

- [A restarted plan creation can select the plan of another task](20261207-plan-restart-can-select-another-plan.md)
