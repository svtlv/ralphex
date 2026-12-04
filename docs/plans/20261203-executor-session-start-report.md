# Executor session start report

## Overview

This plan is Story 2 of the epic `docs/designs/20261203-persistent-session-resume.md`.

- `SessionSpec` gets an optional `OnStart(id)` report. An executor sends the session id as soon as it knows it.
- `CodexExecutor.CanResume` returns true for every `codex_command`. A resume passes `exec <options> resume <id> -`, as today.

No phase sets `OnStart` in this story. Story 3 uses it to write the session record.

The main change that a user can see: under the codex executor, a `codex_command` wrapper now resumes a review round in the same process. The review also added two output fixes in `startRolloutTail`: a very short codex run keeps its output, and a new session started instead of a resume is read from its start.

## Context

- Files involved:
  - `pkg/executor/executor.go`: `SessionSpec`, `ClaudeExecutor.runClaude`
  - `pkg/executor/codex.go`: `CanResume`, `runCodex`, `stderrStreamOpts`, `processStderr`
  - `pkg/executor/executor_test.go`, `pkg/executor/codex_test.go`, `pkg/processor/phase/round_test.go`
  - `pkg/config/defaults/config`: `codex_command` comment
  - `pkg/processor/phase/phase.go`: comment on `SessionExecutor`
  - `CLAUDE.md`, `llms.txt`, `README.md`, `docs/custom-providers.md`, `docs/backlog/session-ids-lost-on-process-restart.md`
  - `docs/backlog/20261203-codex-rollout-ignores-codex-home.md` (new item), `docs/backlog/README.md`
- Related patterns: table-driven tests with testify, `mocks.CommandRunnerMock` for claude, `mockCodexRunner` for codex, `stderrStreamOpts` for per-run stderr inputs.
- Dependencies: none. Story 1 runs in parallel and this plan does not need it.
- `buildArgs` already puts `resume <id> -` after all options. It needs no change.
- Accepted risk (user decision in the epic): ralphex does not check that a codex wrapper forwards the resume arguments. A wrapper that drops them starts a new session that gets only the short resume prompt.

## Decisions

Open question 3 of the epic (form of the start report): use the proposed default. The report is a callback field on `SessionSpec`: `OnStart func(id string)`. A nil value means no report. The executor calls it at most once per run.

| Executor and case | Report |
|---|---|
| claude, `spec.ID` set (new session or resume) | `spec.ID`, on the caller goroutine, before the process starts. It also occurs when the start then fails. |
| claude, `spec.ID` empty | none |
| codex, trusted banner id (fresh run or resume) | the banner id, from the stderr reader goroutine, while the process runs |
| codex, no banner id (also a resume that prints none) | none |
| codex, untrusted banner (line break in the working directory) | none |
| codex, process start error | none |

- A codex fresh run has an empty `spec.ID` and still reports, because codex assigns the id.
- The call returns before `RunSession` returns.
- The callback must return quickly. A slow codex callback stops the stderr reader.
- A claude report for a process that never starts is safe. A later resume of that id gets "missing session", and the existing fallback handles it.

## Development Approach

- **Testing approach**: Regular (code first, then tests)
- Complete each task fully before moving to the next
- Do not change `pkg/processor` behavior. Story 3 wires `OnStart`.
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**

## Implementation Steps

### Task 1: Add the start report to SessionSpec and to the claude executor

**Files:**
- Modify: `pkg/executor/executor.go`
- Modify: `pkg/executor/executor_test.go`

- [x] add the field `OnStart func(id string)` to `SessionSpec`; document the contract from the Decisions section in its comment, and correct the "zero value" comment (a codex fresh run reports with an empty `ID`)
- [x] in `runClaude`, call `spec.OnStart(spec.ID)` when both are set, before the idle timer starts and before the runner starts the process
- [x] add table-driven tests that record the order of events from `OnStart` and from the runner mock: new session and resume give "report" then "start"; an empty `ID` gives no report; a start error still gives one report
- [x] run `go test ./pkg/...` - must pass before task 2

### Task 2: Report the codex banner id during the run

**Files:**
- Modify: `pkg/executor/codex.go`
- Modify: `pkg/executor/codex_test.go`

- [x] in `runCodex`, move the `workdirHasLineBreak` call before `runner.Run`, so the banner trust decision comes before the child starts, as `CLAUDE.md` specifies
- [x] add an `onStart` field to `stderrStreamOpts` and set it from `spec.OnStart` in `runCodex`
- [x] in `processStderr`, call it in the trusted banner branch only, after `sendSessionID`; the existing `sessionIDSent` guard keeps it to one call; if the linter reports high complexity, move the banner handling into a `CodexExecutor` method
- [x] update the `RunSession` comment to describe the report
- [x] update the `CodexExecutor.NewSessionID` comment: the caller learns the id from `SessionSpec.OnStart` during the run, and from `Result.SessionID` after the run
- [x] add a test with `io.Pipe` streams: the fake process writes the banner and then waits for the report before it closes its output, with a time limit so a missing report fails the test and does not hang it; assert one call with the banner id before `wait` runs
- [x] add table-driven tests: fresh run and resume report the banner id; two banner lines give one call with the first id; no banner, a resume without a banner, a `workdir:` line that contains `session id: <uuid>`, and a start error give no call
- [x] extend `TestCodexExecutor_processStderr_untrustedBannerSendsNoID` and `TestCodexExecutor_RunSession_workdirWithLineBreak` to assert that an untrusted banner gives no call
- [x] run `go test ./pkg/...` - must pass before task 3

### Task 3: Let every codex command resume

**Files:**
- Modify: `pkg/executor/codex.go`
- Modify: `pkg/executor/codex_test.go`
- Modify: `pkg/processor/phase/phase.go`

- [x] make `CodexExecutor.CanResume` return true; its comment states that a `codex_command` wrapper must forward `exec <options> resume <id> -` to codex
- [x] correct the `SessionExecutor` comment in `phase.go`, which names wrapper scripts as executors that cannot resume
- [x] change `TestCodexExecutor_CanResume`: every case expects true, including `codex-agrouter.sh`, `codex-as-claude.sh`, `agrouter` and `my-codex`
- [x] add a table-driven test: with a wrapper command, a resume run calls that command, the argv starts with `exec` and ends with `resume <id> -`
- [x] run `go test ./pkg/...` - must pass before task 4

### Task 4: Verify acceptance criteria

- [x] confirm that tests show: the claude report comes before the process starts; the codex report comes during the run with the banner id and never for an untrusted banner; a codex wrapper command gets `resume <id> -` on a resume
- [x] run `make fmt`
- [x] run `make test` - all tests must pass
- [x] run `make lint` - fix all issues
- [x] run `GOOS=windows GOARCH=amd64 go build ./...`
- [x] verify that coverage of the new code is 80% or more

### Task 5: Update documentation

**Files:**
- Modify: `CLAUDE.md`
- Modify: `llms.txt`
- Modify: `README.md`
- Modify: `docs/custom-providers.md`
- Modify: `docs/backlog/session-ids-lost-on-process-restart.md`

- [x] `CLAUDE.md`, "Review-round session resume": correct the sentence that limits resume to the real CLIs; codex resumes with every `codex_command` (the wrapper forwards the arguments); claude resume rules do not change
- [x] `llms.txt` and `README.md` (Transient retry) and `docs/custom-providers.md` (Timeout / stuck): correct the sentence that limits resume to the real `claude` and `codex` CLIs; keep the edits to these sentences, because Story 6 rewrites the sections
- [x] `docs/backlog/session-ids-lost-on-process-restart.md`: correct the sentence that says `CodexExecutor.CanResume` is false for wrapper scripts
- [x] run `go test ./...` - must pass

## Changes from code review

- `startRolloutTail` reads a session id that is still in the queue after cancel, so a very short run keeps its output.
- The resume offset applies only when the banner id is equal to the resumed id.
- The `codex_command` comment in the embedded config gives the wrapper rule.
- A new backlog item records that the rollout lookup ignores `CODEX_HOME`.

## Post-Completion

- Ask the user before an end-to-end run with the toy project. It uses claude and codex credits.
- The epic names `docs/backlog/20261203-restart-repeats-finished-phases.md`. This branch does not contain that file. Commit `85ff478` on `epic/persistent-session-resume` adds it.
- Do not change `CHANGELOG.md` or the epic state table in `docs/designs/`.
