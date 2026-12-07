# Design review and documentation (epic native design step, story 4)

## Overview

This plan adds the review of an epic and completes the documentation of the design step.

- `--design` reviews the epic after ralphex writes it.
- `--design-review [epic-file]` reviews an existing epic.
- A restart after the epic was written starts at the review.
- Two leftovers of story 3 are fixed.
- `README.md`, `CLAUDE.md` and `llms.txt` describe the whole epic.

```
--design="<task>"                     --design-review [epic-file]
  questions, draft, accept              select the epic
  ralphex writes the epic                     |
            |                                 |
            +----------------+----------------+
                             v
               PlanReviewPhase (design kind)
      reviewer -> findings -> revision -> format check
                             v
         result line, "start a story: ..." command
               "Start the first story now?"
                             v
                   --story path, or stop
```

**Note:** both commands use one review loop and one end. The review loop is the plan review loop with a second kind.

## Context

- Epic: `docs/designs/20261207-native-design-step.md`, section "### Story 4"
- Files involved:
  - `pkg/processor/phase/plan_review_phase.go`, `plan_kind.go`, `phase.go`, `round.go`, `plan_creation.go`
  - `pkg/processor/runner.go`, `prompt_builder.go`
  - `pkg/config/config.go`, `prompts.go`, `defaults/prompts/design_review.txt` (new)
  - `pkg/progress/progress.go`
  - `cmd/ralphex.windows/main.go`
  - `README.md`, `CLAUDE.md`, `llms.txt`, `docs/custom-providers.md`, `docs/backlog/`
- Related patterns:
  - `creationKind` in `plan_kind.go` holds all differences between plan and design creation.
  - `PlanRevisionPrompt` is a Go-side prompt. It is not a prompt file.
  - `runPlanReviewMode` is the model for the standalone mode.
  - The `designFixture` in `main_test.go` runs a design with a fake claude.
- Dependencies: no new external dependency.

## Decisions

| Point | Decision |
|---|---|
| Open question 11: format check after the revision | Yes, as a warning. It runs after each revision session, also a failed one. It never blocks the epic or ends the review. |
| Log words of a design review (user answer) | The header `plan review round N` and the line `plan review findings:` stay. All other lines say `design review`. |
| Texts of the plan review | Byte-identical to today. |
| Revision session | A Go-side prompt. It edits the epic in place, makes no commit and ends with the PLAN_READY signal. |
| Task text for `--design-review` | The title of the epic. |
| Restart state of `--design-review` | None, as for `--plan-review`. |
| Progress file of `--design-review` | `progress-<epic file name without .md>-design-review.txt` |
| Epic with check problems at the end | Print the problems, offer no story, end with success, as `--design` does today. |
| Epic path in a printed command | Relative to the repository root. Absolute when the epic is outside. Quoted only when it holds a space. |

## Development Approach

- **Testing approach**: Regular (code first, then tests).
- Complete each task fully before the next task.
- Use table-driven tests with testify. Use one test file for each source file.
- Tests use `t.TempDir()` and never touch `~/.config/ralphex`.
- Do not edit the story table or the state rows of `docs/designs/20261207-native-design-step.md`.
- Do not run an end-to-end test with real claude or codex.
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**

## Implementation Steps

### Task 1: Add the design review prompt and the revision prompt

**Files:**
- Create: `pkg/config/defaults/prompts/design_review.txt`
- Modify: `pkg/config/config.go`, `pkg/config/prompts.go`
- Modify: `pkg/processor/prompt_builder.go`
- Modify: tests of these files

- [x] write `design_review.txt` with the variables of `plan_review.txt` (`{{PLAN_FILE}}` is the epic) and the read-only rule
- [x] let it check the design, the story split, the dependencies against the graph, and the facts about the code
- [x] tell the reviewer not to report the fixed format tokens or the story table of autopilot, empty or filled
- [x] use the output format of the plan review (`CRITICAL|MAJOR|MINOR: <section> - <text>` or `NO ISSUES FOUND`)
- [x] load the prompt with the local, global and embedded fallback as `DesignReviewPrompt`
- [x] add `DesignReviewPrompt(epicFile, description)` to the prompt builder, with the substitution order of `PlanReviewPrompt`
- [x] add `DesignRevisionPrompt(epicFile, description, findings)` with no commit trailer
- [x] in that prompt: apply only the findings, edit in place, keep the epic format, keep the autopilot story table and the Status row, make no commit, send no draft or question, end with the PLAN_READY signal
- [x] write tests for the fallback chain, the variables, literal placeholders in the description and the rules of the revision prompt
- [x] run `make test` - must pass before task 2

### Task 2: Give the plan review phase a design kind

**Files:**
- Modify: `pkg/processor/phase/plan_review_phase.go`, `plan_kind.go`, `phase.go`
- Modify: `pkg/processor/phase/mocks/plan_review_prompts.go` (regenerate with `go generate`)
- Modify: `pkg/processor/phase/plan_review_phase_test.go`

- [ ] add `Kind PlanKind` to `PlanReviewPhaseOpts`; the zero value reviews a plan
- [ ] add a `reviewKind` struct with the noun, the file word, the reviewer question, both prompt functions and an optional format check
- [ ] use the question `Review the design before planning?` for the design kind
- [ ] build each log line and error from the kind: `design review skipped`, `design revised`, `no findings selected, epic left unchanged` and the others
- [ ] keep `plan review round N` and `plan review findings:` for both kinds
- [ ] after each revision session of the design kind, run `design.Parse(...).Check()` and print each problem as a warning
- [ ] do not copy the loop; the guard, the round cap and the failure rules stay shared
- [ ] write a test that pins all plan review lines verbatim, and one that pins the design review lines
- [ ] write tests for the design question, both design prompts, the format warning (with and without problems) and the guard on an epic
- [ ] run `make test` - must pass before task 3

### Task 3: Review the epic after a design run and add the design review mode to the runner

**Files:**
- Modify: `pkg/processor/runner.go`, `pkg/processor/runner_test.go`
- Modify: `cmd/ralphex.windows/main_test.go`

- [ ] add `ModeDesignReview` (`design-review`)
- [ ] give the review phase the design kind for `ModeDesign` and `ModeDesignReview`
- [ ] in `runDesign`, run the review on `r.PlanFile()` with the task text after the creation
- [ ] add `runDesignReview`: it reads the epic, takes the title as the description and runs the same phase
- [ ] a restart with a saved epic then goes from the creation phase directly to the review
- [ ] let `stubDesignCollector` answer `Skip review` for the design question and update the design tests
- [ ] write runner tests: review after a design, restart with no creation session, design review mode, missing epic file
- [ ] write a CLI test: stop a design run at the reviewer question, run it again, and check that no design session runs
- [ ] write a CLI test of a full design run with a review round that pins the contract texts: draft title and question, review question and options, findings question, result line, command line, end question and options
- [ ] run `make test` - must pass before task 4

### Task 4: Add the `--design-review` flag

**Files:**
- Modify: `cmd/ralphex.windows/main.go`, `cmd/ralphex.windows/main_test.go`
- Modify: `pkg/progress/progress.go`, `pkg/progress/progress_test.go`

- [ ] add `--design-review` and update the description of the positional argument
- [ ] refuse it with `--design`, `--plan`, `--story`, `--plan-review`, `--review`, `--external-only`, `--codex-only` and `--tasks-only`
- [ ] count it in `determineMode`, `documentModeRunner`, `isResetOnly` and `isWatchOnlyMode`; also count `--plan-review` in `isWatchOnlyMode`, which misses it today
- [ ] select the epic with `selector.SelectEpic` and `docs/designs`
- [ ] use the design model spec for the executor, the banner and the progress header; print `starting design review` and the epic path
- [ ] add the `-design-review` progress file suffix
- [ ] move the end of `createDesign` (check, command line, end question, commit note) and the story start to functions that both modes use
- [ ] in that end, set `req.EpicFile` only when `repoRelPath` reports that the epic is inside the repository, as `runStoryMode` does
- [ ] print `design review completed in <time>` before that end
- [ ] write tests: flag conflicts, model order for claude and codex, review of an existing epic with a revision, `Start now`, `Stop here`, an epic with problems, an epic outside the repository (no `FileHasChanges` warning), an interrupted question
- [ ] run `make test` - must pass before task 5

### Task 5: Fix the two leftovers of story 3

**Files:**
- Modify: `cmd/ralphex.windows/main.go`, `cmd/ralphex.windows/main_test.go`
- Modify: `pkg/processor/phase/round.go`, `plan_kind.go`, `plan_creation.go` and their tests

- [ ] in `printEpicHint`, replace the fixed name `ralphex` in both commands with `programName(os.Args[0])`
- [ ] search for other printed commands of an epic or story and fix them in the same way
- [ ] add a log name to the session round, so a design run says `design` in all its session lines
- [ ] keep the phase of the session record as it is, so an old record still matches
- [ ] keep the `--- plan iteration N ---` header
- [ ] write tests for the printed commands and for the log lines of a plan run and a design run
- [ ] run `make test` - must pass before task 6

### Task 6: Complete the documentation of the epic

**Files:**
- Modify: `README.md`, `CLAUDE.md`, `llms.txt`, `docs/custom-providers.md`
- Modify: `cmd/ralphex.windows/main.go`, `cmd/ralphex.windows/main_test.go`, `pkg/config/defaults/config`
- Delete: `docs/backlog/no-native-design-step-for-epics.md`
- Modify: `docs/backlog/README.md`, `docs/backlog/20261207-copilot-wrapper-design-prompt.md`

- [ ] `README.md`: make one section for the design flow with the review, `--design-review` and the contract table for autopilot
- [ ] `README.md`: update the features, usage, options, prompt list, configuration tree, plan review and worktree parts; remove the sentence that a design run has no review
- [ ] state in the contract that a design review uses the header `plan review round N` and the line `plan review findings:`
- [ ] `llms.txt`: add the command `--design-review`, the prompt file and the contract in short form
- [ ] `CLAUDE.md`: merge the design review rules into the design and plan review parts, and shorten repeated text; the file must not be larger than before this task (`wc -c`)
- [ ] `docs/custom-providers.md`: name the design review where it names the plan review
- [ ] remove the backlog item, its line, its empty section and the link in the copilot item
- [ ] add the design review to the `--design-model` help in `main.go` and to the `design_model` comment in `pkg/config/defaults/config`
- [ ] add `BranchOverride: req.BranchOverride` to the in-place `executePlanRequest` of `continueWithImplementation`, so a restart of a `--story --branch` run works; add a test
- [ ] compare each documented text and flag of `--plan`, `--plan-review`, `--design`, `--design-review` and `--story` with the code
- [ ] fix real defects of the epic that this comparison finds, each with a test
- [ ] add an index line to `docs/backlog/README.md` for each backlog item that this task creates
- [ ] run `make test` - must pass before task 7

### Task 7: Verify acceptance criteria

**Files:**
- Modify: files with a defect, if a check finds one

- [ ] read the whole code change of the epic (all four stories) as one change and look for defects between its parts
- [ ] check with tests that a restart works for `--plan`, `--design` and `--story`, and that `--design` and `--design-review` can start a story
- [ ] check with tests that a second run after a failed or interrupted review works for `--plan-review` and for `--design-review`
- [ ] fix real defects of the epic with a test; record other real issues as one file each in `docs/backlog/`, each with an index line in `docs/backlog/README.md`
- [ ] check the "Done when" of story 4: review after a design, `--design-review`, restart to the review, contract texts, documentation
- [ ] run `make test`
- [ ] run `make lint`
- [ ] run `make fmt`
- [ ] run `GOOS=windows GOARCH=amd64 go build ./...`
- [ ] verify that the coverage of the new code is 80% or more
