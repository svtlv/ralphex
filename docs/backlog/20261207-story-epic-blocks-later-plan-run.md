---
worth: maybe
added: 2026-12-07
where: pkg/git/service.go:235
finding_key: story-epic-blocks-later-plan-run
priority: P3
---
# After a declined story run, a plain plan run stops on the uncommitted epic

## Evidence

Found while the plan `docs/plans/20261207-epic-format-and-story-start.md` (Story 2 of `docs/designs/completed/20261207-native-design-step.md`) added `--story`.

`--story` passes the epic to the git calls as a companion of the plan only when the same process continues with the implementation (`continueWithImplementation`, `cmd/ralphex.windows/main.go`). When the user answers no to `Continue with plan implementation?`, a later `ralphex <plan>` run knows nothing about the epic. `selectAndExecutePlan` calls `CreateBranchForPlan` with no companion, so on the default branch `preparePlanBranch` (`pkg/git/service.go`) counts the uncommitted epic as an unrelated change and returns `cannot create branch ...: worktree has uncommitted changes`.

`printEpicHint` prints the git commands that commit the epic and the plan on a story branch. A user who closes the terminal or does not read the lines gets only the error, and its `git stash` option leaves the epic out of the story branch. In worktree mode the run does not stop, but it does not take the epic.

## Acceptance criteria

- [ ] A later run of a story plan does not stop only because the epic of that story is uncommitted
- [ ] That run commits the epic with the plan on the story branch, never on the default branch
- [ ] Other uncommitted files still block the branch

## Related work

- None recorded.
