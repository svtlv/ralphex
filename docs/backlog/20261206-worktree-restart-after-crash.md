---
worth: yes
added: 2026-12-06
where: pkg/git/service.go:322
finding_key: worktree-restart-after-crash
priority: P2
---
# A killed --worktree run blocks the restart, so session resume cannot start

## Evidence

Found by the external plan review of Story 3 (flow-20261203-143539-9fab, finding 8) and checked in the code.

`git.Service.CreateWorktreeForPlan` (`pkg/git/service.go:322-324`) returns `worktree already exists at <path>, another instance may be running` when `.ralphex/worktrees/<branch>` exists. A ralphex process that is killed (SIGKILL, host restart, parent death) does not run its worktree cleanup, so the directory stays. The next run of the same plan with `--worktree` (or `use_worktree = true`) then fails before the task or review phase starts, and it never reads the session record (`session-<stem>.json`, epic `docs/designs/20261203-persistent-session-resume.md`). Session resume after a restart therefore does not work in worktree mode.

## Acceptance criteria

- [ ] A run with --worktree that was killed can be started again on the same plan without manual cleanup, when no other ralphex holds the progress lock
- [ ] The restarted run continues in the existing worktree and keeps the ticked tasks of the branch
- [ ] A second live instance of the same plan is still refused

## Related work

- None recorded.
