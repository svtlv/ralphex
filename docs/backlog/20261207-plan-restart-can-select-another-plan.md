---
worth: later
added: 2026-12-07
where: pkg/processor/phase/plan_creation.go:196
finding_key: plan-restart-can-select-another-plan
priority: P3
---
# A restarted plan creation can select the plan of another task

## Evidence

Known limit of Story 1 (`docs/plans/20261207-plan-creation-continues-where-it-stopped.md`) of the epic `docs/designs/completed/20261207-native-design-step.md`.

`PlanCreationPhase.recordPlanFile` (`pkg/processor/phase/plan_creation.go:196`) calls `Selector.FindRecent` (`pkg/plan/plan.go:128`) with the first start time of the plan creation. `FindRecent` returns the `*.md` file in the plans directory with the newest modification time after that time. It does not check that the planner of this task wrote the file.

A crash between the plan write and `PLAN_READY` leaves no plan file name in the plan state. The restarted run then makes the same search. Another file can be newer: a plan of another task, a plan that the user edited, or a file that a branch switch wrote again. The plan review and `Continue with plan implementation?` then use that file. The start time stays the same across restarts, so a late restart makes the time window larger.

The value decision is open: it depends on how often other plans change while a plan creation is interrupted. The user sees the selected path before implementation starts.

## Acceptance criteria

- [ ] A restarted plan creation selects only a plan that this plan creation wrote
- [ ] A newer plan of another task in the plans directory is not selected
- [ ] A plan written by a run that died before `PLAN_READY` is still found

## Related work

- [Two plan descriptions can share one progress file](20261207-plan-progress-name-collision.md)
