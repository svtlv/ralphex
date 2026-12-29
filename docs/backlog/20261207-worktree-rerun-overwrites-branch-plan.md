---
worth: yes
added: 2026-12-07
where: pkg/git/service.go:390
finding_key: worktree-rerun-overwrites-branch-plan
priority: P2
---
# A --worktree rerun on an existing branch copies the main-checkout plan over the ticked branch plan

## Evidence

Found while the plan `docs/plans/20261207-epic-format-and-story-start.md` added companion files to the worktree calls. The behavior is older than that plan.

`Service.CreateWorktreeForPlan` (`pkg/git/service.go`) copies the selected plan into the new worktree whenever the plan has uncommitted changes in the main checkout, also when the feature branch already exists. A worktree run leaves the main-checkout copy in place and unticked, so a plan that was never committed stays untracked there. A second `ralphex --worktree <plan>` run of the same plan then writes that unticked copy over the ticked plan of the branch, and `CommitPlanFile` commits it. The task phase then sees open checkboxes and does finished tasks again.

## Acceptance criteria

- [ ] A --worktree run on an existing branch that already has the plan keeps the ticked plan of the branch
- [ ] An uncommitted plan still reaches a new branch, or an existing branch that has no copy of it
- [ ] When the main-checkout plan has other text changes than the branch plan, the run says which copy it uses

## Related work

- [Restart after a killed worktree run](20261206-worktree-restart-after-crash.md).
- [Durable completed-worktree progress](worktree-archives-unticked-plan.md).
