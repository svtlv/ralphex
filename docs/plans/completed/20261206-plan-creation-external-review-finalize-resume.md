# Story 5: Plan creation, external review and finalize resume

## Overview

Story 3 made `sessionRound` persist its session in the record file beside the progress file. Only the review phase uses it. This story gives the same restart resume to three more phases:

- plan creation: one step, "iteration"
- external review: the codex review step and the claude evaluation step, each with its own step key
- finalize: one step

Each phase gets its own short resume prompt. The custom review script keeps its fresh call and never resumes.

Open question 7 (plan creation after the user answered a QUESTION and the process died before the next iteration) is settled here. The answer is: fresh session. The record is cleared when the iteration ends with QUESTION, PLAN_DRAFT or PLAN_READY, as soon as the executor returns and before the user is asked. The next iteration starts fresh and reads the Q&A and the draft review from the progress file, as it does today. A revise feedback that was only in memory is also in the progress file, so it is not lost.

## Context

- Files involved:
  - `pkg/processor/phase/round.go` (round, `roundStore`, `newRoundStore`, resume prompts)
  - `pkg/processor/phase/plan_creation.go`
  - `pkg/processor/phase/external_review.go`
  - `pkg/processor/phase/finalize.go`
  - `pkg/processor/phase/phase.go` (`Deps`, opts)
  - `pkg/processor/runner.go` (phase construction, passes `deps`, `locator`, `git`)
  - `cmd/ralphex.windows/main.go` (plan-mode runner wiring, `newPlanRunner` call site of `ModePlan`)
  - `CLAUDE.md`, `docs/designs/20261203-persistent-session-resume.md` (row 7)
- Related patterns: `ReviewPhase.newRound`, `First`, `Loop` (round per step, `Done()` at every normal end, record kept on executor error, canceled context and timeout); `newRoundStore`; `scriptedSessions` and `roundWorld` helpers in `round_test.go`.
- Dependencies: Stories 1, 2 and 3 are merged (`pkg/session`, `SessionSpec.OnStart`, `sessionRound`). No new packages and no new config keys.

### Design decisions settled by this plan

1. Plan hash of plan creation is the SHA-256 of the plan description, not of a plan file. The phase has no plan file yet.
2. Plan creation has no review range, so its record keeps no base ref and no base commit. Plan mode otherwise gets `master` as base ref, and a repo without that branch would never match ("base commit unknown"). The codex review step and the evaluation step keep the base ref, because they diff against it. Finalize has no review range either, but its default prompt rebases onto `origin/{{DEFAULT_BRANCH}}`. So the finalize record keeps the rebase target as its base ref: `origin/` plus the same `Config.baseRef()` value that fills `{{DEFAULT_BRANCH}}`. The base commit is the merge base of that target and HEAD, read through `BranchReader.MergeBase`. A changed `--base-ref` or `default_branch` then gives a mismatch and a fresh session, and a session never resumes work on the old target. An unreadable target gives "base commit unknown" and a fresh session.
3. The codex review step records executor "codex" and the codex command, because it runs the external codex executor even in claude mode. The evaluation step records the executor and command of the review executor (claude).
4. The evaluation step key depends on the tool: `claude-eval` after codex review, `claude-eval-custom` after a custom script. A session whose context came from one tool is never resumed after the configured tool changed. The custom script itself has no round and no record.
5. Restart order problem: a restarted external review starts at its codex review step, but an interrupted evaluation left a `claude-eval` record. The codex step would find "step changed" and delete that record. Fix: at iteration 1, before the codex step, the phase asks the evaluation round `Pending()`. `Pending()` first peeks at the record (it only reads, and does not delete a record of another step). It restores the round only when the record belongs to the evaluation step. A pending evaluation is resumed directly with a resume-only round. The codex output is lost after a restart, so a refused resume cannot start a new evaluation, and neither can a changed HEAD (see Task 1). It then logs a line, clears the record, and the iteration continues with the codex review step as today. A pending evaluation shows that earlier findings existed and that Claude may already have edited files. So the run counts as one with findings (`HadFindings` is true whatever the evaluation returns), and it takes no part in stalemate counting: its "before" snapshot is unknown, because the killed session may have edited files before the restart.
6. Timeouts: a timed-out codex review step keeps its record (`noteTimedOut`), and the retry iteration builds a new round that resumes it from the record (second timeout drops it). A timed-out evaluation calls `Done()`, because the retry iteration runs the codex review again, as today, and a resumed evaluation session would never see the new codex output. The "resuming ... of the previous run" log wording stays for these in-process resumes.
7. Finalize resumes only while HEAD is unchanged (the existing match rule). A finalize that died after it rebased or squashed starts fresh. This is conservative, and it is recorded as a backlog item.
8. Plan-review mode (`--plan-review`) stays out of scope. Only the plan-creation runner gets the store, the branch reader and the git checker.

## Development Approach

- **Testing approach**: Regular (code first, then tests), one task at a time
- Complete each task fully before moving to the next
- Table-driven tests with testify, one `_test.go` per source file, mocks from moq in `mocks/`
- No session id in any log line or error text
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**

## Implementation Steps

### Task 1: Round building blocks for the new phases

**Files:**
- Modify: `pkg/processor/phase/round.go`
- Modify: `pkg/processor/phase/round_test.go`

- [x] add step keys: `stepPlanIteration` ("iteration"), `stepCodexReview` ("codex-review"), `stepClaudeEval` ("claude-eval"), `stepClaudeEvalCustom` ("claude-eval-custom"), `stepFinalize` ("finalize"), and a helper `evalStep(tool)`
- [x] give `newRoundStore` optional settings: executor kind and command override (for the codex review step), plan description hash instead of the plan file hash, no base ref (plan creation), and a base ref prefix (finalize passes `origin/`, so the record keeps `origin/<baseRef>` and its merge base, decision 2). Existing call sites and tests must pass unchanged. Implemented as `withCodexExecutor()`, `withDescriptionHash`, `withoutBaseRef` and `withOriginBaseRef()` (no prefix parameter: unparam rejects a parameter that always gets `origin/`; Task 3 replaced `withStoreExecutor(kind, command)` with `withCodexExecutor()` for the same reason, it reads the codex command from the config)
- [x] extract a shared text hash helper (`sha256:<hex>`) used by `planFileHash` and the description hash
- [x] add four resume prompts: plan iteration, codex review, claude evaluation, finalize. Each one says: continue where you stopped, do not repeat finished work, follow the completion rules of the original instructions exactly. The plan prompt also says: read the progress file for answers and review feedback. None may demand a signal by itself (see `TestResumeReviewPrompt_KeepsOriginalCompletionRules`)
- [x] add `roundStore.holdsStep()`: reads the record and reports whether its step is this step. A corrupt file returns false
- [x] add `sessionRound.Pending()`: false when not persistent or when the record belongs to another step. Otherwise it runs `restore()` and reports whether the round now holds a session id
- [x] add a resume-only round option: a refused resume (missing session) clears the record, logs `previous <phase> session no longer exists` and returns an error that `errors.Is(err, errSessionLost)` detects. It starts no new session. The same holds for the other path that would start a new session: when `sessionRound.run` finds that HEAD moved after a `--wait` retry (`headMoved()`), a resume-only round clears the record, logs `previous <phase> session not resumed: HEAD changed` and returns `errSessionLost`, so the phase can regenerate its input. It never starts a session with the full prompt, which a resume-only round does not have. A round with no session id to resume (a missing id after a limit) is handled the same way
- [x] write tests: store options (executor and command override, description hash, no base ref gives a match without a merge base, base ref prefix keeps `origin/<ref>` and its merge base, and a different ref gives a mismatch); `holdsStep` and `Pending` for a matching, a foreign-step, a mismatching and a corrupt record, and that a foreign record is not deleted; resume-only round with a refused resume starts no session; resume-only round with HEAD moved after a `--wait` retry returns `errSessionLost`, clears the record and starts no session; prompts do not demand a signal
- [x] run project test suite - must pass before task 2

### Task 2: Plan creation resume

**Files:**
- Modify: `pkg/processor/phase/plan_creation.go`
- Modify: `pkg/processor/phase/plan_creation_test.go`
- Modify: `cmd/ralphex.windows/main.go`
- Modify: `cmd/ralphex.windows/main_test.go` (or the file that tests `ModePlan` wiring)

- [x] in `runIteration`, build a round per iteration (`newRound`): status phase `PhasePlan`, step `stepPlanIteration`, store with description hash and no base ref, HEAD reader from `NewGitState(p.deps, p.log)`. Pass the configured `session_timeout` to the round (the same value and rule as `ReviewPhase.sessionTimeout`). `fallbackContext` builds its own deadline from this value, so a zero value would let a replacement planner session run with no timeout after a refused resume. Run it through `p.policy.Run(ctx, round.Run, ...)`. A timed-out iteration keeps its round for the retry, so the retry resumes the session also without a store; running out of iterations calls `Done()` on a kept round. The timeout value comes from the new `Config.sessionTimeout()`, which `ReviewPhase.sessionTimeout` now also uses
- [x] call `round.Done()` when the executor returns normally, before the draft or question is handled. This covers QUESTION, PLAN_DRAFT, PLAN_READY and an iteration with no signal. Also call it on a FAILED signal
- [x] keep the record on an executor error and on a canceled phase context. Check `ctx.Err()` before `Done()`, as `ReviewPhase` does. On a timeout call `round.noteTimedOut()` and retry the iteration
- [x] wire the `ModePlan` runner only: where `main.go` builds the plan-creation runner, call `SetGitChecker`, `SetSessionStore(session.NewStore(log.Path()))` and `SetBranchReader` when `req.GitSvc != nil`. Keep `--plan-review` unchanged
- [x] write tests with a real `session.Store` in `t.TempDir()`: a simulated restart (new phase object, same store) resumes the same session id with the plan resume prompt; QUESTION, PLAN_DRAFT and PLAN_READY clear the record; a death after the user answered a QUESTION gives a fresh session on the next phase (open question 7). Stop the first phase after `LogAnswer` has written the answer to the progress file and before the next executor call (for example, cancel the context from the input collector right after it returns the answer). Then start a new phase object on the same progress file and store. Check that the next executor call has no resume spec and a new session id, and that the progress file holds the answer that the fresh session reads. Also test: a changed description starts fresh; a canceled context keeps the record; a timeout then a restart resumes once; a refused resume starts the replacement session under the configured `session_timeout` (the fallback context has a deadline). Also test that the plan-review runner gets no store
- [x] run project test suite - must pass before task 3

### Task 3: External review resume

**Files:**
- Modify: `pkg/processor/phase/external_review.go`
- Modify: `pkg/processor/phase/external_review_test.go`
- Modify: `pkg/processor/runner.go`

- [x] add `Deps` and `Locator` to `ExternalReviewPhaseOpts` and pass `deps` and `locator` in `NewRunner`
- [x] codex review step: for the codex tool, build a round (phase `PhaseCodex`, step `stepCodexReview`, codex executor and command, base ref kept) and run it through the policy. The session timeout for this round is 0, because external codex review in claude mode has no session timeout. The custom tool keeps `policy.Run(ctx, custom.Run, ...)` with no round. Do not change `runExternalTool`, because the plan review phase shares it
- [x] end the codex step with `Done()` when output was returned (including empty output). On a timeout use `noteTimedOut()` and retry. Keep the record on an error or a canceled context. Check `ctx.Err()` right after the codex call and after the evaluation call, before `Done()` and before the next step starts. A canceled codex call can return partial output with no error. Without the check, the evaluation round would start, write its own record over the codex record, and a restart would then lose the codex step. On a canceled context return the context error (the break-channel path keeps its own handling) and start nothing
- [x] evaluation step: run it through a round (phase `PhaseClaudeEval`, step `evalStep(tool)`, review executor and command, base ref kept, session timeout from config). Call `Done()` when the evaluation ends (signal or none). On a timeout call `Done()` (decision 6). Keep the record on an executor error and on a canceled context
- [x] restart recovery (decision 5): at iteration 1, when the evaluation round is `Pending()`, run the evaluation with a resume-only round and handle the result with the same code as a normal evaluation (CODEX_REVIEW_DONE stops the loop, otherwise `claudeResponse` is kept). Two rules differ from a normal iteration, because the process restarted in the middle of it. First, the run counts as a run with findings: `runLoop` sets `outcome.HadFindings = true` for a pending evaluation whatever it returns, so a resumed evaluation that returns CODEX_REVIEW_DONE after earlier fixes does not let the runner skip the post-review phase. Second, the pending iteration does not call `stalemate.Update`: the snapshot would be taken after the killed session may already have edited files, so with `review_patience=1` the loop could stop before codex checked the fixes. The stalemate state starts counting from the next iteration, with a fresh snapshot taken before its codex step. On `errSessionLost` (refused resume or moved HEAD) log it and continue with the normal codex step. Move the shared tail of `runIteration` into one helper so the two paths do not diverge
- [x] write tests: a restarted process resumes the same session id for the codex review step; the same for the evaluation step, with the codex step not called and the record not deleted by it; a refused evaluation resume falls back to the codex review step; a moved HEAD for a pending evaluation also falls back to the codex review step and starts no evaluation session; a pending evaluation that returns CODEX_REVIEW_DONE still gives `HadFindings = true`; with `review_patience=1`, a pending evaluation does not end the loop through the stalemate check, and the codex step of the next iteration still runs; a canceled context during the codex call, with partial output returned, keeps the codex record and does not start the evaluation round; an evaluation timeout clears the record; a custom script run never resumes and never writes a record (the custom evaluation step does resume under `claude-eval-custom`); the codex step records executor "codex" and the codex command; a changed HEAD starts fresh; in claude mode with session timeout the codex step is not under the timeout
- [x] run project test suite - must pass before task 4

### Task 4: Finalize resume

**Files:**
- Modify: `pkg/processor/phase/finalize.go`
- Modify: `pkg/processor/phase/finalize_test.go`
- Modify: `pkg/processor/runner.go`

- [x] add `Deps`, `Locator` and `Git` to `FinalizePhaseOpts` and pass them in `NewRunner`
- [x] run the finalize session through a round (phase `PhaseFinalize`, step `stepFinalize`, review executor and command). The record keeps the rebase target as base ref: `origin/` plus the value of `Config.baseRef()` (the value that fills `{{DEFAULT_BRANCH}}` in the default `finalize.txt`, which runs `git rebase origin/{{DEFAULT_BRANCH}}`), through the base ref prefix store option of Task 1 (decision 2). The finalize phase needs the same `baseRef()` source as the prompt, so it must not build a second default. The round gets the session timeout from config
- [x] call `Done()` on every end except a canceled or expired context. Check `ctx.Err()` first and return the wrapped context error without `Done()`, so a restart can resume (same rule as the review phase)
- [x] small fix in scope: a timed-out finalize logs `finalize step timed out (non-blocking)`. Today it logs "finalize step completed". Return nil as before (best effort)
- [x] write tests: a restarted process resumes the same finalize session id; the record is cleared after success, a FAILED signal, an executor error and a timeout; a moved HEAD starts fresh; a changed `--base-ref` (so a different `origin/<ref>` rebase target) starts fresh and the old session id is not resumed; an unreadable rebase target starts fresh; a canceled context keeps the record; a disabled finalize touches no record
- [x] run project test suite - must pass before task 5

### Task 5: Verify acceptance criteria

- [x] check that tests exist for each "done when" item: restart resume for the plan creation iteration, the codex review step, the claude evaluation step and finalize, and a custom script that never resumes (`TestPlanCreationPhase_RestartResumesInterruptedSession`, `TestExternalReviewPhase_RestartResumesCodexStep`, `TestExternalReviewPhase_RestartResumesEvaluation`, `TestFinalizePhase_RestartResumesInterruptedSession`, `TestExternalReviewPhase_CustomScriptNeverResumes`)
- [x] run full test suite: `make test`
- [x] run linter: `make lint` (remove the `//nolint:unparam` comment on `newSessionRound` if the linter no longer needs it, keep it otherwise). 0 issues; Task 1 already removed the comment
- [x] run `make fmt` (no changes; `goimports` was built into a temporary folder because it was not installed)
- [x] cross-compile check: `GOOS=windows GOARCH=amd64 go build ./...`
- [x] verify test coverage of the changed files is 80% or more (main.go 84.5%, runner.go 88.4%, external_review.go 89.1%, review.go 97.9%, plan_creation.go 99.0%, round.go 99.6%, finalize.go and phase.go 100%)

### Task 6: Documentation and backlog

**Files:**
- Modify: `CLAUDE.md`
- Modify: `docs/designs/20261203-persistent-session-resume.md`
- Create: `docs/backlog/20261206-finalize-restart-after-head-moved.md`
- Create: `docs/backlog/20261206-external-eval-timeout-reruns-codex.md`
- Create: `docs/backlog/20261206-plan-written-before-crash-skips-plan-review.md`
- Modify: `docs/backlog/README.md`

- [x] in `CLAUDE.md` fix only the sentences that are now false. In "Review-round session resume" and in the "Session record store" paragraph (it says only the review phase writes and reads the record so far), the review phase is no longer the only user of the record: plan creation, external review and finalize use it too. In "Session start report" change nothing about `OnStart`: `sessionRound` still is the only code that sets it, because the new phases get their callback through the round, so keep that claim. The "Until Story 7" sentence stays. Add the Story 5 rules in short form: the step keys, the plan description hash, no base ref for plan creation and finalize, the evaluation `Pending()` order rule, the resume-only round (refused resume and moved HEAD), the evaluation timeout rule, the finalize base ref (`origin/<baseRef>`), and the rule that a pending evaluation counts as a run with findings and skips stalemate counting. The full rewrite stays with Story 6
- [x] in the design file, mark row 7 of "Open questions" as settled by this story, with the answer above
- [x] backlog item 1: finalize that died after a rebase or squash starts a fresh session because HEAD moved (decision 7), with evidence and acceptance criteria
- [x] backlog item 2: an evaluation timeout makes the next iteration run the external codex review again before the evaluation, which wastes a codex run (existing behavior, kept by decision 6)
- [x] backlog item 3: a plan file written before a crash is not found after the restart. `plan.Selector.FindRecent(startTime)` uses the start time of the new process, so a plan with an older modification time is ignored. A resumed plan session that ends with `PLAN_READY` then skips the plan review and the "Continue with plan implementation?" prompt. Write the evidence (the `FindRecent` call in `Runner` for `ModePlan` and the mtime rule) and acceptance criteria (a restarted plan run finds a plan written by the earlier process, and reviews and offers implementation as a normal run does). Use the front matter format of `docs/backlog/20261206-worktree-restart-after-crash.md`
- [x] add all three items to the Deferred list of `docs/backlog/README.md`
- [x] run project test suite - must pass

## Post-Completion

- Ask the user before the toy end-to-end test (it uses claude and codex credits). To check by hand: kill `ralphex --plan` during an iteration, and run it again with the same description. The log shows `resuming the interrupted plan session of the previous run`.
- Story 6 rewrites the user documentation (`README.md`, `llms.txt`) for all phases.
