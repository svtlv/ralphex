# Shared session round with persistence, review phases (Story 3)

## Overview

Story 3 of the epic `docs/designs/20261203-persistent-session-resume.md`. It turns `reviewRound` into a phase-neutral `sessionRound` with a step key and an optional session record store. The first review pass and each review loop use the persistent round. A restarted ralphex then resumes the interrupted review session of the previous run, when phase, step, executor, command, plan hash, branch and HEAD all match.

The round keeps every in-memory rule: HEAD moved after a limit, timed out once, missing-session fallback, `Fallback` and `FallbackTimedOut`. On its first call it reads the record. A match resumes with the phase resume prompt. A mismatch deletes the record and logs the reason. The round writes the record when the executor reports the session id (`SessionSpec.OnStart`). The phase clears the record with an explicit `Done()` call when the step finishes.

The story also removes the old `commandBaseName` copy in `pkg/executor` and uses `execx.BaseName` from Story 1 in its place (Task 5).

### Settled open questions

- Question 4 (where the phase reports "step finished"): the default is accepted. Each phase calls `Done()` on the round at the points listed in Lifecycle of the epic. For the review phase these points are listed in Task 4. The round never decides alone that a step finished, because only the phase knows whether a result is a signal it acts on, a timeout it retries, or an error exit.
- Question 5 (wording of the three log lines): as in the epic, and no session id in the log. The phase placeholder is the phase name (`review`):
  - `resuming the interrupted review session of the previous run`
  - `previous review session not resumed: <reason>` (the reason comes from `Record.Mismatch`, or `unusable record` for a discarded file; never a value or an id)
  - `previous review session no longer exists, starting a new session`
- The third line is now also logged for the in-process missing-session fallback. Today that fallback is silent, so a restart-resume that the CLI refuses and an in-process resume that the CLI refuses behave the same way.

### Decisions made in this plan

- Step keys: `first-pass` for `ReviewPhase.First`. `ReviewPhase.Loop` uses `loop` when the prefix is empty (the pre-external loop) and `loop-post-external` when a prefix is passed (the post-external loop). The loop key has no iteration number on purpose: after a restart `Loop` starts at iteration 1, and the HEAD match already separates iterations (an earlier iteration that fixed issues moved HEAD).
- A step or phase mismatch deletes the record, as the epic says. Until Story 7 (skip finished phases) lands, a restart that was interrupted in a later step runs `First` first, and that call deletes the record. Story 7 closes this gap. This is a known interaction, not a defect of this story.
- The round does not keep a plan hash or branch captured at creation. It holds a `fingerprint` function (plan hash and branch, read from the plan file and `CurrentBranch`) and calls it on the first call and again before each replacement session starts (new session after a drop, limit retry that starts a new session, missing-session fallback). A limit retry or fallback can start after the plan or the branch changed, so a stale value would write a record that a later restart wrongly matches. The record head is `startHead`, the HEAD at the start of the current session.
- `Record.Mismatch` treats two empty plan hashes or two empty branch names as a match. So `fingerprint` returns an error when a configured plan file cannot be read or when `CurrentBranch` fails. On that error the round neither resumes nor writes a record: on the first call it clears an existing record and logs the second line with the reason `plan or branch unreadable`; before a replacement session it clears the old record and runs without persistence for that session. A run with no plan file configured keeps an empty hash and still persists.
- The timeout flag is persisted: `noteTimedOut` writes the record with `timed_out=true`, and a matched record restores `timedOut`, so a restart does not grant an extra resume.
- Persistence is best effort. A failed write or clear logs one plain warning without an id and the run continues. A read error that is not a discard starts a fresh session and logs the second line with the reason `unreadable record`.
- Persistence is off when the executor cannot resume, when no store is wired, or when no git service is wired (HEAD is unknown, so no record could ever match).
- The old `commandBaseName` in `pkg/executor` is removed and `ClaudeExecutor.CanResume` calls `execx.BaseName`. `CanResume` behavior stays the same. The only difference is that `execx.BaseName` keeps bytes that are not valid UTF-8, so two command names that differ only in such bytes stay different.

## Context

- Files involved:
  - `pkg/processor/phase/round.go`, `round_test.go` (rename, persistence)
  - `pkg/processor/phase/review.go`, `review_test.go` (First and Loop use the persistent round)
  - `pkg/processor/phase/phase.go` (`Deps`, `SessionStore`, `BranchReader`, moq line)
  - `pkg/processor/phase/mocks/session_store.go` (new, generated by moq)
  - `pkg/processor/runner.go`, `runner_test.go` (`SetSessionStore`, `SetBranchReader`, review phase wiring)
  - `cmd/ralphex.windows/main.go` (builds the store from `log.Path()` in `createRunner`)
  - `pkg/executor/executor.go`, `executor_test.go` (remove `commandBaseName`, use `execx.BaseName`)
  - `pkg/execx/execx.go`, `execx_test.go` (read only: `BaseName` and its tests)
  - `pkg/session/session.go` (read only: `Store`, `Record`, `State`, `Mismatch`, `CommandName`)
  - `CLAUDE.md` (stale statements, see Task 7)
- Related patterns: consumer-side interfaces with moq mocks in `mocks/`; late-bound deps through `phase.Deps` and `Runner.Set*` setters; table-driven tests with testify; tests use `t.TempDir()` for the store; lowercase comments.
- Dependencies: Story 1 (`pkg/session`, `execx.BaseName`) and Story 2 (`OnStart`) are merged. No new external dependencies.

## Development Approach

- **Testing approach**: Regular (code first, then tests), one task at a time
- Complete each task fully before moving to the next
- Keep the in-memory behavior of the round identical when no store is wired: the existing round and review tests must pass unchanged apart from the rename
- Call HEAD readers only on the persistence path, so existing `headSequence` based tests keep their order of HEAD reads
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**
- Side findings: fix a small issue inside this scope now; record any other real issue as one file in `docs/backlog/` and do not fix it here

## Implementation Steps

### Task 1: Rename reviewRound to sessionRound

**Files:**
- Modify: `pkg/processor/phase/round.go`
- Modify: `pkg/processor/phase/round_test.go`
- Modify: `pkg/processor/phase/review.go`
- Modify: `pkg/processor/phase/review_test.go`

- [x] rename `reviewRound` to `sessionRound` and `newReviewRound` to `newSessionRound`; keep the file name `round.go` and update the doc comments so they describe a phase-neutral round (one step, one session)
- [x] replace the package constant use of `resumeRoundPrompt` in the round with a `resumePrompt` field set by the constructor; rename the constant to `resumeReviewPrompt` and pass it from `ReviewPhase`
- [x] rename the tests (`TestReviewRound_*` to `TestSessionRound_*`) and update the constructor calls; no behavior change
- [x] run `go test ./pkg/processor/...` - must pass before task 2

### Task 2: Persistence inside sessionRound

**Files:**
- Modify: `pkg/processor/phase/round.go`
- Modify: `pkg/processor/phase/phase.go`
- Create: `pkg/processor/phase/mocks/session_store.go` (moq, via `go generate`)
- Modify: `pkg/processor/phase/round_test.go`

- [x] in `phase.go` add the consumer-side interface `SessionStore` (`Read() (session.Record, bool, error)`, `Write(session.Record) error`, `Clear() error`) with a `//go:generate moq` line; `*session.Store` satisfies it
- [x] give `sessionRound` its own `logger` and `phaseName` fields, set by the constructor and not stored in `roundStore`, so the third log line (missing-session fallback) is logged also when no store is set
- [x] in `round.go` add an optional `roundStore` value: store, step, executor name, command identity, plan file and a `fingerprint func() (planHash, branch string, err error)`. A nil value means no persistence. Add a constructor option or setter on `sessionRound` for it
- [x] first call (once per round, only when a session executor can resume and a store is set): set `startHead` from the HEAD reader when it is still empty, then `Read()`. No record: start fresh. `ErrDiscarded` or another read error: log the second line (`unusable record` or `unreadable record`) and start fresh. A record: call `fingerprint`; on an error treat it as a mismatch with the reason `plan or branch unreadable`. Otherwise build `session.State` and call `Record.Mismatch`. A mismatch: `Clear()`, log the second line with the reason, start fresh. A match: log the first line, set `id` and `timedOut` from the record, and continue through the existing resume branch with the phase resume prompt
- [x] write the record from `OnStart`: build the record template (version is set by the store, `Started` is now, head is `startHead`, `timed_out` is the current flag, plan hash and branch from a fresh `fingerprint` call; on a `fingerprint` error clear the old record and build no template, so that session runs without persistence) on the caller goroutine before `RunSession`, and let the callback only add the id and call `Write`. In `runNew`, reset `timedOut` to false before the template is built, not after `RunSession` returns, so a replacement session writes `timed_out=false` and gets its own timeout allowance. The codex callback runs on the stderr reader goroutine, so it must not read round fields. Pass `OnStart` in the spec of every `RunSession` call of the round (new session, resume, fallback session)
- [x] `noteTimedOut` rewrites the record with the new flag; when it drops the session after the second timeout it clears the record
- [x] add `Done()`: clears the record and forgets the id when a store and a resumable executor exist; a no-op otherwise; a clear error logs one warning without an id
- [x] the missing-session fallback first clears the record of the refused session (a codex fallback without a banner id never calls `OnStart`, so the refused id would stay on disk), then logs the third line (also without a store); the fallback session's `OnStart` writes the new id, so a refused resume falls back once and persists the new id
- [x] update `scriptedSessions` in `round_test.go` so the mock calls `spec.OnStart` like the real executors (claude: with `spec.ID` when set; codex: with the result id); use UUID-form ids in persistence tests
- [x] write table-driven tests with a real `session.Store` in `t.TempDir()`: first call writes a record on `OnStart`; a new round with the same file resumes the same id with the resume prompt and logs the first line; each mismatch field (phase, step, executor, command, plan hash, branch, HEAD, unknown HEAD) deletes the record, logs the reason and starts fresh; a corrupt file is discarded and logged; a refused resume (`No conversation found`) falls back once, logs the third line and writes the new id; `timed_out` survives a round drop and a second timeout clears the record; `Done()` clears; codex style id from `OnStart` is written; a replacement session after a timeout writes `timed_out=false`; a fallback whose session never calls `OnStart` leaves no record of the refused id; the plan hash and branch are read again before a replacement session (a changed plan or branch between a limit and its retry is written, not the old value); an unreadable plan or a failing branch read blocks resume and clears the record; no store keeps today's behavior; store write, read and clear failures use the generated mock and only warn
- [x] run `go test ./pkg/processor/...` - must pass before task 3

### Task 3: Wire the store and branch reader through Deps

**Files:**
- Modify: `pkg/processor/phase/phase.go`
- Modify: `pkg/processor/phase/review.go` (`ReviewPhaseOpts` fields only; the round use is Task 4)
- Modify: `pkg/processor/runner.go`
- Modify: `pkg/processor/runner_test.go`
- Modify: `cmd/ralphex.windows/main.go`

- [x] add `Sessions SessionStore` and `Branch BranchReader` to `phase.Deps`; `BranchReader` is a consumer-side interface with `CurrentBranch() (string, error)` (`*git.Service` satisfies it, so `GitChecker` and its mock stay unchanged)
- [x] add `Runner.SetSessionStore(phase.SessionStore)` and `Runner.SetBranchReader(phase.BranchReader)` beside `SetGitChecker`, with the same nil-deps guard
- [x] add a helper in `pkg/processor/phase` that builds the `roundStore` for a phase: it returns nil when `Deps`, the store or the branch reader is missing; its `fingerprint` function computes the plan hash as `sha256:<hex>` of the plan file read through the `Locator` path (an empty path gives an empty hash; a configured path that cannot be read returns an error) and reads the branch (a `CurrentBranch` error is returned as an error); the helper takes the command identity from `session.CommandName(AppConfig.ClaudeCommand or CodexCommand, executor name)`
- [x] add `Deps` and `Locator` fields to `ReviewPhaseOpts` in `review.go` and pass both from `NewWithExecutors` in `runner.go`, the function that calls `NewReviewPhase` (`processor.New` reaches it through `NewWithExecutors`); the late-bound setters keep working because the phase shares the `Deps` pointer. This stays in Task 3 so the Task 3 tests can build
- [x] in `createRunner` in `main.go`, inside the existing `if req.GitSvc != nil` block, call `r.SetSessionStore(session.NewStore(log.Path()))` and `r.SetBranchReader(req.GitSvc)`; the progress flock is already held by the run, so the store needs no locking
- [x] tests: `Runner.SetSessionStore` and `SetBranchReader` store into deps (like `TestRunner_SetRepoState_StoresInDeps`); the helper returns nil without a store and builds the expected hash, branch and command identity otherwise (table-driven, including an empty plan path that gives an empty hash, a configured but missing plan file and a failing `CurrentBranch` that both make `fingerprint` return an error, and a wrapper command path); `NewWithExecutors` passes `Deps` and `Locator` to the review phase
- [x] run `go test ./pkg/... ./cmd/...` - must pass before task 4

### Task 4: ReviewPhase First and Loop use the persistent round

**Files:**
- Modify: `pkg/processor/phase/review.go`
- Modify: `pkg/processor/phase/review_test.go`
- Modify: `pkg/processor/phase/task_test.go` (the `newTestRunner` helper passes `Deps` and `Locator` to the review phase)

- [x] `newRound(ctx, step)` creates the round with `resumeReviewPrompt`, the store option from the helper, and the HEAD reader as today; `First` uses step `first-pass`, `Loop` uses `loop` or `loop-post-external` by prefix
- [x] `Loop` keeps its round logic and sets `round.startHead` as today; `Done()` is called wherever a round ends: FAILED signal, review-done signal, iteration end without a timeout, a round dropped because HEAD moved or is unknown, and the iteration limit (when `Loop` runs out of iterations and returns success, call `Done()` before the return, because a timeout on the final iteration keeps the round and would leave the record behind). It is not called when the round is kept after a timeout, on an executor error return, on context cancel, or when an interrupted sleep returns
- [x] `First` calls `Done()` after a normal end, a missing signal warning, a FAILED signal, and a claude session timeout that continues; it does not call `Done()` on an executor error return or on the codex timeout error, so a restart can resume. Before `First` returns the codex timeout error it calls `round.noteTimedOut()`, so the record holds `timed_out=true`; without it each restart could resume the same timed-out session again, and with it a restart resumes once and then drops the session
- [x] write the restart tests with a real store in `t.TempDir()` and a new phase object per simulated process: (a) `First` with an executor error leaves the record; a second phase with the same record file resumes the same session id with `resumeReviewPrompt`; the record is cleared after a normal end; (b) the same for a `Loop` iteration (scripted timeout or error, then a new phase); (c) a changed branch starts fresh; (d) a changed HEAD starts fresh; (e) a changed plan hash starts fresh; (f) a refused resume falls back once with the full prompt and writes the new id; (g) a `First` that timed out in claude mode and continues clears the record, so `Loop` logs no mismatch line; (h) the pre-external and post-external loops use different step keys; (i) a wrapper executor (cannot resume) never reads or writes a record; (j) a codex timeout error from `First` leaves a record with `timed_out=true`, and the second phase resumes once, times out again and clears the record; (k) a `Loop` that reaches its iteration limit after a timeout on the final iteration leaves no record
- [x] check the existing `TestReviewPhase_*` tests still pass without a store
- [x] run `go test ./pkg/processor/...` - must pass before task 5

### Task 5: Use execx.BaseName in pkg/executor

**Files:**
- Modify: `pkg/executor/executor.go`
- Modify: `pkg/executor/executor_test.go`

- [x] in `ClaudeExecutor.CanResume` (`pkg/executor/executor.go`), replace `commandBaseName(e.Command)` with `execx.BaseName(e.Command)`; the package already imports `pkg/execx`
- [x] delete `commandBaseName` from `pkg/executor/executor.go`; check with `grep -rn commandBaseName pkg cmd --include='*.go'` that no caller is left, and remove any import that is now unused
- [x] delete `TestCommandBaseName` from `pkg/executor/executor_test.go`: every case of it is already in `TestBaseName` in `pkg/execx/execx_test.go`, which also covers the invalid-byte cases
- [x] extend the `CanResume` test table in `executor_test.go` with cases that keep the behavior: `Claude.EXE`, `C:\bin\claude.cmd`, `agrouter` with `exec claude` args, a wrapper such as `codex-as-claude.sh` (false), and a name with a byte that is not valid UTF-8 (false, and different from `claude`)
- [x] run `go test ./pkg/executor/...` - must pass before task 6

### Task 6: Verify acceptance criteria

- [x] run `make test` and check that all tests pass
- [x] run `make lint` and fix all findings
- [x] run `make fmt` and check that no file changes (`goimports` is not installed here, so `make fmt` stops after `gofmt`; `gofmt -s -l` and `golangci-lint fmt --enable=goimports --diff` both print nothing)
- [x] run `GOOS=windows GOARCH=amd64 go build ./...`
- [x] verify coverage of `pkg/processor/phase` and `pkg/session` stays at 80% or higher (phase 95.2%, session 95.6%)
- [x] check that a test drops the round between two calls with the same record file for `First` and for a `Loop` iteration, that a changed branch or HEAD starts fresh, and that a refused resume falls back once and writes the new id (`TestReviewPhase_RestartResumesInterruptedSession`, `TestReviewPhase_RestartMismatchStartsFresh`, `TestReviewPhase_RestartRefusedResumeFallsBackOnce`)
- [x] check that `commandBaseName` no longer exists in any Go source file: `grep -rn commandBaseName pkg cmd --include='*.go'` must print nothing (completed plans in `docs/plans/completed/` are immutable and still contain the name; do not edit them)

### Task 7: Update documentation

**Files:**
- Modify: `CLAUDE.md`

- [x] in the "Review-round session resume" pattern of `CLAUDE.md`, replace the statements that are now false: the id is no longer memory only for review rounds (the record file holds it), the missing-session fallback is no longer silent (it logs the third line), `reviewRound` is now `sessionRound`; describe the step keys (`first-pass`, `loop`, `loop-post-external`) and the `Done()` points in two or three sentences
- [x] in the "Session record store" and "Session start report" patterns, replace "No phase writes or reads the record yet" and "No phase sets `OnStart` yet" with the review phase fact
- [x] in the "Session record store" pattern, remove the sentence that says `pkg/executor` keeps its own `commandBaseName` copy until Story 3 switches it to `execx.BaseName`; the switch is done
- [x] leave the full rewrite for all phases, `llms.txt` and `README.md` to Story 6; do not touch `CHANGELOG`
- [x] run `make test` once more after the edit

## Post-Completion

- Ask the user before running the toy end-to-end test (`./scripts/internal/prep-toy-test.sh`): kill ralphex during the first review pass, start it again on the same branch and check that the progress log shows `resuming the interrupted review session of the previous run` without any session id. It consumes claude/codex credits, so run it only after explicit approval.
- Story 7 (skip finished phases) removes the known case where a restart runs `First` and deletes the record of a later step.
