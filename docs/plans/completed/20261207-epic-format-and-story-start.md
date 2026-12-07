# Epic format and story start (`--story`)

## Overview

This plan implements Story 2 of `docs/designs/20261207-native-design-step.md`.

- A new package `pkg/design` reads an epic, checks it with the rules of `AP design check`, and makes the task text of one story.
- `ralphex --story=<id> [epic-file]` runs plan creation, the plan review and `Continue with plan implementation?` with that task text and `plan_model`.
- An uncommitted epic goes with the story. ralphex commits it with the plan on the story branch or in the story worktree, never on the default branch.

```
 ralphex --story=2 [epic]
        |
        v
 select epic (docs/designs/*.md) --> pkg/design: check + task text
        |                                  | problems or unknown id
        |                                  +--> stop, no model session
        v
 runPlanMode (unchanged loop) --> plan review --> Continue?
        |                                            | yes
        v                                            v
 progress-story-<epic>-<id>.txt      branch or worktree: plan + epic commit
```

**Note:** `--story` only builds a plan task and then follows the `--plan` path. The new work is the parser, the checks before the run, and the epic commit.

## Context

- Files involved:
  - Create: `pkg/design/` (`pytext.go`, `epic.go`, `check.go`, `brief.go`, tests, `testdata/`)
  - Modify: `cmd/ralphex.windows/main.go`, `pkg/git/service.go`, `pkg/git/external.go`, `pkg/plan/plan.go`, `pkg/progress/progress.go`
  - Docs: `README.md`, `llms.txt`, `CLAUDE.md`, `docs/backlog/`
- Reference source (read only, for porting): `/home/svtlv/.claude/plugins/cache/svtlv-cc-stuff/autopilot/2.0.0/skills/autopilot/scripts/autopilot_driver/design.py` (`scan`, `headings`, `plain_title`, `parse_deps`, `parse_steps`, `section_problems`, `check_design`, `cycles`, `tables`, `split_row`, `section_body`, `step_questions`, `flat`, `step_brief`, the regex constants) and `FENCE_RE` in `plancheck.py` beside it. Go code and tests must not read or import that path.
- Related patterns: `runPlanMode`, `validatePlanReviewFlags`, `Selector.selectWithFzf`, `CommitPlanFile`, `setupPlanModeFixture` / `stubContinue` / `stubReviewerAnswer` in `main_test.go`.
- Dependencies: none (standard library only).

### Porting rules (Python `re` and `str` differ from Go)

| Python | Go port |
|---|---|
| `\s`, `str.strip()`, `str.split()` | `unicode.IsSpace` plus U+001C to U+001F, as one helper and one regex class. RE2 `\s` lacks `\v` and all non-ASCII spaces. |
| `\d` | `\p{Nd}` |
| `\b` | checked by hand: a word rune is a letter (`\p{L}`), a number (`\p{N}`) or `_` |
| `(?i)[a-z]` | also matches U+0130 and U+0131 (Go folding already covers U+017F and U+212A) |
| `str.lower()` | U+0130 becomes `i` + U+0307 before `strings.ToLower` |
| `len(s)`, `s[:n]` | count runes, not bytes |
| `decode(errors='replace')` | own `decode` loop, one U+FFFD for each broken sequence; keep a BOM |
| `split('\n')` after `replace('\r\n','\n')` | the same; a lone `\r` stays in the line |
| `(?<!\\)\|` | split table rows by hand (RE2 has no lookbehind) |
| `FENCE_RE` closer rule | same character, run at least as long; an info string is allowed. Do not reuse `fenceTracker` of `pkg/plan`, its rules differ. |

**Note:** the check must accept exactly the files that the driver accepts, so each difference needs its own test.

### Settled open questions

| # | Question | Answer |
|---|---|---|
| 4 | Progress file name of a `--story` run | `.ralphex/progress/progress-story-<epic file name without .md>-<id>.txt`. The full file name keeps the date, so two epics with the same slug never share a file. |
| 5 | Does `--story` warn about dependencies | It prints the `Depends on` line. It does not block, because ralphex keeps no story states. |

### Other decisions

- A missing title is not a problem, because the driver does not report it.
- The task text names the epic by its path relative to the repository root, with `/`. An epic outside the repository keeps its absolute path and is never committed.
- On an existing feature branch, that branch is the story branch. ralphex commits the uncommitted epic and the plan there with a pathspec commit. A detached HEAD gets no commit. ralphex prints the branch name before the commit.
- Deviation from the epic text "never commits the epic to the current or default branch": on an existing feature branch, the commit goes to the current branch. That branch can be unrelated to the story, or it can be `epic/<slug>`. The printed branch name makes this visible.
- Runs without an epic keep today's git behavior.
- Story 1 changes `runPlanMode`, `pkg/progress` and the docs at the same time. Keep edits there small and local. Do not change the plan creation loop. Do not fix `TestHasDuplicateKey_ManyKeys`.

## Development Approach

- **Testing approach**: Regular (code first, then tests)
- Complete each task fully before moving to the next
- Table-driven tests with testify, one `_test.go` per source file, all temporary files in `t.TempDir()`, never touch `~/.config/ralphex`
- Do not run the toy end-to-end test
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**

## Implementation Steps

### Task 1: Epic parser, stories and fields

**Files:**
- Create: `pkg/design/pytext.go`, `pkg/design/pytext_test.go`
- Create: `pkg/design/epic.go`, `pkg/design/epic_test.go`

- [x] add the Python-compatible helpers of the porting table in `pytext.go` (space, trim, flat, lower, word boundary)
- [x] port the line scan with fences, the headings, `plain_title` and the title in `epic.go`
- [x] port `parse_deps` and `parse_steps` with a `Story` type (id, keyword, title, line, depends on, done when, scope) and the same heading and field problems
- [x] add `Dir = "docs/designs"`, `Parse(data []byte) *Epic` and a story lookup by id (case-insensitive)
- [x] write tests: step and story headings with all three dashes, near-miss headings, fenced content, `Done when` continuation lines, every `Depends on` form, CRLF, and each porting difference
- [x] run `go test ./pkg/design/...` - must pass before task 2

### Task 2: Epic check

**Files:**
- Create: `pkg/design/check.go`, `pkg/design/check_test.go`

- [x] port `section_problems` (status table, the seven required sections, graph code block and `**Note:**` under it)
- [x] port `check_design` and `cycles`: no steps, duplicate ids, unknown dependencies, cycles, in the same problem order with messages of the same meaning
- [x] write a table test with one minimal valid epic and one mutation per problem class: each missing part, each bad heading or field, duplicate id, unknown dependency, self cycle and longer cycle
- [x] write a test that `../../docs/designs/completed/20261203-persistent-session-resume.md` has no problems
- [x] run `go test ./pkg/design/...` - must pass before task 3

### Task 3: Open questions and task text of one story

**Files:**
- Create: `pkg/design/brief.go`, `pkg/design/brief_test.go`
- Create: `pkg/design/testdata/epic.md`, `pkg/design/testdata/story-2-brief.txt`

- [x] port `tables`, `split_row`, `section_body` and `step_questions` (Step or Story column, or "Story <id>" mentions; column order kept)
- [x] port `step_brief`: one line, same wording and punctuation, scope cut at 2000 runes, unknown id reported to the caller
- [x] create the fixture epic and generate the expected brief once with the reference `step_brief`; commit only the fixture and the expected text
- [x] compare once the reference and the Go port (verdict, problem count, briefs) on both repository epics and on edge-case inputs with a throwaway harness outside the repository; fix each difference and add it as a Go test case
- [x] write tests: golden brief, long scope cut, no dependencies, no questions, escaped pipes, questions without a story column, unknown id
- [x] run `go test ./pkg/design/...` - must pass before task 4

### Task 4: Git takes companion files with the plan

**Files:**
- Modify: `pkg/git/service.go`, `pkg/git/external.go`
- Modify: `pkg/git/service_test.go`, `pkg/git/external_test.go`

- [x] make `hasChangesOtherThan` accept more than one excluded path
- [x] add variadic `companions` to `CreateBranchForPlan`: they do not block the branch; the changed ones are committed with the plan by `commitFiles`, also on an existing non-default feature branch; no commit on a detached HEAD or the default branch
- [x] pass each companion through `resolveFilesystemCase`, as the plan path, because the user can type the epic path with a different letter case on macOS or Windows
- [x] print the branch name before the commit of a companion
- [x] add variadic `companions` to `CreateWorktreeForPlan` (no dirty warning, copy changed ones, report that a commit is necessary) and to `CommitPlanFile` (commit only the files that differ in the worktree)
- [x] write tests: untracked, modified and staged epic; clean epic changes nothing; other dirty files still block; unrelated staged files stay out of the commit on a feature branch; default branch HEAD does not move in branch and worktree mode
- [x] run `go test ./pkg/git/...` - must pass before task 5

### Task 5: Epic selector and progress file name

**Files:**
- Modify: `pkg/plan/plan.go`, `pkg/plan/plan_test.go`
- Modify: `pkg/progress/progress.go`, `pkg/progress/progress_test.go`

- [x] add `Selector.SelectEpic(ctx, file, dir)`: explicit file must exist; otherwise only `*.md` directly in `dir`, auto-select one, fzf for more; errors say to pass the epic file
- [x] add an optional `Stem` field to `progress.Config` that sets the file name (`filenameWithStem`), without a change to `progressFilename`
- [x] write tests for both
- [x] run `go test ./pkg/plan/... ./pkg/progress/...` - must pass before task 6

### Task 6: The `--story` flag and the story run

**Files:**
- Modify: `cmd/ralphex.windows/main.go`, `cmd/ralphex.windows/main_test.go`

- [x] add `--story` (`opts.Story`), reject an empty value, and reject it together with `--plan`, `--plan-review`, `--review`, `--external-only`, `--codex-only`, `--tasks-only`; exclude it from watch-only mode
- [x] add `--story` to `isResetOnly`, so that `ralphex --reset --story=2` starts the story after the reset
- [x] add `runStoryMode`: select the epic, check it, stop with the problem list or the list of story ids and what to do, print the story and its `Depends on` line, build the task text, then call `runPlanMode`
- [x] add `EpicFile` and `ProgressStem` to `executePlanRequest`; in `runPlanMode` pass only the stem to the progress logger
- [x] in `runStoryMode`, make `EpicFile` absolute before any directory change, because `runWithWorktree` changes directory before `CommitPlanFile`
- [x] leave `EpicFile` empty for an epic outside the repository, so that no git call gets it (`toRelative` returns an error for an outside path)
- [x] route `--story` from `run` (mode `plan`, so `plan_model`, the banner and the session record work as for `--plan`)
- [x] write tests: flag conflicts; check problems and unknown id stop before any executor call and create no progress file; `--story=2` with a fake claude gets a prompt with the epic path, scope, dependencies and `Done when`; progress file name; selector without a file; `--reset` with `--story` is not reset-only; a relative epic path gives an absolute `EpicFile`; an epic outside the repository gives an empty `EpicFile` and no commit
- [x] run `go test ./cmd/...` - must pass before task 7

### Task 7: The epic goes with the story into the implementation

**Files:**
- Modify: `cmd/ralphex.windows/main.go`, `cmd/ralphex.windows/main_test.go`

- [x] pass `EpicFile` from `continueWithImplementation` and `runWithWorktree` to the three git calls of task 4
- [x] print one line when the epic is uncommitted: the story run commits it with the plan on the story branch
- [x] when the user does not continue, the epic is uncommitted and worktree mode is off, print the commands that commit the epic and the plan on a story branch before a later `ralphex <plan>` run
- [x] in worktree mode (`--worktree` or `use_worktree`), print a different, short hint: an uncommitted epic does not block a later `ralphex --worktree <plan>` run from the default branch, but that run does not take the epic, so commit the epic on the story branch by hand. Keep `--branch` in the command if the user gave it. Print no multi-step git script
- [x] write tests: after `continueWithImplementation` in branch mode and in worktree mode, the story branch has the plan and the epic, and the default branch has no new commit; the decline path prints the branch hint or the worktree hint
- [x] run `go test ./cmd/...` - must pass before task 8

### Task 8: Verify acceptance criteria

- [x] run `make test` (if only `TestHasDuplicateKey_ManyKeys` fails on its time limit, run again; Story 1 owns it) - all other tests pass; that test still exceeds its limit on a loaded machine with `-race`, and `pkg/session` passes without `-race`
- [x] run `make lint` and `make fmt`
- [x] run `GOOS=windows GOARCH=amd64 go build ./...`
- [x] verify that `pkg/design` and the new code have 80%+ test coverage
- [x] verify that no Go file or test refers to the plugin path

### Task 9: Update documentation

**Files:**
- Modify: `README.md`, `llms.txt`, `CLAUDE.md`, `docs/backlog/README.md`
- Create: `docs/backlog/20261207-story-epic-blocks-later-plan-run.md`, `docs/backlog/20261207-worktree-rerun-overwrites-branch-plan.md`

- [x] add `--story` to `README.md`: a short section after Plan Review, one options row, one usage example
- [x] add `--story` to `llms.txt`: two usage lines and one short paragraph
- [x] add to `CLAUDE.md`: `pkg/design` in the project structure and one short bullet (porting rule, epic commit rule, progress file name)
- [x] record backlog item 1: after a declined story run, a plain `ralphex <plan>` run stops on the uncommitted epic
- [x] record backlog item 2: a `--worktree` rerun on an existing branch copies the uncommitted main-checkout plan over the ticked branch plan; do not fix it in this plan
- [x] run `make test` - must pass; only `TestHasDuplicateKey_ManyKeys` fails on its time limit on a loaded machine with `-race` (Story 1 owns it); this task changes documents only
