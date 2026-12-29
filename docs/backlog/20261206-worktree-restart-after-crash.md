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

`git.Service.CreateWorktreeForPlan` (`pkg/git/service.go:322-324`) returns `worktree already exists at <path>, another instance may be running` when `.ralphex/worktrees/<branch>` exists. A ralphex process that is killed (SIGKILL, host restart, parent death) does not run its worktree cleanup, so the directory stays. The next run of the same plan with `--worktree` (or `use_worktree = true`) then fails before the task or review phase starts, and it never reads the session record (`session-<stem>.json`, epic `docs/designs/completed/20261203-persistent-session-resume.md`). Session resume after a restart therefore does not work in worktree mode.

## Acceptance criteria

- [ ] A run with --worktree that was killed can be started again on the same plan without manual cleanup, when no other ralphex holds the progress lock
- [ ] The restarted run continues in the existing worktree and keeps the ticked tasks of the branch
- [ ] A second live instance of the same plan is still refused
- [ ] A restarted task session is not resumed when the worktree removal (or a reset while ralphex was stopped) deleted its uncommitted edits: the task record is cleared on worktree removal, or the match also covers the working tree

## Related work

- None recorded.

## Addendum: graceful worktree removal keeps the session record

Found by the code review of Story 4 (task iteration resume). A `--worktree` run that fails, aborts or gets SIGINT removes its worktree with `git worktree remove --force` (`cleanupWorktree`, `cmd/ralphex.windows/main.go`), so uncommitted edits of the interrupted task session are lost. The task session record (`session-<stem>.json`) stays in the main repo's `.ralphex/progress/`. A restart builds a new worktree on the same branch; plan hash, branch and HEAD match, so the old session resumes and believes its edits are still on disk. The same holds without a worktree after `git stash` or `git reset --hard` while ralphex is stopped, because the match covers HEAD but not the working tree. Fix together with the criteria above: clear the task record when the worktree is removed, or add a working-tree fingerprint to the match.
