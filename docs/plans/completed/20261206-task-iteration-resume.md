# Task iteration resume (Story 4 of persistent session resume)

## Overview

Each task iteration of `TaskPhase.Run` runs through `sessionRound` with step key `task-<position>`. An interrupted task resumes its own session. Every other task starts a NEW session. This is Story 4 of `docs/designs/20261203-persistent-session-resume.md`.

User rule (from the epic): every task starts in a new session. Only the SAME task that was interrupted and is still current resumes. Interrupts are: Ctrl+\ pause, user stop, FAILED retry, timeout, rate limit and a process restart. A ticked task, a new task or a changed plan starts fresh. Plan hash, branch and HEAD stay the guard.

Settled decisions (this Overview is the record; the design file is not edited by this story, because the autopilot flow owns it):

- Open question 6 (does a pause resume need the plan file mtime): NO. The plan hash covers an edit. mtime would also be wrong: the task session ticks checkboxes in the plan itself, so mtime changes during every healthy session and would never match.
- Gap found in the epic text: a plain SHA-256 of the plan file cannot be the task guard. The task session edits the plan (`[ ]` to `[x]`), so after a partial tick the stored hash would differ from the current hash and no restart would ever resume. The task step therefore hashes the plan with checkbox state normalized (`[x]`/`[X]` read as `[ ]`). Any other edit of the plan text changes the hash. Limit: when the session adds a note after a tick (for example `[x] manual test (skipped - not automatable)`), the text changed, so that restart starts fresh. This fails safe.
- The step key `task-<position>` already holds which task is current (first task with an unchecked box), so normalized hashing loses no information.
- The task step does not use the review base ref or base commit. A task session does not read a review range, and a VCS wrapper without `merge-base` would otherwise block every task resume (`base commit unknown`).
- A pause (Ctrl+\) drops the in-memory round but keeps the record. The next iteration builds a new round, and the restore step applies the full match (plan hash, step, branch, HEAD). So a pause with an unchanged plan resumes, and a pause with an edited plan starts fresh, through the same code as a restart. A round that cannot persist (no store, no git) starts fresh after a pause, as today.
- Ends that clear the record (`Done`): a normal iteration end (no signal), a completion signal, a FAILED signal after the retries are used up, and a round dropped because the position or HEAD changed. Ends that keep it: pause, user abort, canceled context, executor or pattern error, timeout, interrupted sleep, and a FAILED signal that will be retried.
- A timeout of the same task resumes once and then starts a new session. HEAD moved or unknown during a timed-out iteration starts a new session. This is the same rule as the review loop.
- Merge-conflict rule: Stories 5 and 7 change `pkg/processor/phase` in parallel. This story does not touch `review.go`, `phase.go` or the design file. The task-side timeout handling and the session timeout reader live in `task.go` as `TaskPhase` methods. A small duplication of the review code is accepted on purpose.
- No new config key, no new signal, no change to `task.txt`.

## Context

- Files involved: `pkg/processor/phase/task.go`, `pkg/processor/phase/round.go` (the store option and plan hash helper in Task 1, the fallback context in Task 3), `pkg/processor/runner.go` (`NewWithExecutors`), `pkg/plan/parse.go`, tests beside each, `CLAUDE.md`
- `cmd/ralphex.windows/main.go` (`createRunner`) needs no change: it already applies `SetGitChecker`, `SetSessionStore` and `SetBranchReader` after `processor.NewWithExecutors` built the phases, and the task phase reads them late through the shared `phase.Deps`
- Not touched: `pkg/processor/phase/review.go`, `pkg/processor/phase/phase.go`, `docs/designs/20261203-persistent-session-resume.md`
- Related patterns: `sessionRound` and `roundStore` (Story 3), `ReviewPhase.Loop` round lifecycle (`newRound`, `afterTimeout`, `Done`) as the model to mirror, `reviewWorld` and `scriptedSessions` test helpers in `review_test.go` and `round_test.go` (reuse, do not edit), `TestTaskPhase_Run_BreakWithPauseResume` for the pause setup
- Dependencies: Story 3 (merged). No new external dependency.
- Out of scope: plan creation, external review, finalize (Story 5), skip of finished phases (Story 7), full documentation rewrite (Story 6)
- Side findings rule: fix a small issue inside this scope now. Record any other real issue as one file in `docs/backlog/` (format in `docs/backlog/README.md`) and do not fix it here.

## Development Approach

- **Testing approach**: Regular (code first, then tests)
- Complete each task fully before moving to the next
- Keep `Runner` free of phase behavior (project rule); all new behavior stays in `pkg/processor/phase`
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**

## Implementation Steps

### Task 1: Checkbox-insensitive plan hash for the task step

**Files:**
- Modify: `pkg/plan/parse.go`, `pkg/plan/parse_test.go`
- Modify: `pkg/processor/phase/round.go`, `pkg/processor/phase/round_test.go`

- [x] add `plan.NormalizeCheckboxes(content []byte) []byte` next to `checkboxPattern`: it rewrites `[x]` and `[X]` at the start of a list checkbox line to `[ ]` and changes nothing else; compile its regexp once at package level
- [x] give `newRoundStore` a variadic option list and add the option `withTaskIdentity()`: the plan hash is the SHA-256 of `NormalizeCheckboxes(content)`, and `baseRef` and `baseCommit` stay empty for the record
- [x] put the hash in one helper, `taskPlanHash(planFile string) (string, error)`, in `round.go`; `withTaskIdentity()` and the in-memory guard of Task 3 both call it, so the two checks cannot differ
- [x] keep the default hash and base handling of `newRoundStore` unchanged for the review phase (Task 3 makes one more edit in `round.go`, the fallback context)
- [x] write tests for `NormalizeCheckboxes`: tick state changes give the same output, a text edit gives different output, indented boxes, `[X]`, lines that are not checkboxes, boxes in fenced blocks (normalized too, harmless for a hash)
- [x] write tests for `withTaskIdentity`: ticking a box keeps the hash, editing text changes it, a failing `MergeBase` does not block a match, the review default still hashes raw bytes
- [x] run project test suite - must pass before task 2

### Task 2: Task resume prompt, timeout helpers and git wiring in the task phase

**Files:**
- Modify: `pkg/processor/phase/task.go`, `pkg/processor/phase/task_test.go` (`newTestRunner`)
- Modify: `pkg/processor/runner.go`, `pkg/processor/runner_test.go`

- [x] add `resumeTaskPrompt` in `task.go`: the previous session of this task was interrupted; continue the same task where you stopped; the plan file may already show boxes you ticked, so read it again; do not repeat finished work; follow the completion rules of the original instructions exactly (tick a box only when its work is done, commit as instructed, send a signal only where those instructions require one). It must not demand a signal by itself.
- [x] add `TaskPhase.sessionTimeout()` in `task.go`: the configured per-session timeout, 0 when `AppConfig` is nil (same reading as `ReviewPhase.sessionTimeout`, duplicated on purpose)
- [x] add `TaskPhase.afterTimeout(round, roundHead)` in `task.go`: HEAD moved or unknown means `Done` and return nil; otherwise `noteTimedOut` and return the round (same rule as `ReviewPhase.afterTimeout`, duplicated on purpose)
- [x] add `Git *GitState` to `TaskPhaseOpts` and `TaskPhase`; pass `Git: git` in `processor.NewWithExecutors` (`pkg/processor/runner.go`), where the shared `git := phase.NewGitState(deps, log)` already exists and the task phase already gets `Deps`; pass it in `newTestRunner` too. Do not edit `createRunner`: it belongs to the CLI package and applies the setters after construction
- [x] write tests in `task_test.go`: `sessionTimeout()` with and without `AppConfig`; `afterTimeout` for moved, unknown and unchanged HEAD
- [x] write a reflection test in `pkg/processor/runner_test.go`, modeled on `TestNewWithExecutors_PassesDepsAndLocatorToReviewPhase`: the task phase from `NewWithExecutors` shares the runner `deps` pointer, gets the plan locator and a non-nil `git` field
- [x] run project test suite - must pass before task 3

### Task 3: Run each task iteration through sessionRound

**Files:**
- Modify: `pkg/processor/phase/task.go`
- Modify: `pkg/processor/phase/task_test.go`
- Modify: `pkg/processor/phase/round.go`, `pkg/processor/phase/round_test.go` (fallback context only)

- [x] add a `newRound(ctx, position)` method: it builds `newSessionRound(ctx, p.exec, p.sessionTimeout(), resumeTaskPrompt, p.log, status.PhaseTask, ...)` with `newRoundStore(p.cfg, p.deps, p.locator, "task-<position>", withTaskIdentity())`; set `round.head` only when `p.git.hasGit()`; set `round.startHead` from `headHash()`. A position of 0 (plan unreadable or no unchecked task) builds the round without a store
- [x] in `Run`, keep one `round` across iterations together with a `taskGuard` taken when the round was created: the task position, the `taskPlanHash` and the branch (read through `Deps.Branch`; empty on both sides when no branch reader is wired)
- [x] at the top of every iteration, before a kept round runs again (this covers a FAILED retry, a timeout retry and a normal next iteration), re-read the position, the plan hash, the branch and HEAD. Call `round.Done()` and drop the round (set it to nil) when any of these holds: the current position is unknown (0, plan unreadable or no unchecked task); the position differs from the guard; the plan hash or the branch cannot be read or differs from the guard; HEAD is unknown or moved since `round.startHead`. The in-memory retry then uses the same plan hash, branch and HEAD rules as the restart match. Create a new round when none is kept
- [x] run the iteration with `p.policy.Run(loopCtx, round.Run, prompt, execName)`
- [x] missing-session fallback must respond to Ctrl+\: `fallbackContext` in `round.go` derives from the phase context (`r.parent`), but a break cancels only the iteration context passed to `Run`, so a fallback session would keep running after the break. Change it so the fallback context is a fresh `context.WithTimeout(r.parent, sessionTimeout)` (the fresh full timeout stays) and is also canceled when the context passed to `Run` is canceled with `context.Canceled`; a `DeadlineExceeded` of that call context (the earlier session deadline) must NOT cancel it. Use `context.AfterFunc` and release it when the fallback ends. Compute `FallbackTimedOut` from the fallback's own deadline (`errors.Is(fbCtx.Err(), context.DeadlineExceeded)` with the parent alive), so a break cancel is not reported as a timeout; the phase detects the break through `isBreak` as today. Review behavior stays the same, because the review loop never cancels the call context with `Canceled` apart from the phase abort that already cancels `r.parent`
- [x] manual break: print the existing line, drop the in-memory round WITHOUT `Done` (the record stays), drain, call the pause handler; on abort return `ErrUserAborted` with the record kept; on continue go on with `i--` and `retryCount = 0` as today
- [x] after a break check, return the wrapped executor error with the record kept; then, if the phase context is canceled, return `task phase: <ctx error>` with the record kept (a wrapper can exit 0 with empty output after SIGTERM)
- [x] timeout: use `p.afterTimeout`, then sleep the backoff and continue; an interrupted sleep returns with the record kept
- [x] every `Done` in the phase is followed by dropping the round (set it to nil). `sessionRound.Done()` does nothing when the round does not persist (no store, no git), so without the drop an in-memory round would keep its session id and the next iteration would resume a finished session
- [x] completion signal: `Done` and drop the round; with unchecked boxes left keep the existing warning and continue (the next iteration starts a new session); with none left return nil
- [x] FAILED signal: with retries left keep the round (the retry resumes, after the top-of-iteration guard) and sleep; with retries used up call `Done`, drop the round and return the existing error
- [x] normal iteration end (no signal): `Done`, set the round to nil, sleep as today
- [x] write tests with a scripted session executor (in-memory round, no store): FAILED retry resumes the same id with `resumeTaskPrompt`; two timeouts resume once and then start a new id; a timeout with a moved HEAD starts a new id; a normal end then a tick starts a new id with the full prompt; a changed task position starts a new id; a non-session executor keeps the old behavior (full prompt every call); position 0 persists nothing
- [x] write tests for the in-memory guard: a FAILED retry after the plan text was edited starts a new id; a FAILED retry after a branch change starts a new id; a timeout retry after a plan edit or a branch change starts a new id; an unreadable plan or an unknown task position before a retry starts a new id; a retry after only a checkbox tick still resumes
- [x] write a test for the completion signal with unchecked boxes left and an in-memory round (no store): the next iteration starts a new id with the full prompt, not a resume
- [x] write a test in `round_test.go`: a missing-session fallback is canceled when the call context is canceled with `Canceled` (the Ctrl+\ case) while the phase context stays alive, keeps its own fresh timeout, and is not reported as `FallbackTimedOut` for that cancel; a call context that expired with `DeadlineExceeded` does not cancel the fallback
- [x] run project test suite - must pass before task 4

### Task 4: Persistence scenarios for restart and Ctrl+\ pause

**Files:**
- Modify: `pkg/processor/phase/task_test.go`
- Modify: `pkg/processor/runner_test.go` (one wiring test, `processor` package)

- [x] add a `taskWorld` test helper in `task_test.go` built on the existing `roundWorld` (record file, plan file, branch, HEAD, real session store) that builds one `TaskPhase` per simulated process; reuse `scriptedSessions`
- [x] restart: process one ends with an executor error (record `task-1`); process two with the same world resumes the same id with `resumeTaskPrompt` and logs `resuming the interrupted task session of the previous run`
- [x] restart after a partial tick (the session ticked one box of task 1 before it died): still resumes
- [x] restart after the plan text was edited: starts a new session with the full prompt, logs `previous task session not resumed:` with a reason and never an id, and the old record is gone
- [x] restart after a changed branch, a moved HEAD, a different step (record `task-2`, current task 1), another executor or command: starts fresh in each case
- [x] Ctrl+\ pause with an unchanged plan: the break cancels the session, the pause handler returns true, and the next iteration resumes the same id
- [x] Ctrl+\ pause where the handler edits the plan text: the next iteration starts a new session; a handler that only ticks a box still resumes
- [x] pause then abort (`PauseHandler` returns false): `ErrUserAborted` and the record stays
- [x] a canceled phase context, an executor error and a pattern error each keep the record; a normal iteration end, a completion signal and an exhausted FAILED retry each clear it
- [x] the next task after a tick: task 1 ends normally and the plan shows it ticked; task 2 starts a new id with the full prompt, and the record holds step `task-2`
- [x] a phase without a store or without git never reads, writes or deletes a record (the store mock fails on any call); after a pause such a phase starts a fresh session
- [x] add one `pkg/processor` runner test (`runner_test.go`) for the late-bound wiring: build a `Runner` with `NewWithExecutors`, then call `SetGitChecker`, `SetSessionStore` and `SetBranchReader` the way `createRunner` does, and check that the task phase reads all three through the shared deps (a session-capable mock executor, as in `execution_policy_test.go`, with a first run that ends in an executor error and a second run on a new `Runner` over the same store that resumes). `createRunner` is in the CLI package and cannot be read back (see the comment in `cmd/ralphex.windows/main_test.go`), so no CLI test is added; its three setter calls already exist
- [x] run project test suite - must pass before task 5

### Task 5: Verify acceptance criteria

- [x] run full test suite: `make test` (all packages pass)
- [x] run linter: `make lint` and `make fmt` (lint: 0 issues; `gofmt -s` leaves the tree clean; `goimports` is not installed on this machine, so its step of `make fmt` could not run, and the import groups of every changed Go file were checked by hand)
- [x] verify test coverage of the changed packages meets 80%+ (`pkg/plan` 92.4%, `pkg/processor` 94.4%, `pkg/processor/phase` 95.8%)
- [x] cross-build check: `GOOS=windows GOARCH=amd64 go build ./...` (builds)
- [x] confirm the scope against the commit where Story 4 started, not against the working tree: earlier tasks of this plan are already committed, so a plain `git diff --stat` misses them. Story 4 started at `2f68b98` (`docs(epic): story 3 done`); first check with `git merge-base HEAD 2f68b98` that it is still an ancestor, then run `git diff --stat 2f68b98..HEAD` and `git diff 2f68b98..HEAD -- pkg/processor/phase/review.go pkg/processor/phase/phase.go docs/designs/20261203-persistent-session-resume.md`: the second command must print nothing, and `round.go` shows only the store option, the plan hash helper and the fallback context (`2f68b98` is an ancestor of `HEAD`; the review, phase and design files show no diff; `round.go` shows the store option, the plan hash helper and the fallback context, plus the removal of one `//nolint:unparam` comment that the second caller made unused)
- [x] confirm each "Done when" item of Story 4 has a named test: restart resumes the same task session; pause with an unchanged plan resumes; pause with an edited plan starts fresh; FAILED retry resumes; timeout of the same task resumes; the next task after a tick starts a new session (restart: `TestTaskPhase_RestartResumesInterruptedTask`; pause unchanged or edited: `TestTaskPhase_Run_PauseResumesOrStartsFresh`; FAILED retry and timeout: `TestTaskPhase_Run_InMemoryRound`; next task after a tick: `TestTaskPhase_Run_NextTaskAfterTickStartsNewSession`; late-bound wiring: `TestRunner_TaskPhaseReadsLateBoundSessionWiring`)
- [x] confirm that no new phase code and no new phase test output writes a session id to the progress log. Do NOT claim that the whole progress file is free of ids: the CLI failure footer can still carry a codex session id when codex fails within the first stderr lines (`finalError` puts the stderr tail, with the banner line, into the error). That is the open backlog item `docs/backlog/20261206-codex-session-id-in-error-tail.md`; this story does not fix it and does not edit it, and the phase log tests do not cover the footer (the task phase adds no log call with an id; the restart, pause and mismatch tests call `assertNoSessionID`; the codex failure footer stays the open backlog item)

### Task 6: Update documentation

**Files:**
- Modify: `CLAUDE.md`

- [x] `CLAUDE.md`: add one short task-phase addition to the Review-round session resume pattern bullet (step key `task-<position>`, checkbox-insensitive plan hash, no base ref for tasks, a pause keeps the record); leave the full rewrite to Story 6 (added at the end of the bullet; the two sentences that limited the record to the review phase now name the review and task phases)
- [x] `CLAUDE.md`: fix the one manual-break sentence that says a pause always re-runs the task in a fresh session (it resumes when the plan hash, branch and HEAD match)
- [x] do not touch the design file, `CHANGELOG`, `README.md` or `llms.txt` (the autopilot flow and Story 6 own them)
- [x] if any other real issue was found while working, add one file per issue in `docs/backlog/` and a line in `docs/backlog/README.md` (no new issue found; the old pause wording in `llms.txt` and `README.md` belongs to Story 6, so it needs no backlog file)
- [x] run project test suite - must pass (`make test` passes, total coverage 90.3%)

## Success criteria

- A restarted process resumes the same task session when plan, branch and HEAD still match
- A Ctrl+\ pause with an unchanged plan resumes; with an edited plan it starts a new session
- A FAILED retry and a timeout of the same task resume; the next task after a tick starts a new session
- A session that ticks its own checkboxes does not break the match
- A FAILED or timeout retry in the same process resumes only when the task position, plan hash, branch and HEAD still match; an unknown position starts fresh
- A missing-session fallback stops on Ctrl+\ and keeps its own fresh timeout
- No new config key, no session id written by phase code to the progress log (the codex error tail in the failure footer stays the open backlog item `20261206-codex-session-id-in-error-tail`), review behavior unchanged

## Post-Completion

- Ask the user before the toy end-to-end test (`./scripts/internal/prep-toy-test.sh`): it uses claude and codex credits. Run it only after approval, kill ralphex during task 1, restart it, and check the progress file for `resuming the interrupted task session of the previous run`.
- Story 6 rewrites `CLAUDE.md`, `llms.txt` and `README.md` for all phases. The autopilot flow records open question 6 in the design file.
