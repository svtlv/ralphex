# Plan creation continues where it stopped

## Overview

This is Story 1 of the epic `docs/designs/20261207-native-design-step.md`.

- After an answer or draft feedback, plan creation continues the same model session with a short prompt.
- A plan state file keeps the open question, the open draft or the written plan.
- A restart shows the saved question or draft with no model session.
- A restart finds the plan that the earlier process wrote, and offers the plan review.
- `make_plan.txt` uses the last `DRAFT REVIEW` line as the current decision.

```
 session ──► QUESTION or PLAN_DRAFT ──► save state ──► ask user
    ▲                                  (record stays)      │
    │         record matches: same session + answer        │
    └──────────────────────────────────────────────────────┘
              no match or refused: new session + full prompt
```

**Note:** the session record is the guard of the continuation. The state file only keeps what the user must see again.

## Open questions, settled

| # | Question | Answer |
|---|---|---|
| 1 | Where does the saved question, draft or file path go | `plan-state-<stem>.json` beside `session-<stem>.json`. Version 1, mode 0600, temp file and rename. No session id. The session record stays at version 1. |
| 2 | How is a plan found when the process died before `PLAN_READY` | The state file keeps the first start time of this plan creation. `FindRecent` uses it. |
| 3 | Does the answer also stay in the progress file | Yes, as today. A new session after a refused continuation needs it. |

## Context

- Files involved:
  - `pkg/session/` (new `plan_state.go`, `session.go`, `phases.go`, `session_test.go`)
  - `pkg/progress/progress.go` (`clearCompletedRunFiles`)
  - `pkg/processor/phase/` (`round.go`, `plan_creation.go`, new `plan_state.go`, `phase.go`, `mocks/`)
  - `pkg/processor/runner.go`, `pkg/plan/plan.go`, `cmd/ralphex.windows/main.go`
  - `pkg/config/defaults/prompts/make_plan.txt`
  - `CLAUDE.md`, `llms.txt`, `README.md`, `docs/backlog/`
- Related patterns: `session.Store` and `session.PhasesStore` (file stores), `sessionRound` (resume and match rules), late-bound `phase.Deps`
- Dependencies: none

## Technical Details

### Session continuation

- A question or a draft no longer calls `round.Done()`. The session record stays on disk while the user answers.
- The next iteration builds a new round with a continuation prompt. `restore()` applies `Record.Mismatch` to the record. The same path serves one process and a restart.
- A mismatch, a refused resume and a wrapper that cannot resume start a new session with the full prompt, as today.
- A round with no store or no git keeps no record, so it starts a new session, as today.

| End of an iteration | Session record | State file |
|---|---|---|
| QUESTION or PLAN_DRAFT | keep | save the question or draft |
| Answer, accept, revise | keep | remove the question or draft |
| `PLAN_READY` | delete | save the plan file name |
| Reject, `TASK_FAILED` signal | delete | delete |
| No signal | delete | no change |
| Timeout, executor error, canceled context, input error | keep (as today) | no change |
| Maximum iterations | delete | no change |

### State file

```go
type PlanState struct {
	Version  int       `json:"version"`
	TaskHash string    `json:"task_hash"` // sha256 of the plan description
	Started  time.Time `json:"started"`   // first start of this plan creation
	Question string    `json:"question,omitempty"`
	Options  []string  `json:"options,omitempty"`
	Draft    string    `json:"draft,omitempty"`
	PlanFile string    `json:"plan_file,omitempty"` // base name only
}
```

- At most one of question, draft and plan file is set.
- A state with another task hash is ignored and replaced.
- The plan file is a base name. ralphex resolves it only inside the plans directory, so the file cannot select another path.
- A saved plan file that no longer exists resets the state, and plan creation runs again.
- Persistence is best effort: a failure logs a warning and the run continues.
- `--plan-review` keeps no state file.

### Known limits

- A crash between the plan write and `PLAN_READY` makes ralphex select the newest plan after the first start time. A newer plan of another task can win. Task 6 records this in the backlog.

## Development Approach

- **Testing approach**: Regular (code first, then tests)
- Complete each task fully before moving to the next
- Table-driven tests with testify, mocks with moq, `t.TempDir()` for all files
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**

## Implementation Steps

### Task 1: Plan state store

**Files:**
- Create: `pkg/session/plan_state.go`, `pkg/session/plan_state_test.go`
- Modify: `pkg/session/session.go`, `pkg/session/phases.go`, `pkg/session/session_test.go`
- Modify: `pkg/progress/progress.go`, `pkg/progress/progress_test.go`

- [x] move the temp-file-and-rename write of `Store` and `PhasesStore` into one shared helper, and keep their error texts
- [x] add `PlanState`, `PlanStateStore` (`Read`, `Write`, `Clear`) and the path `plan-state-<stem>.json` through `siblingPath`
- [x] make `Read` delete an unusable file and return `ErrDiscarded` (bad JSON, unknown key or version, empty task hash, zero start time, two open items, question without options, plan file that is not a base name)
- [x] delete the plan state file in `clearCompletedRunFiles`; a failed delete withdraws the new archive, as for the session record
- [x] remove the 5 second time check from `TestHasDuplicateKey_ManyKeys`; keep both result checks and say in a comment that a quadratic regression hits the `go test` timeout
- [x] write tests for round trip, file mode, leftover temp file, each invalid content class and the archive cleanup
- [x] run `make test` - must pass before task 2

### Task 2: Continuation prompt in the session round

**Files:**
- Modify: `pkg/processor/phase/round.go`, `pkg/processor/phase/round_test.go`

- [x] add the option `withContinuation(prompt)`: a resume sends this prompt in place of the resume prompt; an empty value changes nothing
- [x] on a matched record with a continuation, log `continuing the <phase> session` and reset the timeout flag, because a new user turn gets its own allowance
- [x] drop the continuation prompt when the round starts a new session, so a later retry of that session sends the normal resume prompt
- [x] add the three plan prompts (answer with question and answer text, draft accepted, draft revision with feedback); each ends with `resumeCompletionRules`
- [x] write tests for resume, mismatch, refused resume then timeout retry, rate-limit retry, and extend `TestResumePrompts_KeepOriginalCompletionRules`
- [x] run `make test` - must pass before task 3

### Task 3: Plan creation continues the same session

**Files:**
- Modify: `pkg/processor/phase/plan_creation.go`, `pkg/processor/phase/plan_creation_test.go`

- [x] split question and draft handling into a parse step and an ask step; the ask step returns the continuation prompt
- [x] keep the session record after a question or a draft, and pass the continuation prompt to the round of the next iteration
- [x] delete the record after a reject, a `TASK_FAILED` signal, no signal, `PLAN_READY` and the maximum iterations; keep the revision feedback in the full prompt as today
- [x] replace `TestPlanCreationPhase_DeathAfterAnswerStartsFresh` and update `TestPlanCreationPhase_IterationEndsClearTheRecord`
- [x] write tests: an answer, a revision and an accept continue the same session id; a moved HEAD, a refused resume and a non-resumable executor start a new session with the full prompt
- [x] run `make test` - must pass before task 4

### Task 4: Restart from the state file

**Files:**
- Create: `pkg/processor/phase/plan_state.go`, `pkg/processor/phase/plan_state_test.go`
- Modify: `pkg/processor/phase/plan_creation.go`, `pkg/processor/phase/phase.go`, `pkg/processor/phase/mocks/`
- Modify: `pkg/plan/plan.go`, `pkg/plan/plan_test.go`
- Modify: `pkg/processor/runner.go`, `pkg/processor/runner_test.go`
- Modify: `cmd/ralphex.windows/main.go`, `cmd/ralphex.windows/main_test.go`

- [x] add the `PlanStateStore` interface and `Deps.PlanState`, and a helper that loads, updates and clears the state (nil store keeps it in memory)
- [x] save the question or draft before ralphex asks the user, and remove it after the answer is in the progress file
- [x] at the start of `Run`, show a saved question or draft with no executor call, then continue with the continuation prompt
- [x] add `Find(name)` to `plan.Selector` and `PlanFinder`: it returns the plan with this base name in the plans directory, or an empty string; regenerate the mock
- [x] move the plan file lookup into the phase: `FindRecent(state.Started)` after `PLAN_READY`, save the name, expose `PlanFile()`; a saved plan that exists skips creation and logs `plan already written by the previous run: <path>`
- [x] make `Runner.runPlan` use `PlanFile()`, add `Runner.SetPlanStateStore` and `Runner.PlanFile()`; in `runPlanMode` wire the store and remove the second `FindRecent` call
- [x] write tests: a restart shows a saved question and a saved draft with no executor call; a state of another task is ignored; a plan written before a crash (before and after `PLAN_READY`) reaches the plan review and then `Continue with plan implementation?`
- [x] run `make test` - must pass before task 5

### Task 5: Draft decision rule in the plan prompt

**Files:**
- Modify: `pkg/config/defaults/prompts/make_plan.txt`
- Modify: `pkg/config/prompts_test.go`
- Delete: `docs/backlog/plan-prompt-revise-then-accept-ambiguous.md`, `docs/backlog/20261206-plan-written-before-crash-skips-plan-review.md`
- Modify: `docs/backlog/README.md`

- [x] state in `make_plan.txt` that the last `DRAFT REVIEW` line is the current decision, and use this wording in the accept, revise, reject and Step 4 rules
- [x] state that a reject with a `--- restarted at` line after it belongs to an earlier run and is ignored, so a new attempt of a rejected task does not fail at once
- [x] delete the two fixed backlog items and their lines in `docs/backlog/README.md`
- [x] write a test that the embedded plan prompt holds both rules
- [x] run `make test` - must pass before task 6

### Task 6: Verify acceptance criteria

**Files:**
- Create: `docs/backlog/20261207-plan-restart-can-select-another-plan.md`
- Create: `docs/backlog/20261207-plan-progress-name-collision.md`
- Modify: `docs/backlog/README.md`

- [x] record the known limit of the plan lookup as a backlog item
- [x] record as a backlog item that two plan descriptions with the same first 50 characters share one progress file and its answers
- [x] run `make test` and `make lint`, and fix all failures
- [x] run `GOOS=windows GOARCH=amd64 go build ./...`
- [x] verify that coverage of the changed packages is 80% or more

### Task 7: Update documentation

**Files:**
- Modify: `CLAUDE.md`, `llms.txt`, `README.md`

- [x] `CLAUDE.md`: update the plan creation rules and the session resume bullets (record kept across questions and drafts, continuation prompt, state file, plan lookup, archive cleanup)
- [x] `llms.txt` and `README.md`: describe that one session continues after answers, that a restart shows the saved question or draft, and that a written plan goes to the plan review
- [x] correct the text that says the session record is the only thing that survives a restart
- [x] run `make test` - documentation changes must not break tests

## Post-Completion

- The toy project end-to-end test needs your approval, because it uses claude or codex credits.
- A real run of `--plan` with claude and with codex confirms that a resumed session accepts the continuation prompt.
