---
worth: later
added: 2026-12-07
where: pkg/progress/progress.go:960
finding_key: progress-name-of-plan-file-and-task
priority: P3
---
# A plan run and a design run can share one progress file

## Evidence

Found during Story 4 (`docs/plans/20261207-design-review-and-documentation.md`) of the epic `docs/designs/completed/20261207-native-design-step.md`.

`progressFilename` (`pkg/progress/progress.go:960`) puts the mode and the task text in the file name for `--design` and `--plan`. An implementation run uses only the plan file name or the `--branch` value. The implementation of `docs/plans/design-export.md` therefore writes `progress-design-export.txt`. `--design="export"` writes the same file. `plan-<name>.md` and `--plan="<name>"` already had this behavior before the epic.

The two runs cannot be active at the same time, because they lock the same file. A later run can remove the restart state of the earlier one. Its session record does not match, so ralphex deletes the record. A completed log also loses its plan state when the next run archives it. An interrupted design then starts again from the first question.

Plan files usually start with a date, so the case is rare.

## Acceptance criteria

- [ ] An implementation run never uses the progress file of a `--plan` or `--design` run
- [ ] A restart of each run finds its progress file, session record and plan state

## Related work

- [Two plan descriptions can share one progress file](20261207-plan-progress-name-collision.md)
