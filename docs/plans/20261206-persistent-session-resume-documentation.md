# Document persistent session resume and phase skipping (Story 6)

## Overview

Docs-only story, the last one of the epic in `docs/designs/20261203-persistent-session-resume.md`. Stories 1-5 and 7 are merged. This story makes CLAUDE.md, llms.txt, README.md and docs/ describe what the merged code does: the session record file, the match rules, the task rule, resume in every phase, phase skipping and the codex wrapper contract. It also removes the fixed backlog item and fixes every stale statement. No Go behavior changes.

## Context

- Files involved: CLAUDE.md (Key Patterns bullets "Review-round session resume", "Session start report", "Finished-phase skipping", "Session record store", "Manual break" bullet, and the Configuration bullet for `session_timeout`), llms.txt (Manual break, Session timeout, Transient retry, Rate limit retry paragraphs), README.md (steering note near line 104, `--session-timeout` and `session_timeout` table rows, `codex_command` row, Transient retry and Rate limit retry paragraphs, FAQ "What if ralphex is interrupted mid-execution?" and "What's the difference between progress file and plan file?"), docs/custom-providers.md (session timeout bullet near line 599), docs/hg-support.md (one sentence on `merge-base`), docs/backlog/README.md, docs/backlog/session-ids-lost-on-process-restart.md (delete)
- Code to read first (describe the code, not the design): pkg/session/session.go and phases.go, pkg/processor/phase/round.go, task.go, review.go, plan_creation.go, external_review.go, finalize.go, finished.go, pkg/progress/progress.go (`archiveAndTruncateCompleted`), pkg/executor/codex.go (`CanResume`), pkg/executor/executor.go (`SessionSpec.OnStart`), cmd/ralphex.windows/main.go (store wiring)
- Known stale text found while planning: "the finalize and plan phases start fresh" (README.md and llms.txt Transient retry paragraphs), "A phase that was interrupted starts again" (README.md FAQ), the CLAUDE.md sentence "Story 6 rewrites this pattern", the `--session-timeout` / `session_timeout` text that says only the review loop resumes a timed-out round, and the README.md and llms.txt Rate limit retry sentences that say only "the same review round resumes"
- Related patterns: CLAUDE.md is the internal reference and is dense. README.md and llms.txt are user-facing and shorter. `site/docs/` holds only a hand-written landing page; its "fresh session" wording for tasks stays true, so leave it unless the sweep finds a wrong statement
- Do not touch: CHANGELOG.md, docs/plans/completed/, docs/designs/

## Development Approach

- **Testing approach**: no code changes, so no new tests. Validation is `make test` and `make lint` still passing, plus a grep sweep
- Verify every claim against the code before writing it. If the docs and the code disagree and the fix needs a code change, write a backlog item in docs/backlog/ (one file per item, follow the format of the existing items and the workflow:backlog skill) and do not change code
- Fix a small doc issue inside this scope now. Record any other real issue as a backlog item
- Keep the doc style of CLAUDE.md: lowercase comments in code, `--flag=value` form for long flags
- **CRITICAL: no Go files change in this plan**
- **CRITICAL: all tests must pass before the final task is done.** A docs-only change needs one `make test` and `make lint` run, in Task 6

## Implementation Steps

### Task 1: Rewrite the session resume bullets in CLAUDE.md

**Files:**
- Modify: `CLAUDE.md`

- [x] read pkg/session, pkg/processor/phase/round.go, task.go, review.go, plan_creation.go, external_review.go and finalize.go, and note what each phase does on a first call, a retry in the same process and a restart
- [x] replace the single "Review-round session resume" bullet with a short group of bullets named "Session resume" (one bullet per topic instead of one wall of text). Keep every verified detail that is still true; drop the "Story 6 rewrites this pattern" and "so far" wording
- [x] topic: record file. `pkg/session`, `session-<stem>.json` beside the progress file (path from the progress path), version 1, mode 0600, temp file and atomic rename, `execx.BaseName` command identity, UUID-form id, `Read` discards unusable files with `ErrDiscarded`. Merge it with the existing "Session record store" bullet instead of duplicating it
- [x] topic: match rules. `Record.Mismatch` compares phase, step key, executor, command identity, plan hash (`plan.NormalizeCheckboxes` for tasks), branch, base ref, base commit and HEAD; a mismatch clears the record and logs a reason without ids or values; the second HEAD read before a match is accepted
- [x] topic: task rule. Every task starts a new session; only the same interrupted current task (step key `task-<position>`, `taskPlanHash`, no base ref) resumes with `resumeTaskPrompt` (tells the session to check `git status` and the files before it continues); a Ctrl+\ pause keeps the record, so the next iteration applies the restart match
- [x] topic: shared `sessionRound` for review phases (`first-pass`, `loop`, `loop-post-external`), in-process retries (rate-limit `--wait`, transient pattern, timeout resumed once), the missing-session fallback and the HEAD-moved rules
- [x] topic: plan creation (step `iteration`, plan description hash, no base ref; QUESTION, PLAN_DRAFT, PLAN_READY and FAILED clear the record before the user is asked), external review (`codex-review` step; `claude-eval` and `claude-eval-custom` steps; a pending eval resumes before the codex step in a resume-only round; the custom script never resumes) and finalize (only while HEAD and `origin/<baseRef>` are unchanged)
- [x] topic: `SessionSpec.OnStart`: update the "Session start report" bullet. Only `sessionRound` sets `OnStart` (`round.go`, in the resume call and in the new-session call) and every phase runs through it, so say that and do not list phases one by one. Drop the "so far" wording and keep the codex stderr-reader-goroutine warning
- [x] topic: codex wrapper contract. `CodexExecutor.CanResume` is true for every `codex_command`, ralphex does no wrapper detection, a wrapper must forward `exec <options> resume <id> -`, `*-as-claude` wrappers never resume, and the `docs/hg-support.md` copy rule for `hg2git.sh` stays
- [x] state plainly that the session id is stored on disk in the record while a phase runs, and that the record is the only thing that survives a restart
- [x] check the Manual break bullet and the "Alternative Providers" section for text that contradicts the new bullets and fix it
- [x] update the Configuration bullet for `session_timeout` (it says only "the review loop and in plan creation" resume a timed-out round and points at the old "Review-round session resume" bullet name). Read the code first: the task phase keeps its round after a timeout (`afterTimeout` calls `noteTimedOut`), the codex review step calls `noteTimedOut()` and the retry iteration resumes it once, review `First`/`Loop` and plan creation resume once, and the evaluation and finalize steps clear their record after a timeout. Describe exactly that, and point the cross-reference at the new "Session resume" bullet name

### Task 2: Align the phase skipping bullet in CLAUDE.md

**Files:**
- Modify: `CLAUDE.md`

- [x] read pkg/session/phases.go, pkg/processor/phase/finished.go, the `runFinishable`/`runExternalReview`/`runFinalize` code in pkg/processor/runner.go, `archiveAndTruncateCompleted` in pkg/progress/progress.go and `TaskPhase.Run` in pkg/processor/phase/task.go
- [x] compare the "Finished-phase skipping" bullet with the code and fix anything that differs: file `phases-<stem>.json`, phase names and order, guard fields (plan path and hash, branch, review base ref and merge base, executor kind, external review tool, HEAD equal to or descending from the saved HEAD), contiguous-prefix cut that fails closed, what counts as a clean finish, the log lines `skipping <phase>: finished in the previous run` and `not skipping <phase>: <reason>`
- [x] place the bullet directly after the session resume bullets and add one sentence that says how the two features work together: a restart skips finished phases, then the first unfinished phase resumes its own session if the record matches
- [x] confirm that `archiveAndTruncateCompleted` deletes the phases file and `TaskPhase.Run` returns `all tasks already completed, skipping task execution` when no task is open, and say so
- [x] if the code and an earlier statement differ in a way that needs a code change, write a backlog item in docs/backlog/ and add it to docs/backlog/README.md (do not change code) (none needed - only doc wording differed)

### Task 3: Update llms.txt, README.md and docs/custom-providers.md

**Files:**
- Modify: `llms.txt`, `README.md`, `docs/custom-providers.md`, `docs/hg-support.md`

- [x] Transient retry paragraph (README.md and llms.txt): replace "Review-round retries in the same process resume that round's session" and "the finalize and plan phases start fresh" with a short, correct description: retries in the same process resume the session of the review round, task, plan creation, external review and finalize steps (check each against the code); a restarted ralphex resumes the interrupted step when the record matches; the record file is `session-<stem>.json`; the match rules in one sentence; the task rule in one sentence; the codex wrapper contract; `*-as-claude` wrappers start fresh. Keep README.md and llms.txt consistent with each other
- [x] Rate limit retry paragraph (README.md and llms.txt): say that after a `--wait` the interrupted step resumes its session when the executor supports it, not only the review round; check what the code does for the task and finalize phases first
- [x] Session timeout text (llms.txt paragraph, README.md `--session-timeout` and `session_timeout` rows, docs/custom-providers.md bullet): say which phases resume a timed-out session once, based on the code
- [x] Ctrl+\ text (README.md near line 104, llms.txt Manual break paragraph): confirm it matches the task rule and keep it; change only what is wrong
- [x] README.md `codex_command` row (line 1124): it says the codex executor and the external codex review both resume. Confirmed while revising this plan: `buildExternalCodexExecutor` returns a `*executor.CodexExecutor`, so it shares `CodexExecutor.CanResume` (always true), and `external_review.go` runs the codex step through `newCodexRound`. Re-read both once more and keep the claim unless the code differs; if it differs, fix the row
- [x] README.md FAQ "What if ralphex is interrupted mid-execution?": replace "A phase that was interrupted starts again" with the real behavior (resumes its session when the record matches, otherwise starts a new session; fixes from earlier iterations stay in the codebase). Add that a restart of a plan whose tasks are all ticked starts no task session
- [x] README.md FAQ "What's the difference between progress file and plan file?" (near line 1416): it says restart state lives in the plan file. Update it as a firm step: the plan file holds the task checkboxes, and the `session-<stem>.json` and `phases-<stem>.json` files beside the progress file hold the session id and the finished phases
- [x] docs/hg-support.md (lines near 30 and 80): they say only that an old `hg2git.sh` copy blocks review resume. Add one sentence: the same missing `merge-base` also stops finished-phase skipping, because every entry after `task` needs a base commit
- [x] mention phase skipping and the record files in llms.txt in one short paragraph, as README.md already mentions skipping in the FAQ

### Task 4: Remove the fixed backlog item

**Files:**
- Delete: `docs/backlog/session-ids-lost-on-process-restart.md`
- Modify: `docs/backlog/README.md`

- [x] delete docs/backlog/session-ids-lost-on-process-restart.md
- [x] remove its line (item 5) from docs/backlog/README.md and renumber the next item in the "Next: actionable fixes" list, so the numbers stay in order
- [x] grep the repo (except docs/plans/completed and docs/designs) for `session-ids-lost-on-process-restart` and fix every remaining link. `docs/designs/20261203-persistent-session-resume.md` links to the item (lines 8 and 203); the design file is off-limits, so those links stay and are historical
- [x] check the remaining items in docs/backlog/ that say session resume is missing (for example 20261206-worktree-restart-after-crash.md) and fix any text that is now false

### Task 5: Sweep for stale statements

**Files:**
- Modify: `CLAUDE.md`, `llms.txt`, `README.md`, `docs/*.md` as the sweep finds

- [x] grep CLAUDE.md, llms.txt, README.md, docs/ (except docs/plans/completed and docs/designs) and site/docs/ for: `memory only`, `in memory`, `only in the running process`, `restarted ralphex starts`, `start fresh`, `starts fresh`, `fresh session`, `new session`, `session id`, `resume`, `interrupted`, `repeat`
- [x] fix every statement that says or implies the session id is kept in memory only, that plan creation, task or finalize never resume, or that a restart always repeats a phase. Leave true statements (for example "each task starts a new session", the `*-as-claude` wrappers, the missing-session fallback) (none found - sweep needed no edits)
- [x] re-read the CLAUDE.md Configuration bullet for `session_timeout` and the README.md and llms.txt `session_timeout` text together, so all say the same about which phases resume a timed-out session
- [x] check site/docs/index.html: the "fresh session" task wording stays true, so change it only if the grep finds a false statement, and then change only that sentence
- [x] confirm CHANGELOG.md, docs/plans/completed/ and docs/designs/ are unchanged with `git status`

### Task 6: Verify acceptance criteria

- [ ] run `make test` and `make lint`; both must pass
- [ ] run `git diff --stat epic/persistent-session-resume...HEAD -- '*.go'` (or `windows...HEAD` if the epic branch is not available locally) and confirm it lists no file
- [ ] confirm CLAUDE.md, llms.txt and README.md each describe the record file, the match rules, the task rule, phase skipping and the codex wrapper contract, and that no text says the session id is kept in memory only (rerun the Task 5 grep)
- [ ] confirm CLAUDE.md is the only place that holds the internal detail, and README.md and llms.txt carry only the user-facing behavior
- [ ] confirm every `docs/backlog/README.md` link points to an existing file
