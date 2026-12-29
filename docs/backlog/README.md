# Backlog navigation

The linked records contain the requirements and the `worth` decisions. This order is a recommendation. It does not change upstream policy or set a schedule.

## First: host-mount boundary (`worth: yes`)

1. [Repository-selected host mounts](docker-wrapper-mounts-repo-chosen-host-dirs.md).
   Select a fail-closed policy for repository targets. Keep user-controlled global symlinks. Verify the mount arguments with isolated test data.

## Next: actionable fixes (`worth: yes`)

2. [External authentication without local Claude credentials](wrapper-blocks-users-without-local-claude-creds.md).
   Select provider-neutral credential requirements. Existing gateway instructions do not remove the wrapper credential gate.
3. [Reject unknown pi thinking levels](pi-ignores-unknown-thinking-level.md).
   Check upstream behavior before you select a fix for this fork. Reporting the effective thinking level does not complete this input-validation work.
4. [Restart after a killed worktree run](20261206-worktree-restart-after-crash.md).
   A killed `--worktree` run blocks the restart, so session resume cannot start.
5. [Worktree rerun overwrites the branch plan](20261207-worktree-rerun-overwrites-branch-plan.md).
   A second `--worktree` run of an uncommitted plan removes the ticks of the branch plan.
6. [Lean Claude sessions](20261208-lean-claude-sessions.md).
   Start Claude without unused plugins, skills and connectors. Check first if `claude_args` is sufficient.
7. [Shorter CLAUDE.md](20261208-claude-md-size.md).
   Keep the upstream sync simple. Decide first where the change goes.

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
- [Unobserved diagnostic classes](system-error-diagnostic-branches-unverified.md)
- [Durable completed-worktree progress](worktree-archives-unticked-plan.md)
- [Decomposed plan names on macOS](nfd-plan-name-refused-on-macos.md)
- [Plan commits and a staged case-twin](plan-commit-sweeps-staged-case-twin.md)
- [Show the correct inherited Codex config path](banner-names-default-codex-config.md)
  This is a banner-label decision. The rollout lookup already uses CODEX_HOME; see the completion record below.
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

### Earlier upstream removals

[PR #41](https://github.com/svtlv/ralphex/pull/41) removed the following files before this review. This review replaces their stale index links with historical links; it does not remove those files again.

- [`gateway-env-route-undocumented.md`](https://github.com/svtlv/ralphex/blob/24433a7c07/docs/backlog/gateway-env-route-undocumented.md): [gateway environment instructions](../custom-providers.md#anthropic-compatible-gateways-no-wrapper-needed) now exist. The separate wrapper credential gate remains open above.
- [`unquote-comment-understates-git-quoting.md`](https://github.com/svtlv/ralphex/blob/24433a7c07/docs/backlog/unquote-comment-understates-git-quoting.md): the comment in [`extractPathFromPorcelain`](../../pkg/git/external.go) now names spaces, quotes, backslashes, control bytes, and the default non-ASCII quoting.
- [`executor-helpers-called-only-from-methods.md`](https://github.com/svtlv/ralphex/blob/24433a7c07/docs/backlog/executor-helpers-called-only-from-methods.md): the five named helpers are now methods in [`executor.go`](../../pkg/executor/executor.go).
- [`pi-effective-thinking-level-unobservable.md`](https://github.com/svtlv/ralphex/blob/24433a7c07/docs/backlog/pi-effective-thinking-level-unobservable.md): the [pi wrapper](../../scripts/pi-as-claude/pi-as-claude.sh) now reports a different effective level from the first assistant `message_end`. Unknown input values remain a separate open item.
- [`watcher-tests-never-join-start-goroutine.md`](https://github.com/svtlv/ralphex/blob/24433a7c07/docs/backlog/watcher-tests-never-join-start-goroutine.md): [`startWatcherForTest`](../../pkg/web/watcher_test.go) now cancels and joins the watcher before it closes the session manager. This navigation update is not a new Windows runtime verification.

### CODEX_HOME rollout lookup — completed before this review

[PR #41](https://github.com/svtlv/ralphex/pull/41) brought the fix into `windows` on December 23, 2026. This review records that earlier fix; it changes no executor behavior.

- [`rollout-lookup-ignores-codex-home.md`](https://github.com/svtlv/ralphex/blob/329e168a47978e27ef6ccd1969cc1570a8842f29/docs/backlog/rollout-lookup-ignores-codex-home.md), added December 9, and [`20261203-codex-rollout-ignores-codex-home.md`](https://github.com/svtlv/ralphex/blob/329e168a47978e27ef6ccd1969cc1570a8842f29/docs/backlog/20261203-codex-rollout-ignores-codex-home.md), added December 3, requested the same lookup fix. The earlier record also required a test with a temporary CODEX_HOME. Both requirements are complete.
- [`lookupRolloutFile` and `CodexHomeDir`](../../pkg/executor/codex.go) use a nonempty CODEX_HOME, then the default `~/.codex`. [`TestCodexExecutor_findRolloutFile`](../../pkg/executor/codex_test.go) checks the custom home, its priority over the default, literal directory names, and default lookup. The [build on the current default commit](https://github.com/svtlv/ralphex/actions/runs/51275389242/job/158389882641) passed. No test was run locally for this documentation review.
- The former `yes` and `later` value decisions do not need a new implementation decision after this fix. The separate inherited-config banner label remains deferred above. Restore the linked historical record if later evidence shows a lookup regression.

[Upstream PR #483](https://github.com/umputun/ralphex/pull/483) removed eight records. The [commit](https://github.com/svtlv/ralphex/commit/cd1ca6b18958bc2b4bdae71657b412611dcd6e3a) shows the changes and the deleted records. The CI job checks the tagged package with `go vet`. It does not run the browser tests.
