---
worth: later
added: 2026-12-06
where: pkg/processor/runner.go:369
finding_key: plan-written-before-crash-skips-plan-review
priority: P3
---
# A plan file written before a crash is not found after the restart

## Evidence

Found while Story 5 (`docs/plans/20261206-plan-creation-external-review-finalize-resume.md`) of the epic `docs/designs/completed/20261203-persistent-session-resume.md` added plan creation resume.

`Runner.runPlan` (`pkg/processor/runner.go:356-369`) records `startTime := time.Now()` before the plan creation phase and then calls `r.deps.PlanFinder.FindRecent(startTime)`. `runPlanMode` (`cmd/ralphex.windows/main.go:1327`, `:1351`) does the same with `selector.FindRecent(startTime)`. `plan.Selector.FindRecent` (`pkg/plan/plan.go:144-147`) skips every plan file whose modification time is before `startTime`.

When the planner wrote the plan file and the process died before `PLAN_READY`, the restarted run has a later start time, so the plan file is too old. A resumed plan session that ends with `PLAN_READY` then gets no plan file: `runPlan` logs `plan file not found, skipping plan review`, and `runPlanMode` returns without the `Continue with plan implementation?` prompt. A fresh session gives the same result, because Step 0 of `make_plan.txt` emits `PLAN_READY` at once when the plan file exists. A process that died during the plan review or at the `Continue with plan implementation?` prompt is restarted in the same way.

The user can run `ralphex --plan-review <plan-file>` and then run the plan by hand, but nothing tells the user to do this.

The value of a separate fix is open: Story 7 (skip finished phases on restart) records finished phases beside the progress file. If that record also keeps the plan file of a finished plan creation, Story 7 fixes this item. Settle it when the Story 7 plan is written.

## Acceptance criteria

- [ ] A restarted plan run finds the plan file that the earlier process wrote for the same plan description
- [ ] That run offers the plan review and then `Continue with plan implementation?`, as a normal run does
- [ ] A plan file of another description, older than the run, is still not selected

## Related work

- [Restart repeats finished phases](20261203-restart-repeats-finished-phases.md), fixed by Story 7.
