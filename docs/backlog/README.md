# Backlog navigation

The linked records contain the requirements and the `worth` decisions. This order is a recommendation. It does not change upstream policy or set a schedule.

## First: host-mount boundary (`worth: yes`)

1. [Repository-selected host mounts](docker-wrapper-mounts-repo-chosen-host-dirs.md).
   Select a fail-closed policy for repository targets. Keep user-controlled global symlinks. Verify the mount arguments with isolated test data.

## Next: actionable fixes (`worth: yes`)

2. [External authentication without local Claude credentials](wrapper-blocks-users-without-local-claude-creds.md).
   Define the provider-neutral credential requirements before you document an authentication route.
3. [Gateway environment documentation](gateway-env-route-undocumented.md).
   This depends on the external authentication decision.
4. [Reject unknown pi thinking levels](pi-ignores-unknown-thinking-level.md).
   Check upstream behavior before you select a fix for this fork. This is separate from reporting the effective thinking level.
5. [Restart after a killed worktree run](20261206-worktree-restart-after-crash.md).
   A killed `--worktree` run blocks the restart, so session resume cannot start.
6. [Correct the Git path-quoting comment](unquote-comment-understates-git-quoting.md).
   Keep the existing unquote behavior. This item changes comments, not path handling.
7. [Worktree rerun overwrites the branch plan](20261207-worktree-rerun-overwrites-branch-plan.md).
   A second `--worktree` run of an uncommitted plan removes the ticks of the branch plan.
8. [Lean Claude sessions](20261208-lean-claude-sessions.md).
   Start Claude without unused plugins, skills and connectors. Check first if `claude_args` is sufficient.
9. [Shorter CLAUDE.md](20261208-claude-md-size.md).
   Keep the upstream sync simple. Decide first where the change goes.
10. [Use CODEX_HOME for rollout lookup](rollout-lookup-ignores-codex-home.md).
    The earlier deferred record below requests the same result. Resolve the different value decisions before consolidation; the code still uses the default home.

## Feature work (`worth: yes`)

11. [Marketplace skill for Claude and Codex](ralphex-marketplace-skill.md).
    [PR #39](https://github.com/svtlv/ralphex/pull/39) proposes the implementation. Keep the item open until the default branch meets all acceptance criteria.

## Design decisions (`worth: maybe`, not rejected)

- [OAuth token and keychain order](wrapper-reads-keychain-despite-oauth-token.md).
  Coordinate this decision with external authentication.
- [Codex retry policy](no-codex-retry-tier.md) and [original diagnostic text](pattern-error-discards-cli-diagnostic.md).
  The decisions are related. The required results are different.
- [Mid-operation worktree guard](worktree-guard-refuses-mid-operation-checkout.md).
  Do not remove the guard as routine cleanup.
- [Uncommitted epic blocks a later plan run](20261207-story-epic-blocks-later-plan-run.md).
  Decide how a plain plan run learns which epic belongs to the plan.
- [Copilot wrapper and the design prompt](20261207-copilot-wrapper-design-prompt.md).
  Decide whether Copilot must support the design step.

## Deferred (`worth: later`, not obsolete)

- [Diagnostic aging](diagnostic-window-evicted-only-by-diagnostics.md)
- [Executor helper conventions](executor-helpers-called-only-from-methods.md)
- [Effective pi thinking level](pi-effective-thinking-level-unobservable.md)
- [Unobserved diagnostic classes](system-error-diagnostic-branches-unverified.md)
- [Watcher test shutdown joins](watcher-tests-never-join-start-goroutine.md)
- [Durable completed-worktree progress](worktree-archives-unticked-plan.md)
- [Decomposed plan names on macOS](nfd-plan-name-refused-on-macos.md)
- [Plan commits and a staged case-twin](plan-commit-sweeps-staged-case-twin.md)
- [Codex rollout lookup ignores CODEX_HOME](20261203-codex-rollout-ignores-codex-home.md)
- [Codex session id in the error tail](20261206-codex-session-id-in-error-tail.md)
- [Orphan executor after a ralphex kill](20261206-orphan-executor-survives-ralphex-kill.md)
- [Finalize restart after a moved HEAD](20261206-finalize-restart-after-head-moved.md)
- [Evaluation timeout runs codex again](20261206-external-eval-timeout-reruns-codex.md)
- [Plan restart can select another plan](20261207-plan-restart-can-select-another-plan.md)
- [Plan progress name collision](20261207-plan-progress-name-collision.md)
- [Plan run and design run share a progress file](20261207-progress-name-of-plan-file-and-task.md)
- [Verify the Go image archive checksum](go-image-archive-not-checksum-verified.md)
- [Pin the Go image linter installer and version](go-image-golangci-installer-unpinned.md)

## Existing plans

The [long command-line transport plan](../plans/long-lines-plan.md) still has unchecked work. Existing Codex stdin transport does not complete Gemini or OpenCode transport, wrapper verification, or the full test suite.

## Records no longer in this list

[Upstream PR #483](https://github.com/umputun/ralphex/pull/483) removed eight records. The [commit](https://github.com/svtlv/ralphex/commit/cd1ca6b18958bc2b4bdae71657b412611dcd6e3a) shows the changes and the deleted records. The CI job checks the tagged package with `go vet`. It does not run the browser tests.
