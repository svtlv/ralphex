# Native design step

| | |
|---|---|
| Status | Done. All 4 stories are merged into `epic/native-design-step`; final pull request [#30](https://github.com/svtlv/ralphex/pull/30). |
| Date | 2026-12-07 |
| Scope | Plan creation and plan review (`pkg/processor/phase`, `pkg/processor`), a new epic parser package, `pkg/session`, `pkg/progress`, `pkg/config` (one model option, two prompt files), `cmd/ralphex.windows/main.go`, docs (`CLAUDE.md`, `llms.txt`, `README.md`) |
| How it was made | Task: backlog item `docs/backlog/no-native-design-step-for-epics.md`. Autopilot flow `flow-20261207-085828-2d45`, design worker `design-1`. The user decided the scope, the configuration, the session rule and the backlog items. The agent decided the other points. |
| Next step | Each story in [Implementation stories](#6-implementation-stories) becomes its own plan in `docs/plans/`. The plan of a story settles its open questions. This file is in `docs/designs/` because the runner treats every file in `docs/plans/` as a plan. |

<!-- autopilot:steps -->
| Story | Title | Depends on | State | Plan | Branch | PR |
|---|---|---|---|---|---|---|
| 1 | Plan creation continues where it stopped | none | done | `docs/plans/completed/20261207-plan-creation-continues-where-it-stopped.md` | `feature/native-design-step-1-plan-creation-continues-where-it-stopped` | [#27](https://github.com/svtlv/ralphex/pull/27) |
| 2 | Epic format and story start | none | done | `docs/plans/completed/20261207-epic-format-and-story-start.md` | `feature/native-design-step-2-epic-format-and-story-start` | [#26](https://github.com/svtlv/ralphex/pull/26) |
| 3 | Design mode | 1, 2 | done | `docs/plans/completed/20261207-design-mode.md` | `feature/native-design-step-3-design-mode` | [#28](https://github.com/svtlv/ralphex/pull/28) |
| 4 | Design review and documentation | 3 | done | `docs/plans/completed/20261207-design-review-and-documentation.md` | `feature/native-design-step-4-design-review-and-documentation` | [#29](https://github.com/svtlv/ralphex/pull/29) |
<!-- /autopilot:steps -->

## 1. Goal

`ralphex --design="<task>"` writes an epic: the overall design and one story per future plan. It works as plan creation works: questions, a draft, a review, resume. At the end it asks whether to start the first story now. `ralphex --story=<id>` starts a story at any later time. Autopilot can later call ralphex for its design step, because both tools read the same epic format.

Plan and design must also run on a Claude Pro plan with no repeated work. Today each answer starts a new model session, and that session reads the code again. After this epic, the same session continues.

### Non-goals

- ralphex does not run stories in parallel, merge them into `epic/<slug>` or open a final pull request. Autopilot keeps that work.
- ralphex does not keep the state of the stories (done, running). The story table in the epic stays the property of autopilot.
- No executor only for the design step. It uses the executor of planning.
- No change to autopilot (cc-stuff). After the last story, the orchestrator adds a cc-stuff backlog item: use the ralphex design step in autopilot. That item is not a story.
- No fix for `docs/backlog/20261206-worktree-restart-after-crash.md`. ralphex does not start worktrees for stories, so that item stays in the backlog.

## 2. Today

- `--plan` runs `PlanCreationPhase` (`pkg/processor/phase/plan_creation.go`). Each iteration is one model session. It ends with a question, a draft or a written plan file.
- After an answer or draft feedback, the next iteration starts a new session with the full prompt. The session record (`session-<stem>.json`) is deleted before ralphex asks the user. The new session reads the answers from the progress file, and then it reads the code again.
- A process that dies while it waits for an answer loses the question or the draft. The restart pays for a new session that makes it again.
- The planner session writes the plan file itself. ralphex looks for a plan file that is newer than the process start (`plan.Selector.FindRecent`). A plan written before a crash is older than the restart, so ralphex does not find it and skips the plan review.
- `make_plan.txt` accepts a draft when the progress file contains `DRAFT REVIEW: accept`. It revises when the file contains `DRAFT REVIEW: revise`. After a revise and then an accept, both rules match.
- `PlanReviewPhase` (`plan_review_phase.go`) is already separate from plan creation. It reviews one file, has a read-only guard and has fixed prompt texts that autopilot reads.
- `plan_model` / `--plan-model` sets the model and effort of planning. It falls back to `task_model`. It works with claude, with codex (`--codex`, `executor = codex`) and with agrouter (the value `:` lets agrouter select).
- Autopilot starts `ralphex --no-color --plan "<text>"`. It answers through a stdin pipe and replaces `fzf` and the editor with its own small programs. Its own `autopilot-design` skill writes the epics, and `AP design check` reads them.
- An uncommitted file blocks the branch of a new run (`preparePlanBranch`, `pkg/git/service.go`). Only the plan file itself is an exception.

## 3. Target architecture

```
 ralphex --plan="<task>"                         ralphex --design="<task>"
   plan_model, make_plan.txt                       design_model, make_design.txt
          │                                               │
          └──────────────┬────────────────────────────────┘
                         ▼
          plan creation phase (one code, two kinds)
            questions ─► draft ─► accept / revise / edit / reject
              │  one session continues after each answer
              │  the open question or draft is saved for a restart
              ▼
     plan: docs/plans/<file>.md          design: docs/designs/<YYYYMMDD>-<slug>.md
              │                                           │
              └──────────────┬────────────────────────────┘
                             ▼
          plan review phase (External reviewer / Same agent / Skip review)
              │                                           │
              ▼                                           ▼
   "Continue with plan implementation?"        prints the command for the first story
              ▲                                  "Start the first story now?"
              │                                           │ Start now        │ Stop here
              │                                           ▼                  ▼
   plan path above, story = task  ◄───────────  ralphex --story=1           end
```
**Note:** plan and design share the same code. They differ in the model option, the prompt file, the output folder and the end. After a design, the user starts the first story in the same process, or stops and runs `--story` later. `--story` makes a plan task from one story and follows the plan path.

### One code, two kinds

The design step is the plan creation phase with a second kind. A kind gives the prompt, the draft title, the texts, the output folder and what happens after the draft is accepted. No second phase copies the loop.

| | Plan | Design |
|---|---|---|
| Start | `--plan="<task>"` | `--design="<task>"` |
| Model and effort | `plan_model`, `--plan-model` | `design_model`, `--design-model` |
| Empty model option | `task_model` | `plan_model`, then `task_model` |
| Executor | claude or codex, agrouter routing | the same |
| Prompt files | `make_plan.txt`, `plan_review.txt` | `make_design.txt`, `design_review.txt` |
| Who writes the file | the model session | ralphex writes the accepted draft, unchanged |
| Format check | none | before the user sees the draft |
| Review of an existing file | `--plan-review [file]` | `--design-review [file]` |
| After the review | `Continue with plan implementation?` | prints the command for the first story, then asks `Start the first story now?` |

ralphex writes the epic itself. This saves a model session that types the same text again, and ralphex then knows the exact file.

### Start a story

The design run prints the command for the proposed story. Then it asks `Start the first story now?` with `Start now` and `Stop here`. The proposed story is the first story in the file that depends on nothing.

| Answer | What ralphex does |
|---|---|
| `Start now` | Continues in the same process, as the printed `--story` command does. |
| `Stop here`, no input, or an answer that it does not know | Ends with success. The user runs the printed command later. |
| Other, with a story id | Starts that story. |

`--design-review` asks the same question after its review, as `--plan-review` asks its own continue question.

The new epic is not committed at this time. The rule: the epic goes with the story, as the plan file does. ralphex does not count the epic as an unrelated change. When the story run makes its branch or worktree, it commits the epic there with the plan. On an existing feature branch, that branch is the story branch, and ralphex commits there. ralphex never commits the epic to the default branch or to a detached HEAD. The result: the epic reaches the default branch with the pull request of that story. ralphex prints a line that says so.

### Continue where it stopped

| Situation | Today | After this epic |
|---|---|---|
| The user answers a question or gives draft feedback | a new session with the full prompt | the same session continues and gets the answer |
| The process dies while it waits for an answer | a new session makes the question or draft again | ralphex shows the saved question or draft again, with no session |
| The process dies after the file was written | the plan file is not found and the review is skipped | ralphex finds the file and starts at the review |
| The session cannot continue (HEAD moved, the CLI refuses, a `*-as-claude` wrapper) | — | a new session with the full prompt, as today |

A small state file beside the progress file keeps the open question, the open draft or the written file, with the hash of the task text. A changed task text never uses an old state. A completed run deletes the file, as it deletes the session record.

### Epic format

The format is the autopilot epic template: the head table, the story table markers, Goal, Non-goals, Today, Target architecture, Components, Security, Implementation stories, Open questions, Decision log. ralphex gets its own parser and check for it. The check follows the rules of `AP design check`: a file that ralphex accepts is also `ready` for autopilot. ralphex sends problems back to the same session before the user sees the draft.

### The contract for autopilot

These texts stay stable, so autopilot can drive the design step as it drives `--plan`.

| Item | Value |
|---|---|
| Start | `ralphex --no-color --design "<task>"` (and `--wait`, `--codex`, as for `--plan`) |
| Questions | the same menus as plan creation (`fzf`, or the numbered list on stdin) |
| Draft title line | `━━━ Design Draft ━━━` |
| Draft question and menu | `Review the design draft`: `Accept`, `Revise`, `Interactive review`, `Reject` |
| Review question | `Review the design before planning?`: `External reviewer`, `Same agent`, `Skip review` |
| Findings question | `Which findings should be applied?`: `All findings`, `None` |
| Result line | `design creation completed in <time>, created docs/designs/<file>.md` |
| Command line | `start a story: ralphex --story=<id> docs/designs/<file>.md` (with the name of the installed program) |
| End question | `Start the first story now?`: `Start now`, `Stop here`. Autopilot answers `Stop here`. |
| Git | The design run does not commit the epic. `AP design start` commits it on `epic/<slug>`. |

## 4. Components

| Component | Change | Owns |
|---|---|---|
| Plan creation phase (`pkg/processor/phase`) | Gets a kind (plan or design). Continues its session after an answer. Saves the open question or draft. | the question and draft loop |
| Plan review phase (`pkg/processor/phase`) | Reviews a plan or an epic, with texts and prompts of the kind | the review loop and the read-only guard |
| Plan state file (new, beside `session-<stem>.json`) | Keeps the open question, the open draft or the written file | restart state of plan and design creation |
| Epic parser (new package, `pkg/design` proposed) | Reads sections and stories, checks the format, makes the task text of one story | the epic format in ralphex |
| `pkg/config` | `design_model`, `make_design.txt`, `design_review.txt` | options and prompts |
| `cmd/ralphex.windows/main.go` | `--design`, `--design-model`, `--design-review`, `--story`, the end question | the CLI |
| `pkg/git` | The branch or worktree of a story run also takes the uncommitted epic | git operations |
| `pkg/progress` | Deletes the plan state file when it archives a completed log; progress file names of the design modes | the progress file |

## 5. Security

- The plan state file holds questions and drafts about the repository. It has mode 0600 and is in `.ralphex/progress/`, which git ignores. It holds no credentials and no session id.
- ralphex makes the epic file name from the title. The slug has only `a-z`, `0-9` and `-`, so a title cannot select a path outside `docs/designs/`. ralphex does not replace an existing epic.
- The read-only guard of the plan review also covers the design review.
- ralphex commits the epic only on the branch of the story, and only that file and the plan. It does not push.
- `--story` sends text of the epic to a model that can run commands. The trust is the same as for a plan file: read an epic from another person before you start it.

## 6. Implementation stories

Each story ships alone. Story 1 makes plan creation cheaper and safer. Story 2 lets ralphex plan a story from any existing epic. Story 3 turns on `--design` and the question that starts the first story. Story 4 adds the review and completes the docs.

```
1 Plan creation continues ──┐
                            ├──▶ 3 Design mode ──▶ 4 Design review and docs
2 Epic format, --story ─────┘
```
**Note:** stories 1 and 2 can run at the same time. Story 3 needs both. Story 4 needs story 3. At most two stories run in parallel.

### Story 1 — Plan creation continues where it stopped
**Depends on:** none

- After an answer or draft feedback, plan creation continues the same session with a short prompt that holds the answer. The match rules of session resume stay the guard. When the session cannot continue, a new session starts with the full prompt, as today.
- A plan state file beside the progress file keeps the open question, the open draft or the written plan. A restart of the same task shows the open question or draft again with no model session.
- A restart finds the plan that the earlier process wrote for the same task. It offers the plan review and then `Continue with plan implementation?`. This fixes and removes `docs/backlog/20261206-plan-written-before-crash-skips-plan-review.md`.
- `make_plan.txt`: the last `DRAFT REVIEW` line is the current decision. This fixes and removes `docs/backlog/plan-prompt-revise-then-accept-ambiguous.md`.
- Test-only fix: `TestHasDuplicateKey_ManyKeys` (`pkg/session/session_test.go`) has a 5 second time limit, which can fail with `-race` on a busy computer. Remove that dependency on time.
- Update the plan creation rules in `CLAUDE.md`, `llms.txt` and `README.md`.
- **Done when:** tests show that an answer and a revision continue the same session id, that a restart shows a saved question and a saved draft with no executor call, that a plan written before a crash reaches the plan review after the restart, and `make test` and `make lint` pass.

### Story 2 — Epic format and story start
**Depends on:** none

- A parser package for epics: title, required sections, stories (id, title, scope, `Depends on`, `Done when`) and the open questions of a story. The check has the same rules as `AP design check` (missing parts, duplicate ids, unknown dependencies, cycles).
- `ralphex --story=<id> [epic-file]` makes a plan task from the story, in the form that autopilot uses (epic path, scope, dependencies, `Done when`, open questions). It then runs plan creation, the plan review and `Continue with plan implementation?` as `--plan` does, with `plan_model`. Without a file, the selector shows the epics in `docs/designs/`.
- An uncommitted epic goes with the story: the story run commits it with the plan on the story branch or in the story worktree. It does not block the branch, and it never goes to the default branch.
- `--story` stops before it starts a model session when the epic has check problems or the story id is unknown. The message says what to do.
- Flag conflicts with the other mode flags. Document the flag in `README.md` and `llms.txt`.
- **Done when:** tests show that `docs/designs/completed/20261203-persistent-session-resume.md` passes the check, that each problem class is reported, and that `--story=2` starts plan creation with a task text that names the epic, the scope, the dependencies and the `Done when` of story 2; and that an uncommitted epic is committed with the plan on the story branch, while the default branch gets no commit.

### Story 3 — Design mode
**Depends on:** 1, 2

- `--design="<task>"` runs the plan creation phase with the design kind. It has the questions, the draft menu, the session continuation and the restart rules of story 1.
- The new prompt `make_design.txt` holds the epic template and the story rules, with the local, global and embedded fallback. ralphex checks each draft with the story 2 parser. It sends problems back to the session before the user sees the draft.
- After accept, ralphex writes the draft unchanged to `docs/designs/<YYYYMMDD>-<slug>.md`, and prints the result line and the command line of the contract. Then it asks `Start the first story now?`. `Start now` continues with the story 2 path in the same process. `Stop here` ends the run.
- The settings of planning for the design step: `design_model` and `--design-model` with `model[:effort]`, for claude, codex and agrouter routing (`:`). An empty value falls back to `plan_model`, then `task_model`. The startup banner and the progress header show the value.
- Own progress file name, flag conflicts, and docs for the flag, the option and the prompt file.
- **Done when:** tests show that a design run with a mock executor asks a question, shows a draft, and writes an epic that passes the check to `docs/designs/`; that a restart continues as in story 1; that the model and effort follow `design_model`, `plan_model`, `task_model` in that order for claude and codex; that `Start now` starts the first story and `Stop here` ends with success; and that the template in `make_design.txt` passes the check.

### Story 4 — Design review and documentation
**Depends on:** 3

- After the epic is written, the plan review phase reviews it with `design_review.txt` and the texts of the contract. The review checks the design, the story split, the dependencies and the facts about the code.
- `--design-review [epic-file]` reviews an existing epic. The reviewer choice, the findings question, the revision session and the read-only guard are those of the plan review. Same agent and the revision use `design_model`. External reviewer uses the existing external review settings. At the end it asks `Start the first story now?`.
- A restart after the epic was written starts at the review, not at the design.
- Docs: one section for the design flow and the contract for autopilot in `README.md`, the rules in `CLAUDE.md`, the commands in `llms.txt`. Remove `docs/backlog/no-native-design-step-for-epics.md` and its line in `docs/backlog/README.md`.
- **Done when:** tests show the review after a design run, `--design-review` on an existing epic, a restart that goes directly to the review, and the stable texts of the contract; `README.md`, `CLAUDE.md` and `llms.txt` describe `--design`, `--design-review`, `--story`, `design_model` and the contract; `make test` and `make lint` pass.

## 7. Open questions, settled per story

The plan of each story settles the questions of its rows and records the answer. The defaults are proposals, not decisions.

| # | Story | Question | Proposed default |
|---|---|---|---|
| 1 | 1 | Where does the saved question, draft or file path go | One file `plan-state-<stem>.json` beside `session-<stem>.json`, version 1, mode 0600, temp file and rename. The session record stays at version 1. |
| 2 | 1 | How is a plan found when the process died after the file was written and before `PLAN_READY` | The state file keeps the first start time of this plan creation. Use it in place of the process start time. |
| 3 | 1 | Does the answer also stay in the progress file | Yes, as today. A new session after a refused continuation needs it. |
| 4 | 2 | Progress file name of a `--story` run | The epic slug and the story id, so stories of two epics never share a file. |
| 5 | 2 | Does `--story` warn about dependencies | It prints the `Depends on` line. It does not block, because ralphex keeps no story states. |
| 6 | 3 | New signals for the design draft | None: use QUESTION, PLAN_DRAFT and TASK_FAILED. ralphex writes the file, so no ready signal is necessary. |
| 7 | 3 | How many times does ralphex send check problems back | Two times. Then it shows the draft with the problems. |
| 8 | 3 | An epic with the same slug exists | Add a number to the slug. Look in `docs/designs/` and `docs/designs/completed/`. |
| 9 | 3 | Is the designs folder an option | No: `docs/designs`, as in autopilot. |
| 10 | 3 | Do the CLI flags of the design run also apply to the story that it starts | Yes, all except the design flags. The story plan uses `plan_model`. |
| 11 | 4 | Does the format check run after the revision session of the review | Yes, as a warning. A failed check does not block the epic. |

## 8. Decision log

| Decision | Alternatives considered | Why | Decided by |
|---|---|---|---|
| ralphex works on one story at a time. It writes and reviews the epic; `--story=<id>` plans and runs one story. Autopilot keeps parallel worktrees, merges and the final pull request. | All stories in order on one branch; everything as autopilot does | Smallest scope, and no copy of the autopilot code | user |
| The design step reuses the plan creation code, with a different output. No second phase. | A separate design phase | It is a planning phase with another output | user |
| The design step has its own settings, the same as planning: model and effort (`design_model`, `--design-model`) for claude, codex and agrouter routing, and its own prompt files. | Use `plan_model` and `make_plan.txt` only | The user wants a separate setup for the design step | user |
| Plan and design continue the same session after an answer or draft feedback. After a restart they show the open question or draft again with no session. | Only the continuation; keep today's behavior | Pro plan: no repeated work | user |
| Two backlog items are in the epic: revise then accept, and the plan written before a crash. | Also the `--worktree` restart; none | They share the code of the design step | user |
| `design_model` falls back to `plan_model`, then `task_model`. No executor only for the design step. | Own executor; no fallback | The same rules as planning | agent |
| ralphex writes the accepted epic, not the model session | The session writes it, as for a plan | Fewer tokens, and ralphex knows the file | agent |
| ralphex has its own format check with the rules of `AP design check` | Trust the model; call autopilot | ralphex must work without autopilot | agent |
| At the end, the design run prints the command that starts the story. Then it asks: start the proposed story now, or stop and start it later. | End with no question (the first draft) | The user wants to go on directly, as plan mode can | user |
| An uncommitted epic is committed on the story branch (an existing feature branch counts) with the plan, never on the default branch | Commit it to the current branch; stop and ask the user to commit | The same rule as the plan file, and it works with a protected default branch | agent |
| `--design-review` asks the same end question | End with no question | `--plan-review` also asks its continue question | agent |
| The flaky time limit in `TestHasDuplicateKey_ManyKeys` is fixed in story 1 | A backlog item | Story runs use `make test`, so it can fail a run for no real reason | agent |
