# Persistent session resume

| | |
|---|---|
| Status | Done. All 7 stories are merged into `epic/persistent-session-resume`; final pull request [#24](https://github.com/svtlv/ralphex/pull/24). |
| Date | 2026-12-03 |
| Scope | `pkg/processor/phase` (all phases that run an executor), `pkg/processor` (retry policy wiring), `pkg/executor` (session start report, codex resume rule), a new session record store beside the progress file, `cmd/ralphex.windows/main.go` wiring, docs (`CLAUDE.md`, `llms.txt`, `README.md`) |
| How it was made | Task: backlog item `docs/backlog/session-ids-lost-on-process-restart.md`. Autopilot flow `flow-20261203-143539-9fab`, design worker `design-1`. The user answered the task-resume rule and the routed-codex rules; the agent decided the record format and the match details. |
| Next step | Each story in [Implementation stories](#6-implementation-stories) becomes its own plan in `docs/plans/`. The plan of a story settles its open questions. This file is in `docs/designs/` because the runner treats every file in `docs/plans/` as a plan. |

<!-- autopilot:steps -->
| Story | Title | Depends on | State | Plan | Branch | PR |
|---|---|---|---|---|---|---|
| 1 | Session record store | none | done | `docs/plans/completed/20261203-session-record-store.md` | `feature/persistent-session-resume-1-session-record-store` | [#18](https://github.com/svtlv/ralphex/pull/18) |
| 2 | Executor session start report | none | done | `docs/plans/completed/20261203-executor-session-start-report.md` | `feature/persistent-session-resume-2-executor-session-start-report` | [#17](https://github.com/svtlv/ralphex/pull/17) |
| 3 | Shared session round with persistence, review phases | 1, 2 | done | `docs/plans/completed/20261206-shared-session-round-persistence-review.md` | `feature/persistent-session-resume-3-shared-session-round-with-persistence-re` | [#19](https://github.com/svtlv/ralphex/pull/19) |
| 4 | Task iteration resume | 3 | done | `docs/plans/completed/20261206-task-iteration-resume.md` | `feature/persistent-session-resume-4-task-iteration-resume` | [#20](https://github.com/svtlv/ralphex/pull/20) |
| 5 | Plan creation, external review and finalize resume | 3 | done | `docs/plans/completed/20261206-plan-creation-external-review-finalize-resume.md` | `feature/persistent-session-resume-5-plan-creation-external-review-and-finali` | [#22](https://github.com/svtlv/ralphex/pull/22) |
| 6 | Documentation | 4, 5, 7 | done | `docs/plans/completed/20261206-persistent-session-resume-documentation.md` | `feature/persistent-session-resume-6-documentation` | [#23](https://github.com/svtlv/ralphex/pull/23) |
| 7 | Skip finished phases on restart | 3 | done | `docs/plans/completed/20261206-skip-finished-phases-on-restart.md` | `feature/persistent-session-resume-7-skip-finished-phases-on-restart` | [#21](https://github.com/svtlv/ralphex/pull/21) |
<!-- /autopilot:steps -->

## 1. Goal

A ralphex process that dies (killed with its parent, a host restart, a crash) must not repeat the work of the interrupted session. Each phase writes the id of its active session to a record file beside the progress file. The next run of the same plan, on the same branch, HEAD and executor, continues that session with a short resume prompt. This matters now: on 2026-12-01/02 five supervisor deaths each repeated a task or review round, and one restarted review spent a whole 5-hour quota in 8 minutes.

A restarted run also skips the phases that the previous run of the same plan already finished, and starts at the first unfinished phase (user decision, 2026-12-04). The epic covers plan creation, task iterations, the internal review (first pass and loop), the external review (codex review step and claude evaluation step) and finalize. It covers the claude executor (also `agrouter ... exec claude`) and the codex executor (also any `codex_command` wrapper, for example the routed `codex-agrouter.sh`).

### Non-goals

- No new config keys. Resume needs no setting (user rule).
- No model or effort pin on a resume. agrouter can select any model for a resume (user rule).
- No detection of codex wrappers: no marker line, no name rule, no probe (user rule).
- No resume for the plan review phase (reviewer and planner revision), the custom external review script, or the `*-as-claude` claude wrappers.
- No session ids in the progress log. The existing rule (ids in memory, now also in the record file only) stays.
- No resume across machines, checkouts or users.
- No change to agrouter or to the autopilot wrapper `codex-agrouter.sh` (cc-stuff owns it). The cc-stuff backlog item `docs/backlog/20261203-autopilot-codex-wrapper-resume.md` (cc-stuff commit 744796f) tracks the wrapper hand-off. Story 7 fixes the backlog item `docs/backlog/20261203-restart-repeats-finished-phases.md` (phase skipping).

## 2. Today

- Only review rounds resume, and only inside one process. `reviewRound` (`pkg/processor/phase/round.go`) keeps the session id in memory. The first call starts a session with the full prompt, a retry calls `RunSession` with `SessionSpec{ID, Resume: true}` and `resumeRoundPrompt`. A missing session (`No conversation found`, `no rollout found for thread id` in `Result.DiagnosticText`) falls back to a new session once. A moved HEAD drops the session. A timed-out session resumes once, then drops.
- `ReviewPhase.First` and `ReviewPhase.Loop` (`pkg/processor/phase/review.go`) use the round. `TaskPhase.Run` (`task.go`), `PlanCreationPhase` (`plan_creation.go`), `ExternalReviewPhase` (`external_review.go`) and `FinalizePhase` (`finalize.go`) call `exec.Run` directly: every retry is a new session.
- A task iteration always starts a fresh session that reads the plan again. A Ctrl+\ pause re-runs the same task in a fresh session, so the user can edit the plan during the pause.
- `retryPolicy.Run` (`pkg/processor/execution_policy.go`) waits out a limit (`--wait`) and calls the run function again inside one call. It reads `Result.Fallback` for the timeout verdict of a fallback session.
- `ClaudeExecutor.CanResume` (`pkg/executor/executor.go`) is true for `claude` and for `agrouter` with `exec claude` args. The claude id is known before the process starts (`NewSessionID`).
- `CodexExecutor.CanResume` (`pkg/executor/codex.go`) is true for every `codex_command` (Story 2); a wrapper must forward `exec <options> resume <id> -`. Codex assigns the id. ralphex reads it from the stderr banner (`extractSessionID`), and returns it only in `Result.SessionID` after the process ends. A process killed during the session loses it.
- The progress file is `.ralphex/progress/progress-<stem>.txt` (`pkg/progress/progress.go`, `progressFilename`). `NewLogger` holds an exclusive flock on it for the whole run, so only one ralphex uses one progress path. A file with a `Completed:` footer is archived and truncated on reuse; a failed or interrupted run keeps its file. The dashboard discovers only `progress-*.txt` (`pkg/web/watcher.go`, `isProgressFile`).

## 3. Target architecture

```
 phase (task / plan / review / external / finalize)
   │  step key: phase + step (task position, review-loop, codex-review, claude-eval, ...)
   ▼
 sessionRound ──── match? ───▶ session record store ───▶ .ralphex/progress/session-<stem>.json
   │   ▲  resume / fresh         (read, write, clear)       (0600, written under the progress flock)
   │   │
   ▼   │ session id as soon as it is known (OnStart)
 SessionExecutor: claude (--session-id / --resume)   codex (exec ... / exec ... resume <id> -)
```
**Note:** every phase runs its executor through one shared session round. The round reads the record before the first call, writes it as soon as the executor reports the session id, and clears it when the step finishes. The record file sits beside the progress file and has the same stem.

### Session record

One file per progress file holds at most one record, because the phases of one run are sequential. The path comes from the progress file path: `progress-<stem>.txt` becomes `session-<stem>.json`, and `progress.txt` becomes `session.json`. The name has no `progress-` prefix, so the dashboard does not list it. The file is written with mode 0600, through a temp file and a rename, only while the run holds the progress flock.

```json
{
  "version": 1,
  "phase": "task",
  "step": "task-3",
  "executor": "claude",
  "command": "agrouter",
  "session_id": "6f1c2c1e-6a5b-4b77-9d0e-2f0c1d1b8a11",
  "started": "2026-12-03T14:02:11Z",
  "plan_file": "docs/plans/20261203-cache.md",
  "plan_hash": "sha256:9b1d...",
  "branch": "cache",
  "head": "c6e65df0...",
  "timed_out": false
}
```

### Match rules

A phase resumes the recorded session only when every field below matches. Otherwise it deletes the record, logs the reason and starts a fresh session.

| Field | Matches when |
|---|---|
| `version` | the reader knows the version |
| `phase`, `step` | the phase is at the same step (for a task: the same first unchecked task position) |
| `executor`, `command` | the same executor kind and the same command base name |
| `plan_hash` | the SHA-256 of the current plan file is the same (plan creation: of the plan description; review-only without a plan: both empty) |
| `branch`, `head` | the current branch and HEAD are the same as at the session start |
| `session_id` | it is a well-formed id (UUID form), so it can never act as a CLI flag |

### Lifecycle

| Event | Record |
|---|---|
| A session starts | Written. Claude: before the process starts. Codex: when the executor reads the banner id (new `OnStart` report from the executor). A codex run whose banner gives no id writes nothing and has nothing to resume. |
| The step finishes (a signal the phase acts on, a normal iteration end, a ticked task, a user answer to a QUESTION or draft) | Cleared. |
| Timeout, limit, transient error, error exit, Ctrl+\ pause, FAILED retry, killed process | Kept. The in-process rules and the match rules decide on the next call. |
| A resume that the CLI refuses (missing session) | The round starts one fresh session with the full prompt and writes its id. |
| A `Completed:` progress file is archived on reuse | Deleted. |

### Resume behavior per phase

| Phase | Resume |
|---|---|
| Task | User rule, as-is: every task still starts in a NEW session. Resume only the SAME task that was interrupted (paused with Ctrl+\, stopped, failed, timed out, hit a limit, or the process restarted) and is still the current task. A new task, or a finished or ticked task, always gets a fresh session. A plan edited during a pause changes the plan hash, so that also starts fresh. The match on plan hash, branch and HEAD stays as the guard. |
| Plan creation | The interrupted iteration resumes. An iteration that ended with QUESTION or PLAN_DRAFT is finished; the next iteration is fresh and reads the Q&A from the progress file, as today. |
| Review first pass, review loop | As today in one process, and now also after a restart. |
| External review | The codex review step and the claude evaluation step each have their own step key and resume separately. |
| Finalize | The interrupted finalize session resumes. |

Each phase has its own short resume prompt. Like `resumeRoundPrompt`, it says "continue, do not repeat finished work, follow the completion rules of the original instructions". The progress log gets one line per decision, without the id: `resuming the interrupted <phase> session of the previous run`, `previous <phase> session not resumed: <reason>`, or `previous <phase> session no longer exists, starting a new session`.

### Executors

- Claude: `CanResume` stays as it is. `--resume <id>` already goes after the `--` of `agrouter exec claude`.
- Codex: `CanResume` is true for every `codex_command` (user rule). On a resume, ralphex always passes `exec <options> resume <id> -`. A wrapper must forward these arguments to codex (the routed wrapper passes `"$@"` after `--`, and agrouter forwards everything after `--` unchanged). ralphex does not guard against a wrapper that drops them. The correctness of `codex-agrouter.sh` belongs to autopilot (cc-stuff); the cc-stuff backlog item `docs/backlog/20261203-autopilot-codex-wrapper-resume.md` (commit 744796f) tracks it.
- No model or effort pin on a resume.

## 4. Components

| Component | Change | Owns |
|---|---|---|
| Session record store (new, `pkg/session` proposed) | Path from the progress path, read, atomic write, clear, match against the current state | the record file `session-<stem>.json` |
| `sessionRound` (`pkg/processor/phase`, from `reviewRound`) | Shared by every phase. Adds the store, plan-hash and step checks to the existing in-memory rules (HEAD moved, timed out once, missing-session fallback) | the active session of one step |
| `ReviewPhase` | Uses `sessionRound` with persistence | review step keys |
| `TaskPhase` | Runs each iteration through `sessionRound`, with the task rule above (also for Ctrl+\ pause and FAILED retry) | task step keys |
| `PlanCreationPhase`, `ExternalReviewPhase`, `FinalizePhase` | Run through `sessionRound` | their step keys |
| `ClaudeExecutor`, `CodexExecutor` | Report the session id at start (`OnStart`); codex `CanResume` true for every command | session argv |
| `pkg/progress` | Deletes the record when it archives a completed log | the progress file |
| `cmd/ralphex.windows/main.go` | Creates the store from `Logger.Path()` and passes it to the runner | wiring |

## 5. Security

- The record holds a session id, the plan path, hashes, the branch and HEAD. It holds no credentials. A session id lets the same local user continue a conversation that holds repository content, so the file has mode 0600 and lives in `.ralphex/progress/`, which `.ralphex/.gitignore` already ignores. ralphex never commits it.
- ralphex accepts only a well-formed id from the file before it puts the id in an argv, so a changed file cannot inject a CLI flag.
- A user who can write `.ralphex/` can already change `claude_command`, so the record adds no new trust boundary. The CLIs resume only sessions in the user's own session store.
- Only one process writes the file: the progress flock serializes runs on the same path.

## 6. Implementation stories

Stories 1 and 2 ship alone and change no behavior that a user sees, except that codex wrappers now resume in-process review rounds. Story 3 turns on restart resume for reviews; stories 4 and 5 add the other phases. Story 7 skips finished phases after a restart. Story 6 updates the docs once all behavior is in.

```
1 Session record store ──┐                                      ┌──▶ 4 Task resume ─────────────┐
                         ├──▶ 3 Shared session round + review ──┼──▶ 5 Plan, external, finalize ─┼──▶ 6 Docs
2 Executor start report ─┘                                      └──▶ 7 Skip finished phases ─────┘
```
**Note:** stories 1 and 2 run in parallel. Story 3 needs both. Stories 4, 5 and 7 run in parallel after story 3. Story 6 needs 4, 5 and 7.

### Story 1 — Session record store
**Depends on:** none

- New store package: the record type (version 1), the path from the progress path (`progress-<stem>.txt` to `session-<stem>.json`), atomic write with mode 0600, read, clear, and the match function that returns "match" or a mismatch reason.
- Id validation (UUID form) on read.
- `pkg/progress` deletes the record when it archives and truncates a completed log.
- Unit tests for every match field, a corrupt or unknown-version file (treated as no record, deleted), and the dashboard ignore rule.
- **Done when:** `go test ./pkg/...` shows the store writes, reads, matches and clears a record, rejects a malformed id, and the web watcher does not list a `session-*.json` file.

### Story 2 — Executor session start report
**Depends on:** none

- `SessionSpec` gets an optional `OnStart(id)` report. Claude calls it before the process starts. Codex calls it when `extractSessionID` reads the banner id, while the process still runs.
- `CodexExecutor.CanResume` returns true for every `codex_command`; a resume passes `exec <options> resume <id> -` as today.
- Update the tests that expect `false` for codex wrapper scripts.
- **Done when:** tests show the claude report comes before the process starts, the codex report comes during the run with the banner id (and never for an untrusted banner), and a codex wrapper command gets `resume <id> -` on a resume.

### Story 3 — Shared session round with persistence, review phases
**Depends on:** 1, 2

- Turn `reviewRound` into a phase-neutral `sessionRound` with a step key and an optional store. Keep every in-memory rule (HEAD moved, timed out once, missing-session fallback, `Fallback`/`FallbackTimedOut`).
- On its first call the round reads the record. A match resumes with the phase resume prompt; a mismatch deletes the record and logs the reason. The round writes the record on `OnStart` and clears it when the phase reports the step finished.
- `ReviewPhase.First` and `Loop` use the persistent round. `main.go` builds the store from `Logger.Path()` and passes it through `phase.Deps` (late-bound, like the other deps).
- **Done when:** a test that drops the round between two calls (a simulated process restart with the same record file) resumes the same session id for the first review pass and for a loop iteration; a changed branch or HEAD starts fresh; a refused resume falls back once and writes the new id.

### Story 4 — Task iteration resume
**Depends on:** 3

- `TaskPhase.Run` runs each iteration through `sessionRound` with step key `task-<position>`.
- Apply the user rule: every task starts in a NEW session; only the same interrupted task that is still current resumes (Ctrl+\ pause, stop, FAILED retry, timeout, limit, restart). A ticked task, a new task or a changed plan hash starts fresh. Plan hash, branch and HEAD stay the guard.
- A task resume prompt that tells the session to continue the same task and keep the plan's completion rules.
- **Done when:** tests show a restarted process resumes the same task session; a Ctrl+\ pause with an unchanged plan resumes and with an edited plan starts fresh; a FAILED retry and a timeout of the same task resume; the next task after a tick starts a new session.

### Story 5 — Plan creation, external review and finalize resume
**Depends on:** 3

- `PlanCreationPhase`: resume an interrupted iteration (plan hash = hash of the plan description). An iteration that ended with QUESTION, PLAN_DRAFT or PLAN_READY clears the record.
- `ExternalReviewPhase`: step keys for the codex review step and the claude evaluation step; the custom script keeps today's fresh call.
- `FinalizePhase`: resume an interrupted finalize session.
- A resume prompt for each of these phases.
- **Done when:** tests show a restarted process resumes the same session id for a plan creation iteration, the codex review step, the claude evaluation step and finalize, and a custom script run never resumes.

### Story 6 — Documentation
**Depends on:** 4, 5, 7

- Rewrite the "Review-round session resume" pattern in `CLAUDE.md` as session resume for all phases, with the record file, the match rules and the task rule.
- Update `llms.txt` and `README.md` (Transient retry, Rate limit retry, the resume section) and the task-phase fresh-session note.
- Remove the fixed backlog item `docs/backlog/session-ids-lost-on-process-restart.md` and its `docs/backlog/README.md` line.
- Describe phase skipping (Story 7) beside session resume.
- **Done when:** `CLAUDE.md`, `llms.txt` and `README.md` describe the record file, the match rules, the task rule, phase skipping and the codex wrapper contract, and no text still says that the session id is kept in memory only.

### Story 7 — Skip finished phases on restart
**Depends on:** 3

- When a phase of a run finishes, ralphex records it beside the progress file: the phase name, the plan hash, the branch and the HEAD at its end. A `Completed:` run archives the log and deletes this record, so a new `--review` run on the same path still runs every phase.
- A restarted run of the same plan, mode, branch and executor skips each recorded phase and logs one line per skip (`skipping <phase>: finished in the previous run`), then starts at the first unfinished phase. That phase can then resume its interrupted session (stories 3 to 5).
- The task phase starts no session when the plan has no unchecked task (`HasUncompletedTasks` before the first iteration).
- Guard: skip only while the recorded HEAD is the current HEAD or an ancestor of it on the same branch (commits of the interrupted later phase are its own work), and the plan hash matches. A failed match logs the reason and runs the phase.
- Remove the fixed backlog item `docs/backlog/20261203-restart-repeats-finished-phases.md` and its `docs/backlog/README.md` line.
- **Done when:** tests show that a run restarted during the external review skips the task phase and both claude review passes and enters the external review; a restart after a plan edit or on another branch runs every phase; a plan with every task ticked starts no task session; a completed run followed by a new run runs every phase.

## 7. Open questions, settled per story

The plan of each story settles the questions of its rows and records the answer. The defaults are proposals, not decisions.

| # | Story | Question | Proposed default |
|---|---|---|---|
| 1 | 1 | Package of the store | New `pkg/session`; `pkg/processor/phase` uses it through a consumer-side interface. |
| 2 | 1 | Exact command identity in the record | Base name of the configured command only; args and model stay out, because agrouter can change the model. |
| 3 | 2 | Form of the start report | A callback field on `SessionSpec`, called at most once per run. |
| 4 | 3 | Where the phase reports "step finished" | An explicit `Done()` call on the round from each phase at the points listed in Lifecycle. |
| 5 | 3 | Wording of the three log lines | As in Target architecture; no session id in the log. |
| 6 | 4 | Does a pause resume also need the plan file mtime | No: the plan hash covers an edit. |
| 7 | 5 | Plan creation after the user answered a QUESTION and the process died before the next iteration | Settled by Story 5: fresh session. The record is cleared when the iteration ends with QUESTION, PLAN_DRAFT or PLAN_READY, as soon as the executor returns and before the user is asked. The next iteration starts fresh and reads the Q&A and the draft review from the progress file. A revise feedback that was only in memory is also in the progress file, so it is not lost. |
| 8 | 7 | Where the finished phases are stored | In the Story 1 store package, a second small file `phases-<stem>.json` (same dir, 0600, atomic, no `progress-` prefix), so the session record format stays version 1. |
| 9 | 7 | Does a HEAD that moved by a commit outside ralphex (ancestor rule passes) still skip | Yes; only a rewrite (recorded HEAD not an ancestor) runs the phases again. |

## 8. Decision log

| Decision | Alternatives considered | Why | Decided by |
|---|---|---|---|
| Task rule, as-is: every task still starts in a NEW session. Resume only the SAME task that was interrupted (paused with Ctrl+\, stopped, failed, timed out, hit a limit, or the process restarted) and is still the current task. A new task, or a finished/ticked task, always gets a fresh session. A plan edited during a pause changes the plan hash, so that also starts fresh. The match on plan hash, branch and HEAD stays as the guard. | Resume only after a restart; never resume tasks | Saves the repeated research and keeps the fresh-session rule between tasks | user |
| Routed resume: no model or effort pin; agrouter may select any model for a resume | Pin the session model and effort as native flags | Keep ralphex simple; agrouter owns routing | user |
| No new config keys (no `codex_resume`, no `claude_resume`, nothing else) | Opt-in key per tool | Resume needs no setting | user |
| ralphex only passes the resume arguments after `--`: `resume <id> -` for codex, `--resume <id>` for claude (already done) | agrouter keeps state for a resume | agrouter forwards everything after `--` unchanged | user |
| No codex wrapper detection: no marker line, no name rule, no probe, no banner-id check. `CanResume` is true for every `codex_command`; a run whose banner gave no id has nothing to resume. Forwarding the arguments is the wrapper author's job; autopilot (cc-stuff) owns `codex-agrouter.sh`. ralphex does not guard against a wrapper that drops the arguments. Claude `CanResume` stays as it is. | Marker line; name rule; probe | Keep ralphex simple | user |
| One JSON record file per progress file, `session-<stem>.json`, mode 0600, atomic write under the progress flock | Lines in the progress file; one file per phase; a `.ralphex/sessions/` folder | Phases are sequential, so one record is enough; the flock already gives one writer; no `progress-` prefix keeps the dashboard clean | agent |
| HEAD is part of the match, beside plan hash, branch and executor | Plan hash and branch only | Same rule as the in-process round: a commit means the step may be finished | agent |
| Session ids stay out of the progress log | Log the id | Keeps the existing rule; the record file is enough | agent |
| Phase skipping is in scope (Story 7): a restarted run starts at the first unfinished phase | Keep it a separate feature (the first design said so) | Restarts after limits repeated the full first review pass three times in this epic's own run | user |
| Plan review resume and custom script resume are out of scope | Include them | Separate features; the backlog item does not ask for them | agent |
