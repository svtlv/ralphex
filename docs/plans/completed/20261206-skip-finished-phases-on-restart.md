# Skip finished phases on restart (Story 7 of persistent session resume)

## Overview

A restarted run of the same plan, mode, branch and executor must not repeat the phases that the previous run finished. When a phase finishes, ralphex writes it to a small record file beside the progress file. A restarted run reads this file, skips each finished phase with one log line, and starts at the first unfinished phase. That phase can then resume its interrupted session (Story 3 and later). The task phase also starts no session when the plan has no unchecked task.

## Context

- Epic: `docs/designs/20261203-persistent-session-resume.md`, section "Story 7" and open questions 8 and 9.
- Files involved: `pkg/session/` (new `phases.go`), `pkg/progress/progress.go` (`archiveAndTruncateCompleted`), `pkg/processor/phase/phase.go` (`Deps`), new `pkg/processor/phase/finished.go`, `pkg/processor/runner.go`, `pkg/processor/phase/task.go`, `pkg/processor/phase/external_review.go`, `pkg/processor/phase/finalize.go`, `pkg/processor/runner_test.go`, `cmd/ralphex.windows/main.go` (wiring near `SetSessionStore`), `pkg/web/watcher.go` (test only), `docs/backlog/`, `CLAUDE.md`.
- Related patterns: the session record store (`pkg/session`: 0600, temp file and rename, `ErrDiscarded`, fixed temp name), `roundStore` and `planFileHash` in `pkg/processor/phase/round.go`, late-bound `Deps` setters on `Runner`, consumer-side interfaces with moq mocks, `BranchReader.MergeBase`.
- Dependencies: none new. Git answers the ancestor question through the existing `MergeBase`, so there is no new git method and `hg2git.sh` needs no change.

### Decisions (open questions settled by this plan)

- Question 8, where finished phases are stored: in `pkg/session`, a second file `phases-<stem>.json` beside the progress file (`progress.txt` gives `phases.json`). Mode 0600, atomic write under the progress flock, no `progress-` prefix so the dashboard ignores it. The session record stays at version 1. The phases file has its own version 1.
- Question 9, HEAD moved by a commit outside ralphex: still skips. Only a rewrite (recorded HEAD is not the current HEAD and not an ancestor of it) runs the phases again.
- Skippable phase names, in run order: `task`, `first-review`, `review-loop`, `external-review`, `post-external-review`, `finalize`. The runner modes use the part of this order that they run today.
- The file holds a contiguous prefix of finished phases. Before a phase runs, every entry from that phase onward is deleted. Once one phase runs, all later phases run too, because the re-run phase may have made commits.
- Run-level fields: format version, mode, executor kind (`claude` or `codex`). The executor kind describes the task and internal review executors only. A mismatch ignores the whole file, logs the reason and deletes it.
- Entry fields: name, plan path, plan hash (same `planFileHash` as the session record), branch, HEAD at the end of the phase, finish time. Every entry after `task` also keeps the review base ref and its base commit (the merge base of the base ref and HEAD, read through `BranchReader.MergeBase` like the session record), because the review diff and the finalize rebase depend on them. The `external-review` entry also keeps `had_findings` and the effective external tool (`codex` or `custom`, from `ExternalReviewPhase.Tool()`), because a restart after it must know whether the post-external review runs, and a result from another tool must not be reused.
- Plan identity: the guard compares the plan path as well as the hash. `progressFilename` can give two plans with the same basename the same log path, so equal contents in two plans must not skip. The path is the plan path the run resolved (`Config.PlanFile`, made absolute and cleaned), the same value that feeds `planFileHash`. A planless run (`--review` or `--codex-only` with no plan file, `Config.PlanFile` empty) is valid: its path and hash are both empty, and two empty values match. A set plan path with an unreadable plan is never recorded.
- Guard for each entry: plan path and plan hash equal, branch equal (two empty names match, like `Record.Mismatch`), HEAD equal or an ancestor of the current HEAD. For entries with a base ref: base ref equal, and the base commit equal to the current merge base of the base ref (an empty base commit on either side is a mismatch while a base ref is set, like `Record.Mismatch`). For `external-review`: the saved tool equals the current effective tool. The ancestor test is `MergeBase(recorded)` equal to the recorded value. An unreadable plan, branch, HEAD or merge base, or a failed ancestor test, is a mismatch. A mismatch logs `not skipping <phase>: <reason>` (no hash, path, branch or ref value in the reason) and runs the phase.
- A phase is recorded only when its plan hash (unless the run has no plan file), branch and HEAD are readable and not empty, and, for the entries that carry them, the base commit and tool are known. A failed write of a new entry only logs a warning: the entries before it stay valid.
- Fail closed on invalidation: the cut of stale entries must succeed before a phase runs. A failed write or delete would leave old entries on disk, and a rerun that restores the old plan hash and then stops could let the next run skip phases from those entries. `Skip` therefore returns an error when the cut (or the delete of a mismatched file) fails, the runner stops without running the phase, and the failed run keeps the file as it was.
- Only a clean finish is recorded. `ExternalReviewPhase.Run` returns nil after a manual break, and `FinalizePhase.Run` returns nil when it is disabled, after an ordinary executor error and after a `FAILED` signal, so a nil error is not enough. Task 4 adds an explicit completion result to both phases, and the runner records a phase only when that result says completed.
- Known limit: the plan hash is compared with the plan at restart time. If a later phase edits the plan file, the earlier entries no longer match and those phases run again. The task phase then starts no session if all tasks are ticked.
- A `Completed:` run already archives its log on reuse. That step also deletes the phases file, so a new `--review` run on the same path runs every phase. A failed or interrupted run keeps the file.

## Development Approach

- **Testing approach**: Regular (code first, then tests)
- Complete each task fully before moving to the next
- Table-driven tests with testify, one `_test.go` file per source file, moq mocks in `mocks/`, tests use `t.TempDir()` only
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**
- Keep phase behavior out of `Runner`: the runner only asks the finished-phases helper whether to skip and tells it when a phase is done

## Implementation Steps

### Task 1: Phases record store in pkg/session

**Files:**
- Create: `pkg/session/phases.go`
- Create: `pkg/session/phases_test.go`

- [x] add `PhasesPath(progressPath)` (`progress-<stem>.txt` to `phases-<stem>.json`, `progress.txt` to `phases.json`) and `PhasesStore` with `NewPhasesStore`, `Read`, `Write`, `Clear`, mirroring `Store` (0600, temp file `phases-<stem>.tmp` removed before each write and on `Clear`, rename publish, no locking)
- [x] add types `Phases` (version, mode, executor, plan file for diagnosis, ordered `Entries`) and `PhaseEntry` (name, plan path, plan hash, branch, head, base ref, base commit, finished time, `had_findings`, `external_tool`)
- [x] `Write` refuses empty or duplicate entry names, an empty head, and any text field that is not valid UTF-8 (a branch name that cannot round-trip is never recorded, so it never skips)
- [x] `Read` returns `ok=false` for a missing file; an unusable file (corrupt, unknown version, unknown key, empty name, duplicate name) is deleted with its temp copy and the error wraps `ErrDiscarded`
- [x] add `Phases.Mismatch(mode, executor)` and `PhaseEntry.Mismatch(State)` (plan path, plan hash, branch, base ref, base commit, external tool) that return "" or a reason without values; an empty plan path and hash on both sides match (planless run); an empty base commit on either side does not match while a base ref is set (done: the state type is `PhaseState`, because `State` is the session record's; it has no HEAD, so the caller in Task 3 does the ancestor test; a set plan path with an empty hash gives `plan unknown`)
- [x] write tests: round trip, mode 0600, atomic replace and leftover temp file, missing file, each unusable form, each mismatch reason (including plan path, base ref, base commit and external tool), planless entry, path mapping
- [x] run `go test ./pkg/session/...` - must pass before task 2

### Task 2: Delete the phases file with a completed log

**Files:**
- Modify: `pkg/progress/progress.go`
- Modify: `pkg/progress/progress_test.go`
- Modify: `pkg/web/watcher_test.go`

- [x] in `archiveAndTruncateCompleted`, clear `session.NewPhasesStore(f.Name())` next to the session record clear, before the truncate; a failed clear rolls back the new archive like the session record does
- [x] update the doc comment of `archiveAndTruncateCompleted` to name both files
- [x] test: a completed log with a phases file and a session file is archived, both files are gone, the canonical file is truncated
- [x] test: a log with a `Failed:` footer or no footer keeps the phases file
- [x] test: the clear failure path withdraws the archive and keeps the log
- [x] test in the web watcher: `phases-*.json` and `phases.json` are not listed as progress files
- [x] run `go test ./pkg/progress/... ./pkg/web/...` - must pass before task 3

### Task 3: FinishedPhases helper in pkg/processor/phase

**Files:**
- Create: `pkg/processor/phase/finished.go`
- Create: `pkg/processor/phase/finished_test.go`
- Modify: `pkg/processor/phase/phase.go` (`Deps.Phases`, `PhasesStore` interface, `go:generate` line)
- Create: `pkg/processor/phase/mocks/phases_store.go` (generated by moq)

- [x] add the consumer-side `PhasesStore` interface (`Read`, `Write`, `Clear`; `*session.PhasesStore` satisfies it) and the `Phases PhasesStore` field in `Deps`
- [x] add `FinishedPhases` with `NewFinishedPhases(opts)` (config, mode string, log, deps, locator) and exported phase name constants
- [x] `Skip(name, opts...) (session.PhaseEntry, bool, error)`: on the first call read the file once and check mode and executor; for each entry apply the guard in the Decisions section; log `skipping <name>: finished in the previous run` on a skip; on a mismatch or a missing entry log the reason (`not skipping ...`), stop skipping for the rest of the run, and cut the later entries from the file. A `WithTool(string)` option gives the effective external tool for the `external-review` check
- [x] fail closed: the cut (rewrite of the kept prefix, or `Clear` when no entry is kept) and the delete of a mismatched file must succeed before `Skip` returns "run the phase"; on a failure `Skip` returns the error and the runner does not run the phase. A failed cut is never reduced to a warning
- [x] the guard reads the plan path and hash through `planFileHash` and the config (a planless run gives empty values), the base ref from `Config.BaseRef` and the merge base through `Deps.Branch.MergeBase(baseRef)`; it reads the base values only for entries that carry a base ref
- [x] the ancestor test reads the current HEAD from `Deps.Git` and calls `Deps.Branch.MergeBase(recordedHead)`; equal HEAD needs no git call
- [x] `Done(name, opts...)`: read plan path, plan hash, branch, HEAD, base ref and merge base, append the entry to the kept list, write the file; `WithFindings(bool)` and `WithTool(string)` options for the external review; a failed write logs a warning
- [x] all methods are no-ops (never skip, record nothing) on a nil receiver and when `Deps.Phases`, `Deps.Branch` or `Deps.Git` is missing, because the deps are late bound and read on each call
- [x] write tests: skip on exact match; skip when HEAD moved forward by an outside commit (question 9); no skip when MergeBase differs from the recorded HEAD or fails (rewrite); plan changed; two plans with the same basename and identical contents but different paths do not skip; branch changed; `--base-ref` changed, and the merge base of the same ref moved; external tool changed from `codex` to `custom` (the `external-review` entry is not reused and the later entries are cut); mode or executor changed; discarded file; stop-skipping rule (a later entry is not used after an earlier phase runs); the file is cut at the first phase that runs; fail closed: a store whose `Write` and `Clear` fail makes `Skip` return an error, so the phase does not run, and a store that fails once then works does not leave old entries; `Done` with an unreadable value records nothing; `had_findings` and tool round trip; planless runs in the `review` and `codex-only` modes (empty plan path and hash) record and skip on restart; no-op when deps are missing
- [x] run `go test ./pkg/processor/phase/...` - must pass before task 4

### Task 4: Wire phase skipping into the Runner and main

**Files:**
- Modify: `pkg/processor/runner.go`
- Modify: `pkg/processor/runner_test.go`
- Modify: `pkg/processor/phase/external_review.go` and `external_review_test.go` (completion result)
- Modify: `pkg/processor/phase/finalize.go` and `finalize_test.go` (completion result)
- Modify: `cmd/ralphex.windows/main.go`
- Modify: `cmd/ralphex.windows/main_test.go` (wiring test, if the existing tests cover `newPlanRunner` or its sibling)

- [x] build `FinishedPhases` in `NewWithExecutors` from the shared `deps`, the plan locator and `cfg.Mode`; keep it on the `Runner`; add `SetPhasesStore` like `SetSessionStore` (done: the helper also got `Unfinished()`, which the runner calls for a phase that ran without a clean finish, so no later phase is recorded behind it and the file stays a contiguous prefix)
- [x] add an explicit completion result to the external review: `ExternalReviewOutcome` gets `Completed bool`, set true only when the loop ends normally (the review-done stop, stalemate, or max iterations reached); it stays false after a manual break (`errExternalReviewBreak`, which `Run` turns into a nil error), after an error, and when the tool is `none`. `HadFindings` keeps its meaning
- [x] add an explicit completion result to finalize: a `FinalizeOutcome{Completed bool}`, true only when finalize is enabled, the executor returned no error, no pattern error was handled and the signal is not `FAILED`. Keep best-effort behavior: the pipeline still continues and `Run` still returns nil for those cases. Add `RunOutcome(ctx) (FinalizeOutcome, error)`, keep `Run` as a thin wrapper, and change the runner's `finalizePhaseRunner` interface (and its fakes) to the outcome method
- [x] in `runFull`, `runReviewOnly`, `runCodexOnly`, `runTasksOnly` and `runExternalAndPostReview`, wrap each phase call: call `Skip(name)`; on an error return it without running the phase; on a skip continue; else run the phase and call `Done(name)` only after a nil error and a completed result; set the phase holder and print the section header only when the phase runs (done: `Done` is also skipped when the context is canceled, because a killed wrapper can exit 0)
- [x] external review: when it is skipped, take `HadFindings` from the entry, then continue with the post-external review or finalize exactly as before; the entry is recorded with `WithTool(p.Tool())` and `WithFindings`; an external review that failed, was aborted or was ended by a manual break is never recorded; tool `none` records no external entry
- [x] a phase that returns an error, an abort, a FAILED outcome or a non-completed result is not recorded
- [x] in `main.go` call `r.SetPhasesStore(session.NewPhasesStore(log.Path()))` beside `SetSessionStore`
- [x] runner tests with a real `PhasesStore` in `t.TempDir()`, fake branch reader and git checker, and counting phase fakes: (a) a first run fails in the external review, the second run skips task, first review and review loop and enters the external review; (b) a restart during the post-external review skips the external review but still runs the post-external review when `had_findings` was true; (c) a plan edit runs every phase; (d) another branch runs every phase; (e) a rewritten HEAD runs every phase; (f) a completed run followed by a new run runs every phase, through the real reopen path: finish a full run with a real `progress.NewLogger` (dir in `t.TempDir()`), call `Close` so the `Completed:` footer is written, reopen the same log path with `progress.NewLogger` (which archives the log and deletes the phases file), build a new `PhasesStore` from the new logger path and check that the new `ModeReview` run runs each enabled phase and logs no `skipping` line; (g) tasks-only, review-only and codex-only modes, where review-only and codex-only run planless (empty `PlanFile`) and a restart in each still skips the recorded phases; (h) no store wired runs every phase and writes nothing; (j) a manual break in the external review (completed result false) leaves the phase unrecorded, so the next run enters it again; (k) finalize disabled, finalize with an executor error and finalize with a `FAILED` signal each leave the finalize phase unrecorded, while a clean finalize records it; (l) the same plan, branch and HEAD with another `--base-ref`, and with the external tool changed from `codex` to `custom`, run the affected review phases again; (m) a failing store (`Write` and `Clear` fail) stops the run with an error and the phase does not run; (n) two plans with the same basename in different directories and identical contents do not skip each other's phases
- [x] required test (i), restart interrupted in the pre-external review loop. Use a real `session.Store` and a real `PhasesStore`, both in `t.TempDir()`, the real `ReviewPhase`, a fake executor that records every `RunSession` call, and fake branch reader and git checker. First run: task and first-review finish and are recorded in the phases file, then the run is interrupted inside `ReviewPhase.Loop`, which leaves a session record with step `loop` and a known session id. Second run, same plan, branch and mode: task and first-review are skipped, so `ReviewPhase.First` never runs and never clears the record. Assert that (1) the executor sees no call for the task and first-review phases; (2) the session record with step `loop` still exists after the skip and holds the same id; (3) the first loop call carries `SessionSpec{ID: <recorded id>, Resume: true}` with the short resume prompt, and no call starts a new session. Add a control case in the same test with no phases store wired: `First` runs, sees the step mismatch and deletes the `loop` record, and the loop starts a new session. The control case proves that the test fails on the old behavior, and that skipping is what keeps the record
- [x] update existing runner tests, external review tests and finalize tests that count log lines or calls or use the old `Run` shape, if any break
- [x] run `go test ./pkg/processor/... ./cmd/...` - must pass before task 5

### Task 5: Task phase starts no session when every task is ticked

**Files:**
- Modify: `pkg/processor/phase/task.go`
- Modify: `pkg/processor/phase/task_test.go`
- Modify: `pkg/processor/runner_test.go`

- [x] at the start of `TaskPhase.Run`, before the first iteration, return nil with a log line when `HasUncompletedTasks()` is false (the plan has no unchecked task, or the plan file is already archived)
- [x] keep the existing parse-error behavior: an unparseable plan still counts as having open tasks, so the loop runs
- [x] test: a plan with every task ticked makes zero executor calls and `Run` returns nil
- [x] test: a plan with one unchecked task still runs the loop and the existing completion rules
- [x] update `TestRunner_RunTasksOnly_Success` and `TestRunner_RunTasksOnly_NoReviews` in `pkg/processor/runner_test.go`: both use fully ticked plans and expect one executor call, so give each plan one unchecked task (the mock still returns the completion signal) and keep the one-call assertion. Search `runner_test.go` and the other runner-level tests for more fully ticked plan fixtures and fix each one before the test gate (done: a mock that returns the completion signal on an open plan makes the loop continue, so the runner tests use `newTickingExecutor`, whose first call ticks the plan, and the plan fixture `openPlan`; nine runner fixtures, the table test and the `WaitOnLimit` test in `executor_factory_test.go` changed, and a runner test for the all-ticked plan was added)
- [x] check the existing task tests and the executor-level tests; update any test that relied on a session starting for an all-ticked plan
- [x] run `go test ./pkg/processor/...` - must pass before task 6 (the gate includes the updated runner tests)

### Task 6: Backlog cleanup and project notes

**Files:**
- Delete: `docs/backlog/20261203-restart-repeats-finished-phases.md`
- Modify: `docs/backlog/README.md`
- Modify: `CLAUDE.md`

- [x] delete the fixed backlog item and its line in the "Deferred" list of `docs/backlog/README.md` (done: no other file links to the item except the epic design and completed plans, which stay as history)
- [x] add a Key Patterns bullet to `CLAUDE.md` for the phases file: location and name, contents, contiguous-prefix rule, guard (plan path and hash, branch, base ref and base commit, HEAD equal or ancestor through `MergeBase`, effective external tool for `external-review`), `had_findings`, the fail-closed cut (an error stops the run before the phase), the completion results of the external review (a manual break is unfinished) and finalize (disabled, failed or `FAILED` is unfinished), planless runs, deletion with a completed log, the known plan-edit limit, and the task phase rule
- [x] in the Review-round session resume bullet, replace the last sentence ("Until Story 7 of `docs/designs/20261203-persistent-session-resume.md` skips finished phases, a restart that was interrupted in a later step runs `First` first, and that call clears the record") with the new behavior: a restart skips the phases that the phases file records as finished, so an interrupted `Loop` or `loop-post-external` step is reached without `First` running. `First` therefore does not clear the record, and the loop session can resume. Name the one case that remains: when the phases file is missing or does not match, `First` still runs first and clears a record of a later step
- [x] leave `llms.txt` and `README.md` to Story 6, which describes phase skipping beside session resume
- [x] no code change, no new test; run `go test ./...` once to confirm that nothing depends on the removed files (done: every package passes)

### Task 7: Verify acceptance criteria

- [x] run full test suite: `make test` (done: every package passes, total coverage 90.8%)
- [x] run linter: `make lint` (done: 0 issues)
- [x] run `make fmt` and confirm no diff (done: `gofmt -s` leaves no diff; `goimports` is not installed on this machine, so `make fmt` stops at that step; the import blocks of the new files were checked by hand)
- [x] cross-compile check: `GOOS=windows GOARCH=amd64 go build ./...` (done: builds)
- [x] verify test coverage of the new files is 80% or higher (done: `pkg/session/phases.go` and `pkg/processor/phase/finished.go` have every function at 84.6% or higher)
- [x] confirm the four "done when" cases of Story 7 each have a passing test: restart during the external review (`TestRunner_Restart_SkipsFinishedPhases`), restart after a plan edit or on another branch (`TestRunner_Restart_ChangedStateRunsEveryPhase`), all-ticked plan with no task session (`TestTaskPhase_Run_NoUncompletedTasksStartsNoSession`, `TestRunner_RunTasksOnly_AllTasksTicked_StartsNoSession`), completed run then new run (`TestRunner_Restart_CompletedRunThenNewRunRunsEveryPhase`)
- [x] confirm that tests (f), (j), (k), (l), (m) and (n) of Task 4 and the planless restart cases pass (done: `TestRunner_Restart_CompletedRunThenNewRunRunsEveryPhase`, `_ManualBreakInExternalReviewIsUnfinished`, `_FinalizeRecording`, `_ReviewRangeAndToolChanges`, `_FailingStoreStopsTheRun`, `_SameBasenamePlansDoNotSkipEachOther` and `_Modes` with the review-only and codex-only planless cases)
- [x] confirm that test (i) of Task 4 (restart in the pre-external review loop resumes the recorded session) passes, and that its control case shows the record deleted when no phases store is wired (done: `TestRunner_Restart_InterruptedReviewLoopResumesRecordedSession`, both subtests pass)

## Post-Completion

- Ask the user before the toy end-to-end test (`scripts/internal/prep-toy-test.sh`), because it uses claude and codex credits. Run it only after approval: kill a full run during the external review, restart it, and check the log for `skipping task`, `skipping first-review` and `skipping review-loop`.
- Story 6 (documentation) updates `llms.txt` and `README.md` for phase skipping.
