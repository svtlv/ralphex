# Design mode: --design writes an epic

## Overview

`ralphex --design="<task>"` writes an epic to `docs/designs/<YYYYMMDD>-<slug>.md`. This is story 3 of `docs/designs/20261207-native-design-step.md`.

The design run uses the plan creation phase with a second kind. It keeps the questions, the draft menu, the session continuation and the restart rules of story 1. ralphex checks each draft and writes the accepted file itself. At the end it can start the first story in the same process.

```
 --design="<task>"
      │
      ▼
 question ◄──► user (one session continues)
      │
      ▼
 draft ─► check ── problems (max 2 times) ──► back to the session
              │
              ▼
          user: Accept / Revise / Interactive review / Reject
              │ Accept
              ▼
 ralphex writes docs/designs/<YYYYMMDD>-<slug>.md
              │
              ▼
 "Start the first story now?" ── Start now ──► --story path
              │
              └── Stop here ──► end with success
```

**Note:** the model session never writes the epic. ralphex checks the draft before the user sees it. The design review comes in story 4.

## Context

- Files involved:
  - `pkg/design/epic.go`, `pkg/design/check.go` (parser and check from story 2), new `pkg/design/store.go`
  - `pkg/config/config.go`, `values.go`, `prompts.go`, `defaults.go`, `defaults/config`, new `defaults/prompts/make_design.txt`
  - `pkg/processor/prompt_builder.go`, `pkg/processor/runner.go`
  - `pkg/processor/phase/plan_creation.go`, `plan_state.go`, `round.go`, `phase.go`, new `plan_kind.go`
  - `pkg/input/input.go`, `pkg/progress/progress.go`, `pkg/session/plan_state.go`
  - `pkg/web/session.go`, `session_progress.go`, `server.go`
  - `cmd/ralphex.windows/main.go`
- Related patterns:
  - `runPlanMode` and `runStoryMode` in `main.go`
  - `planState` and `sessionRound` for restart and session continuation
  - The local, global and embedded prompt fallback in `pkg/config/prompts.go`
  - The epic template in the autopilot file `autopilot-design/references/design-format.md`
  - The test fixtures `setupStoryFixture`, `fakePlanner` and `stubReviewerAnswer` in `main_test.go`
- Dependencies: no new external dependencies.

## Settled open questions

| # | Question | Answer |
|---|---|---|
| 6 | New signals for the design draft | None. The design uses QUESTION, PLAN_DRAFT and TASK_FAILED. The design kind ignores PLAN_READY. |
| 7 | How many times ralphex sends check problems back | Two times for each draft that the user sees. Then ralphex shows the draft and lists the problems. The last iteration never sends back. |
| 8 | An epic with the same slug exists | ralphex adds a number (`-2`, `-3`). It looks in `docs/designs/` and `docs/designs/completed/`, and ignores the date prefix. |
| 9 | Is the designs folder an option | No. It is `design.Dir` (`docs/designs`). |
| 10 | Do the CLI flags apply to the story that the design starts | Yes, all except `--design` and `--design-model`. The story plan uses `plan_model`. |

## Other decisions

- The written file is the accepted draft plus one final newline.
- If a file with the same slug in `docs/designs/` has the same content, ralphex uses that file. A crash after the write then makes no second epic.
- The user can accept a draft that still has problems. ralphex writes it, prints the problems and does not ask to start a story. The run ends with success.
- The plan state keeps the pending revision (feedback, check problems and previous draft) until a draft reaches the user.
- A session that cannot continue gets the full prompt, the feedback, the problems and the previous draft.
- The progress file is `.ralphex/progress/progress-design-<task>.txt`.

## Development Approach

- **Testing approach**: Regular (code first, then tests).
- Complete each task fully before you start the next task.
- Use table-driven tests with testify. Tests use `t.TempDir()` only.
- **CRITICAL: every task MUST include new or updated tests.**
- **CRITICAL: all tests must pass before you start the next task.**

## Implementation Steps

### Task 1: Epic store and proposed story in pkg/design

**Files:**
- Create: `pkg/design/store.go`, `pkg/design/store_test.go`
- Modify: `pkg/design/epic.go`, `pkg/design/epic_test.go`

- [x] add a slug function for the epic title: only `a-z`, `0-9` and `-`, repeated `-` collapsed, at most 60 characters, `design` when the result is empty
- [x] add `Store` with `Write(draft)`: create the folder, name the file `<YYYYMMDD>-<slug>.md`, add `-2`, `-3` when the slug exists in the folder or in `completed/`, never replace a file (`O_EXCL`), remove a partial file after a write error
- [x] make `Write` return the existing file in the folder when its content equals the draft
- [x] add `Store.Find(name)`: return the path of a regular file with this base name in the folder, else an empty string
- [x] add `Epic.FirstStory()`: the first story in the file that depends on nothing
- [x] write tests: slug cases (path characters, non-ASCII title, long title), collisions in both folders, identical content, no replace, `Find` refuses a path, `FirstStory`
- [x] run `make test` - must pass before task 2

### Task 2: design_model option and make_design.txt prompt

**Files:**
- Create: `pkg/config/defaults/prompts/make_design.txt`
- Modify: `pkg/config/config.go`, `values.go`, `prompts.go`, `defaults.go` (only if the prompt list is explicit), `defaults/config`
- Modify: `pkg/processor/prompt_builder.go`
- Modify: the tests of these files

- [x] add `design_model` to `Values` (parse and merge), to `Config` and as a commented entry in `defaults/config` with the fallback `plan_model`, then `task_model`
- [x] write `make_design.txt` with `{{PLAN_DESCRIPTION}}` and `{{PROGRESS_FILE}}`: read the context files, the code, the epics and the backlog; ask one QUESTION at a time; present the whole epic as PLAN_DRAFT; never write or change a file; end with no ready signal
- [x] put the full epic template in the first PLAN_DRAFT block of the prompt, with concrete story ids and `Depends on` values, so the template itself passes the check
- [x] add the writing rules and the story rules from the autopilot design format
- [x] copy the SIGNALS and OUTPUT FORMAT rules of `make_plan.txt` into `make_design.txt`, with TASK_FAILED as the only marker that the SIGNALS rule names; a draft that quotes a full TASK_FAILED marker ends the run as failed (`detectSignal`)
- [x] add the draft decision rules: the last `DRAFT REVIEW` line is current; ignore a reject with a later `--- restarted at` line; ignore lines before `starting design creation again`; TASK_FAILED only for a current reject
- [x] load the prompt with the local, global and embedded fallback as `Config.MakeDesignPrompt`
- [x] add `promptBuilder.DesignPrompt()`: base variables first, then the description, as in `PlanPrompt`, with no commit trailer
- [x] write tests: option parse and local-over-global merge, prompt fallback chain, installed defaults list, placeholders in the description stay literal, the template in the embedded prompt passes `design.Parse(...).Check()`
- [x] run `make test` - must pass before task 3

### Task 3: Design kind in the plan creation phase

**Files:**
- Create: `pkg/processor/phase/plan_kind.go`, `pkg/processor/phase/plan_kind_test.go`
- Modify: `pkg/processor/phase/plan_creation.go`, `plan_state.go`, `round.go`, `phase.go`
- Modify: `pkg/input/input.go`, `pkg/processor/runner.go` (interface only), `pkg/session/plan_state.go`
- Modify: the mocks and tests of these files

- [x] add a title parameter to `AskDraftReview`, so the collector prints `━━━ Plan Draft ━━━` or `━━━ Design Draft ━━━`; change `reviewed the plan` in the editor feedback to neutral draft wording; update the mocks
- [x] add a kind to `PlanCreationPhase` (plan or design) that holds the prompt, the draft title, the question (`Review the plan draft` or `Review the design draft`), the log texts, the resume prompt, the continuation prompts, the file finder and the draft check
- [x] keep every text and behavior of the plan kind unchanged
- [x] add an `EpicStore` consumer interface (`Write`, `Find`) as `Deps.Epics`, and `DesignPrompt()` to `PlanCreationPrompts`
- [x] in the design kind, check each draft before the user sees it; send the problems back to the session at most two times, also write them to the progress log, and never send back on the last iteration
- [x] add optional fields to `session.PlanState` for the pending revision: the user revision feedback, the check problems and the draft that they refer to; this draft is not an open item, so a restart does not show it
- [x] save the pending revision before the next session runs; keep both the feedback and the problems until a draft reaches the user, also through a question, a timeout and an output with no signal
- [x] on restart with a pending revision, send its feedback and problems to the resumed session in a design continuation prompt, not only the resume prompt
- [x] when problems remain, print them before the draft; do the same for a draft that a restart shows again
- [x] on accept, write the draft through `Deps.Epics`, save the file name in the plan state, delete the session record and end with no session; do this also for a replayed draft
- [x] keep the draft in the plan state when the write fails, so a restart shows it again
- [x] on restart with a saved epic, end at once; when the file no longer exists, log `starting design creation again` and reset the state
- [x] ignore PLAN_READY in the design kind; for a session that cannot continue, append the feedback, the problems and the previous draft of the pending revision to the full prompt
- [x] write tests with a mock executor: question, then draft, then accept writes an epic that passes the check; the answer and the revision continue the same session id; two send-backs, then the draft with problems; restart with an open question, an open draft and a written epic runs no executor call; write failure; reject
- [x] write tests for the pending revision: a stop between a failed check and the next draft, then a restart, gives the problems to a resumed session and to a new session; a revised draft that fails the check keeps the user feedback for a new session
- [x] run `make test` - must pass before task 4

### Task 4: Runner mode, progress file and header

**Files:**
- Modify: `pkg/processor/runner.go`, `runner_test.go`
- Modify: `pkg/progress/progress.go`, `progress_test.go`
- Modify: `pkg/web/session.go`, `session_progress.go`, `server.go` and their tests
- Modify: `cmd/ralphex.windows/main.go`

- [x] add `ModeDesign = "design"` and `Runner.SetEpicStore`; build the plan creation phase with the design kind in this mode
- [x] run only plan creation in `ModeDesign`: no plan review (story 4 adds it); `Runner.PlanFile()` returns the epic path
- [x] name the progress file `progress-design-<sanitized task>.txt`
- [x] add `RunParams.DesignModel` and the header line `Design model:`, and read it in the web dashboard run parameters
- [x] add the design model to `web.FormatRunParams` and update its call in `main.go`, so the build passes
- [x] write tests: mode routing with no review call, file name differs from the `--plan` name for the same text, header line, dashboard parsing
- [x] run `make test` - must pass before task 5

### Task 5: CLI flags, model selection and the end of the design run

**Files:**
- Modify: `cmd/ralphex.windows/main.go`, `main_test.go`
- Modify: `pkg/input/input.go`, `input_test.go`

- [ ] add `--design` and `--design-model`; refuse an empty `--design`; refuse `--design` with `--plan`, `--story`, `--plan-review`, `--review`, `--external-only`, `--codex-only`, `--tasks-only` or a file argument
- [ ] add `--design` to `determineMode`, `isWatchOnlyMode` and `isResetOnly`
- [ ] resolve the design spec as `--design-model` or `design_model`, then `--plan-model` or `plan_model`, then `--task-model` or `task_model`; use it in `planProcessorConfig`, the codex banner and `runHeaderParams`
- [ ] print the design startup banner with a `design model:` line when the spec is not empty
- [ ] add `runDesignMode`: the same stores and git wiring as `runPlanMode`, plus the epic store at `<root>/docs/designs`
- [ ] print `design creation completed in <time>, created docs/designs/<file>.md`
- [ ] when the written epic has check problems, print them and end with success
- [ ] print `start a story: <program> --story=<id> docs/designs/<file>.md` for `FirstStory()`, with the base name of the program without `.exe`
- [ ] ask `Start the first story now?` with `Start now` and `Stop here`; an Other answer with a known story id starts that story; every other answer or input error stops with success, except an interrupt (next item)
- [ ] on Ctrl+C at this question, end the log with `Failed:`, so a restart finds the epic and asks again
- [ ] do the same for a canceled `fzf` selection (exit code 130, from Ctrl+C or Escape), which can leave the context active: return the sentinel `input.ErrSelectionCanceled` with the text `selection canceled` and check it with `errors.Is`
- [ ] on stop, print that the story run commits the epic with the plan on the story branch
- [ ] on start, close the design log first, then call `runStoryMode` with the same options without the design flags; set `o.Story` to the selected id and `o.PlanFile` to the written epic
- [ ] write tests: flag conflicts; spec order for claude and codex, also the value `:`; a design run with a fake claude command asks a question, shows a draft and writes the epic; `Start now` starts story 1 with `plan_model`; `Stop here`, an unknown answer and an Other id; the contract lines; a restart after an interrupted end question; the design run makes no commit
- [ ] write tests: `Start now` uses the written epic when `docs/designs/` holds another epic; a canceled `fzf` selection with an active context ends the log with `Failed:`, and a restart asks again
- [ ] run `make test` - must pass before task 6

### Task 6: Verify acceptance criteria

- [ ] check each `Done when` item of story 3 against a test
- [ ] run `make test`
- [ ] run `make lint` and `make fmt`
- [ ] run `GOOS=windows GOARCH=amd64 go build ./...`
- [ ] verify that the test coverage of the new code is 80% or more

### Task 7: Update documentation

**Files:**
- Modify: `README.md`, `llms.txt`, `CLAUDE.md`
- Modify: `docs/backlog/20261207-plan-progress-name-collision.md`

- [ ] describe `--design`, `--design-model`, `design_model`, `make_design.txt`, the progress file name and the flag conflicts in `README.md` (feature list, a short design mode section, flag table, option table, prompt file lists)
- [ ] add the same commands and rules to `llms.txt`
- [ ] add the design kind rules to `CLAUDE.md` (kind, check and send-back, epic write, end question, model order)
- [ ] add to the backlog item that the progress name collision also applies to `--design`

## Post-Completion

- Ask the user before a toy end-to-end run of `--design` with a real model, because it uses credits.
- Story 4 adds the design review, `--design-review`, the contract section for autopilot and the removal of `docs/backlog/no-native-design-step-for-epics.md`.
