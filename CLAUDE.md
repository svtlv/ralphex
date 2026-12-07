# ralphex

Autonomous plan execution with Claude Code - Go rewrite of ralph.py.

## LLM Documentation

See @llms.txt for CLI usage instructions.

## Build Commands

```bash
make build      # build binary to .bin/ralphex
make test       # run tests with coverage
make lint       # run golangci-lint
make fmt        # format code
```

### Updating Dependencies

`go get -u ./...` does NOT update dependencies behind build tags. The `e2e/` package uses `//go:build e2e`, so playwright-go and other e2e-only deps require a separate update:

```bash
go get -u ./...                                        # update main deps
go get -u -tags=e2e github.com/mxschmitt/playwright-go  # update e2e deps
go mod tidy && go mod vendor                           # tidy and re-vendor
```

## Project Structure

```
cmd/ralphex.windows/        # main entry point, CLI parsing
pkg/config/         # configuration loading, defaults, prompts, agents
pkg/design/         # epic parser and check, epic file store (--design) and task text of one story (--story)
pkg/execx/          # platform-aware exec.Cmd creation (Windows .cmd/.bat wrapper), command base name helper
pkg/executor/       # claude and codex CLI execution
pkg/git/            # git operations (external git CLI)
pkg/input/          # terminal input collector (fzf/fallback, draft review)
pkg/notify/         # notification delivery (telegram, email, slack, webhook, custom)
pkg/plan/           # plan file selection, parsing, and manipulation
pkg/processor/      # pipeline coordinator, prompt rendering, executor policy, signal wrappers
pkg/processor/phase/ # task/review/external/finalize/plan phase engines
pkg/progress/       # timestamped logging with color
pkg/session/        # session record, finished-phases record and plan state file stored beside the progress file
pkg/status/         # shared execution model types: signals, phases, sections
pkg/web/            # web dashboard, SSE streaming, session management
e2e/                # playwright e2e tests for web dashboard
scripts/            # utility scripts organized by function
scripts/ralphex-dk/ # Docker wrapper script (Python) with tests
scripts/codex-as-claude/ # codex wrapper for Claude-compatible output
scripts/copilot-as-claude/ # GitHub Copilot CLI wrapper for Claude-compatible output
scripts/gemini-as-claude/ # gemini wrapper for Claude-compatible output
scripts/agy-as-claude/ # Antigravity (agy) CLI wrapper for Claude-compatible output
scripts/pi-as-claude/ # pi wrapper for Claude-compatible output
scripts/hg2git/     # Mercurial-to-git translation script with tests
scripts/opencode/   # opencode wrapper scripts with tests
scripts/internal/   # internal dev/CI scripts (prep-toy-test, init-docker, etc.)
docs/designs/       # multi-story design documents, kept out of docs/plans/ because the runner treats files there as plans; finished ones move to docs/designs/completed/
docs/plans/         # plan files location
```

## Code Style

- Use jessevdk/go-flags for CLI parsing
- All comments lowercase except godoc
- Table-driven tests with testify
- 80%+ test coverage target
- Documentation: use `--flag=value` form for long CLI flags with values (not `--flag value`)

## Key Patterns

- Plan format: Checkboxes (`- [ ]` / `- [x]`) belong only in Task sections (`### Task N:` or `### Iteration N:`). The `Task` / `Iteration` keywords are structural tokens matched by `pkg/plan/parse.go` (`taskHeaderPattern`) and MUST stay in English even when plan content is written in another language — task titles and body text may be localized, but the section header keyword is fixed. Success criteria, Overview, and Context should not use checkboxes — they cause extra loop iterations. The task prompt handles them when present, but plan authors should avoid them.
- Completion rules live in two places: `pkg/plan` (`HasUncompletedCheckbox`, `FileHasUncompletedCheckbox`, `fenceTracker`) and `task_complete_fallback` in `scripts/copilot-as-claude/copilot-as-claude.sh`, which synthesizes `ALL_TASKS_DONE` on a clean Copilot exit. Every unchecked box in a Task section counts, with no exemption for text quoting `[ ]`/`[x]`; boxes inside fenced blocks are skipped. Fence rules: opener at any indentation; closer has the same character, a run at least as long, no info string, and indentation at most 3 beyond the opener, a tab counting as 4 columns. A task section ends at `##`, or at `#` once the title is set, followed by a space, a tab or end of line (`sectionHeaderPattern`), so `#123 ...` stays inside the task. Padding in both the fence and heading rules is ASCII space or tab only: the wrapper uses `[ \t]` rather than `[[:space:]]`, which matches Unicode spaces in a UTF-8 locale, and allows a trailing CR because `read -r` keeps it while Go's scanner strips it. `fence_skip` mirrors `fenceTracker` and the wrapper's heading checks mirror `ParsePlan`, so a change to either side must be made to the other, or the wrapper synthesizes a signal the task phase rejects, or withholds one it would accept.
- Plan file rename tolerance: two layers prevent the task phase looping when a plan file is renamed mid-run. (a) `make_plan.txt` does not ask the LLM to `git mv` the plan into `completed/` — the framework calls `MovePlanToCompleted` at end-of-run idempotently using `r.cfg.PlanFile`'s exact basename. (b) `planLocator.Path` (`pkg/processor/plan_locator.go`) and `MovePlanToCompleted` (`pkg/git/service.go`) probe an alternate-date-format basename (`YYYY-MM-DD-<slug>` ↔ `YYYYMMDD-<slug>`) both alongside the original path (in-place rename) and under `completed/`; the in-place alternate is probed before the `completed/` paths so a current renamed file wins over a stale completed copy. The dashboard's `loadPlanWithFallback` (`pkg/web/plan.go`) must follow the same order; it and `planLocator.Path` both take it from `plan.CandidatePaths` (`pkg/plan/altdate.go`), while `resolvePlanMoveTargets` keeps its own probes because it returns a source/destination pair against a caller-supplied `completed/` directory. `MovePlanToCompleted` also treats an alternate-named file in the original directory as the move source. `TaskPhase.HasUncompletedTasks` (`pkg/processor/phase/task.go`) treats `fs.ErrNotExist` from `ParsePlanFile` as "no uncompleted tasks" rather than "assume incomplete".
- Signal-based completion detection (COMPLETED, FAILED, REVIEW_DONE signals) — constants in `pkg/status/`
- Processor phase architecture: `Runner` in `pkg/processor/runner.go` coordinates mode sequencing only. Task, internal review, external review, finalize, and plan creation behavior lives in `pkg/processor/phase` and is injected through consumer-side interfaces in `pkg/processor`. Shared prompt rendering, executor retry/timeout policy, and plan location stay in `pkg/processor`; break handling and git snapshots are phase-owned shared support. Keep new phase behavior out of `Runner`; preserve late-bound setters through `phase.Deps`.
- Plan creation signals: QUESTION (with JSON payload), PLAN_DRAFT (full draft content), and PLAN_READY
- Streaming output with timestamps
- Progress logging to files
- Progress file locking (flock) for active session detection
- Watch-mode dashboard reactivates completed sessions on fsnotify Write events, resuming tailing from `Session.lastOffset` — recovery path for the flock race in `RefreshStates` that can prematurely mark a running session completed. `Session.Reactivate()` is idempotent and scoped to the written path; `loadProgressFileIntoSession` records `lastOffset` after the initial load so reactivation does not re-emit replayed events
- Live `--serve` session is never tailed (#474): `Dashboard.Start` calls `Session.markLiveOutput` before `Register`, because the `BroadcastLogger` already publishes every line and a watcher tailer on the same locked progress file would publish each one twice. `StartTailing`, `Reactivate` and the `updateSession` loader gate skip a marked session; `RefreshStates` still refreshes it. Two places clear the mark: `finishLiveOutput` (from `RefreshStates`, once the run releases its lock) also sets `loaded=true` under the same lock so the next discovery does not replay the file, and deliberately leaves `lastOffset` at 0, since a rerun started in the same second keeps the same `Started:` header and a non-zero offset would resume it mid-stream; `resetForNewRun` clears it for a new run on the same path. Consequence: an in-process dashboard never shows the earlier attempts that `NewLogger` preserves in a failed run's progress file
- SSE writes are bounded (#487): go-sse's `Joe` writes every event to each subscriber from one loop. It stores the event for replay and releases `Publish` before sending it to subscribers, so a subscriber that stops reading stalls the loop and the next `Publish` (every progress line under `--serve`) waits while the loop is busy. `handleEvents` wraps the writer in `sseClientWriter` (`pkg/web/server.go`), which sets a `defaultSSEWriteTimeout` (10s) deadline via `http.ResponseController` before every write and flush; the failed write makes Joe drop the subscriber. Each stalled subscriber can add a timeout per broadcast, a trickling reader can hold the loop longer, and replay to a new subscriber also runs in Joe's loop. The dashboard (`app.js` `onerror`) reconnects with a fresh `EventSource`, which sends no `Last-Event-ID`, so a reconnect requests the full retained history via `allEventsReplayer`. The wrapper must keep `FlushError` (go-sse picks it before `http.Flusher`) and pass non-flushers through so go-sse still answers 500. Relies on HTTP/1.1, where the TCP write deadline is simply rearmed by the next write after a quiet period (net/http also clears it at request end, so keep-alive reuse is unaffected). Under HTTP/2 the deadline is a stream timer that resets the stream when it fires, idle or not, so an established SSE stream would be reset after 10s without a write or flush; `Start` serves plain HTTP/1.1 via `ListenAndServe`
- Progress file fresh start: files ending in a `Completed:` footer are archived, their session record, phases file and plan state file (`pkg/session`) are deleted, and then they are truncated on reuse (a delete failure of any of them removes the new archive, keeps the log and fails `NewLogger`); files ending in a `Failed:` footer (written by `Logger.SetFailed` before `Close`) or with no footer preserve content and write a `--- restarted at ... ---` separator, so retried failed/aborted runs keep history. `SetFailed` is called in `cmd/ralphex.windows/main.go` for `r.Run` errors (including `ErrUserAborted`), dashboard start errors, and errors from `runWithWorktree`
- Completed-log archiving (#447): `archiveAndTruncateCompleted` (`pkg/progress/progress.go`) copies the completed log to `.ralphex/progress/history/<stem>/archive-<YYYYMMDD-HHMMSS>-<token>.txt` before truncating the canonical file, so a repeated `--review` no longer destroys the previous transcript. The copy is read from the still-locked fd through an `io.NewSectionReader`, written to a temp file and renamed into place; the canonical file is never renamed or reopened, so its flock keeps serializing concurrent runs on the same path. The timestamp comes from the archived run's own `Completed:` footer, not the archiving moment. The archive basename deliberately carries an `archive-` marker and **no** `progress-` prefix: `isProgressFile` (`pkg/web/watcher.go`) matches `progress-*.txt` and `DiscoverRecursive` walks the whole tree with `skipDirs` covering neither `.ralphex` nor `history`, so a prefixed archive would be discovered and replayed as a dashboard session of its own. `pruneProgressArchives` matches only `archiveNameRegex`, so foreign files and in-flight `.tmp` archives are never deleted. Order is archive → delete the session record, the phases file and the plan state file → truncate → prune: pruning last means a truncate failure rolls back to the starting log and archives (the three files stay deleted), where pruning first would delete the oldest archive to make room for one the rollback then withdraws. Retention is `maxProgressRuns` (10) total per canonical path — the live file plus 9 archives — and pruning is best effort: a removal failure warns through `Logger.Warn` after the header is written (so it lands in the new run's log) and lets the run continue, because every `NewLogger` caller treats an error as fatal and removing an open file fails on Windows. `removeProgressArchive` and `truncateProgressFile` are test seams for the failure paths
- `--codex` is an executor switch (not a new pipeline mode): sets `cfg.Executor = config.ExecutorCodex` so task, both reviews, and finalize run through `CodexExecutor`(s) with `MultiAgent=true` (enables `features.multi_agent`, registers the `reviewer` agent for spawn_agent calls). Forces `cfg.ExternalReviewTool = "none"` (codex-reviewing-codex is weak-signal self-review). `--pass-claude-md` (codex executor only) sets `CodexExecutor.PassClaudeMd = true`. The `Mode` enum is unchanged; the `Executors` struct uses role-named fields (`Task`/`Review`/`External`/`Custom`), and `buildCodexExecutors` wires one codex instance into both `Task` and `Review` when the resolved review model/effort matches task, or two distinct instances when they differ. Review prompts are shared with claude — the `{{agent:<name>}}` expansion in `pkg/processor/prompts.go` reads `cfg.AppConfig.Executor` and emits `Use the Task tool` (claude) or `spawn_agent(agent='reviewer', task='...')` (codex). Codex config is passed as additive `-c` overrides per invocation by `(*CodexExecutor).configOverrides()` in `pkg/executor/codex.go`, layered on top of the user's `~/.codex/config.toml` so user customizations are preserved. ralphex never writes to `~/.codex/`; for user-level CLAUDE.md it prints a one-time hint to `ln -s ~/.claude/CLAUDE.md ~/.codex/AGENTS.md`
- Shared reviewer contract: `reviewContextInstruction` (`pkg/processor/prompts.go`) is prepended by `formatAgentExpansion` to every `{{agent:<name>}}` body, for both executors and for local/global/embedded agent files alike. It supplies WHERE (the `git diff {{DEFAULT_BRANCH}}...HEAD` lead-in) plus five contract lines the agent body files do not carry: diff scope with a severity bar for pre-existing issues, read-only (the parent loop owns fixing), no sub-delegation, an evidence threshold, and the `NO ISSUES FOUND` sentinel. Go-side placement is deliberate and the non-overridability is the intended trade-off — a spawned agent's whole prompt is this lead-in plus its body, so a directive in `review_first.txt`/`review_second.txt` reaches only the root session and never the agent, and Go injection keeps the contract on users who replaced the embedded review prompts or wrote their own agents. Consequence to keep in mind: a custom agent written for a deliberately repo-wide sweep still gets the scope line, and the only escape is to drop `{{agent:<name>}}` and hard-code the invocation block inline (losing frontmatter model/agent-type support and the claude/codex shape switch). Reach is wider than the review phase — `expandAgentReferences` runs inside `replacePromptVariables`, so an `{{agent:}}` reference placed in `task.txt` or `finalize.txt` would carry the contract too; the embedded prompts reference agents only from `review_first.txt` and `review_second.txt`. The separate `Report findings only - no positive observations.` line is not part of the contract — it lives in `formatAgentExpansionClaude`/`formatAgentExpansionCodex`
- Session resume, record file (`pkg/session`): the session id of a running phase step is kept on disk in one record beside the progress file, and that record is the only place where the id survives a restart (the progress log never holds an id; the other restart state is the phases file, see Finished-phase skipping, and the plan state file, see Plan Creation Mode). Path: `progress-<stem>.txt` → `session-<stem>.json` (`progress.txt` → `session.json`); the name has no `progress-` prefix, so the dashboard ignores it. Version 1. `Store.Write` replaces it through a temp file and rename with mode 0600; the store does no locking, so the caller holds the progress flock. The temp name is fixed per record (`session-<stem>.tmp`, the record name with `.tmp` in place of `.json`), not random: a forced stop before the rename leaves a copy with the session id, so the next `Write` replaces it and `Clear` deletes it. Do not sweep `session-*.tmp` instead — other progress files in the same directory write under their own locks. `Store`, `PhasesStore` and `PlanStateStore` share this write, delete and discard code through the embedded `recordFile` (`pkg/session/session.go`). A session id must have the UUID form on write and on read, so an id from a file can never act as a CLI flag; `Read` deletes a corrupt, unknown-version or malformed-id file and returns an error wrapping `ErrDiscarded` (a failed delete of the record or its temp copy returns the delete error instead). The command identity is `session.CommandName` (the `execx.BaseName` of the configured command, so a path change does not matter); `ClaudeExecutor.CanResume` compares the command with `execx.BaseName` too. `pkg/progress` deletes the record (and the phases file and the plan state file) after it archives a completed log and before the truncate; a delete failure removes the new archive, keeps the log with its `Completed:` footer and fails `NewLogger`. `main.go` wires the store with `SetSessionStore` in `createRunner`. The phases below write and read the record through `sessionRound`
- Session resume, match rules: `Record.Mismatch(State)` first requires the known version and a UUID-form session id, then compares phase, step key, executor, command identity, plan hash, branch, base ref (the review base of the diff: `--base-ref`, config or detected default branch; `Config.baseRef()` in `pkg/processor/runner.go` is the single source for both the prompt and `toPhaseConfig`, and falls back to `master` when `DefaultBranch` is empty, so the resume check never skips the merge base while the prompt diffs against `master`), base commit (the merge base of the base ref and HEAD) and HEAD, and returns `""` or a reason without values or ids; an empty plan hash, branch or base ref on both sides matches, an empty HEAD on either side does not, an empty base commit on either side does not while a base ref is set (`base commit unknown`), and plan file, start time and timeout flag are not matched. `sessionRound.restore` runs once per round: a match resumes the recorded id with the phase's resume prompt and logs `resuming the interrupted <phase> session of the previous run` (a round with a continuation prompt, set by `withContinuation`, sends that prompt, logs `continuing the <phase> session` and resets the timeout flag, because a reply of the user is a new turn); a mismatch (or an unreadable plan or branch, a discarded or unreadable file) clears the record and logs `previous <phase> session not resumed: <reason>`, never a value or an id. It reads HEAD once more before it accepts the match (the first read comes before the record, plan and base reads, so a commit made during them would otherwise leave a stale HEAD that still matches; the newer value becomes `startHead`). `mergeBase` and `headHash` read stdout only (`runStdout`), because a stderr warning such as an ambiguous refname would otherwise become part of the saved hash; `BranchReader.MergeBase` passes the ref to `git merge-base` unchanged, as the review prompt passes it to `git diff <ref>...HEAD`; `currentBranch` reads the full `symbolic-ref HEAD` and strips `refs/heads/` rather than using `--short`, because `--short` prints `heads/topic` while a tag named `topic` exists (`hg2git.sh` supports both forms; a copy made before the full form existed rejects `symbolic-ref HEAD` with exit 128 and `unsupported arguments` on stderr, and another wrapper may reject it with any exit code and no output, so `currentBranch` retries with `symbolic-ref --short HEAD` after any full-form failure except the detached marker `not a symbolic ref`, and returns the error of the first call when both fail, unless the short call reports the detached marker). An unreadable merge base gives an empty value that never matches a record holding one, so a moved base ref starts a new session; `scripts/hg2git/hg2git.sh` translates `merge-base` to `ancestor(., <ref>)`, the ancestor its `diff` uses, and `docs/hg-support.md` tells users to copy `hg2git.sh` again after an upgrade, because an old copy lacks `merge-base`: its reviews log `base commit unknown` and never resume, and finished-phase skipping never skips the phases after `task`
- Session resume, shared round (in process): a step that retries in the same process (rate-limit `--wait` retry, transient `claude_retry_patterns` match, session timeout) resumes its own session instead of repeating its research. `sessionRound` (`pkg/processor/phase/round.go`, one step and one session, phase-neutral) wraps the executor; each phase passes `round.Run` to the policy, so `Executor`, `Policy` and `retryPolicy` are unchanged. The first call uses a new id (`NewSessionID()`; codex assigns its own and ralphex reads it from the stderr banner, matching only a whole-line `session id: <uuid>` field so a `workdir:` path that contains the text cannot supply another session's id; codex prints the workdir unescaped, so a cwd whose name holds a line break could forge a whole `session id:` line ahead of the real one, and `processStderr` then does not record the banner id, send it to the rollout tailer or report it through `SessionSpec.OnStart` (`workdirHasLineBreak`, decided before the child starts; it checks both the `os.Getwd` path, which can be a logical `$PWD` path, and its symlink-resolved physical path, and is also true when the cwd is unreadable) — the round keeps no id and starts a new session each time) with the full prompt; later calls use `SessionSpec{ID, Resume: true}` (`--resume <id>` for claude, `codex exec ... resume <id> -`) with the short resume prompt of the phase, or with the continuation prompt of the round (`withContinuation`; a round drops it when it starts a new session, which gets the full prompt, and the retries of that session send the resume prompt). A timed-out session is resumed once (`noteTimedOut`), then dropped. A rate-limit `--wait` retry runs inside one `policy.Run` call, so the round itself records `HEAD` when a run returns a `LimitPatternError` (after the failed attempt, so the session's own commits count as unchanged) and starts a new session with the full prompt when `HEAD` moved or cannot be read before the resume (the round keeps `startHead`, the `HEAD` its current session started at — a missing-session fallback also refreshes it, and so does a rate-limit retry that has no session id to resume, whether or not `HEAD` moved since the limit was recorded, because the fallback starts at the current `HEAD`); the check is off when no git checker is wired. A resume that fails with a missing-session message (`No conversation found`, `no rollout found for thread id`) in `Result.DiagnosticText` falls back to a new session with the full prompt under its own fresh session timeout, and logs `previous <phase> session no longer exists, starting a new session` (also when no store is wired). Only `DiagnosticText` is read: the codex executor fills it from a prefix-gated (`ERROR:`) stderr line that also names the session id being resumed and arrives before the session banner (after the banner the thread exists, and command output echoed on stderr could quote the marker and the id from `CODEX_THREAD_ID`), never from the raw stderr tail in `Error`, which echoes model text; tool output echoed on stderr cannot carry the id generated for the round. The claude executor hides the CLI's `No conversation found ...` line from `OutputHandler` on a resume run (kept in `DiagnosticText`), so the fallback log line carries no session id. It strips configured `-r` (also attached as `-r<id>` or ending a cluster), `--continue`, `--fork-session` and `-c` (also inside short-flag clusters such as `-cp`, `-cd` and `-pr<id>`, parsed like claude: boolean letters `c`,`p`,`v`,`h` one by one, any other letter takes the rest of the token), after any `--` separator, when it injects `--session-id`/`--resume`, because claude rejects the combination and `--fork-session` would change the id. A resume attempt whose own context is canceled or expired, or whose error wraps `context.Canceled`/`context.DeadlineExceeded`, never falls back, because the message may be a by-product of the kill; the policy reports it as a timeout and the next call resumes again. The fallback session runs under its own fresh timeout, which `retryPolicy` cannot see (its deadline started earlier), so the round marks the result `Fallback` and sets `FallbackTimedOut` from the fallback's own context, and `runWithSessionTimeout` reads that verdict instead of `childCtx.Err()` — otherwise a successful fallback that ran past the earlier deadline would lose its signal and be reported as timed out. The fallback context is canceled by a Ctrl+\ break of the call context (`Canceled` only, not the earlier session `DeadlineExceeded`). ralphex never adds `--no-session-persistence`. On codex resume `tailRolloutFile` starts at the rollout file's current size so earlier output is not replayed; the offset applies only when the banner id equals the resumed id, so a new session started instead is read from the start
- Session resume, who resumes what: the phase calls `Done()`, which clears the record, when its step really finished; the round never decides that alone. A round persists only when it has a `roundStore` (`newRoundStore`, built from `Deps.Sessions`, `Deps.Branch` and the plan file; nil when the store or the branch reader is missing), a git checker (no HEAD, no record could ever match) and an executor that can resume (`CanResume()`); otherwise it behaves as an in-process round that holds the id in memory only. Persistence is best effort: a failed write, read or clear logs a warning without an id and the run continues. A restart skips the phases that the phases file records as finished (see Finished-phase skipping) and the first unfinished phase resumes its own session when the record matches. A canceled context keeps the record in every phase, so the next process can resume; a wrapper can exit 0 with an empty result after a SIGTERM, so a phase returns the context error before it calls `Done()`. The other interrupts differ per phase (see below); finalize is the one phase that also ends its record on an executor error. Step keys and rules per phase:
  - Review (`ReviewPhase.newRound`): `first-pass` for `First`, `loop` for the pre-external `Loop` and `loop-post-external` for the post-external `Loop` (no iteration number, because after a restart `Loop` starts at iteration 1 and the HEAD match already separates iterations). Each new round (each `Loop` iteration, both `Loop` calls) gets a new id. `Done()` follows a FAILED or review-done signal, a normal iteration end, a round dropped because HEAD moved or is unknown, a claude session timeout in `First` that continues, and `Loop` running out of iterations; a timed-out `Loop` iteration keeps its round (`afterTimeout` → `noteTimedOut`) unless HEAD moved or cannot be read, because a finished round cannot be ruled out, and `Loop` re-checks `HEAD` before each retry iteration too. `First` calls `noteTimedOut()` before it returns the codex timeout error, so the record holds `timed_out=true`. A restart skips finished phases, so an interrupted `Loop` step is reached without `First` running; `First` therefore does not clear the record, and the loop session can resume. One case remains: when the phases file is missing or does not match, `First` still runs first and clears a record of a later step
  - Task (`TaskPhase.newRound`, `task.go`): every task iteration runs through the same `sessionRound` with step key `task-<position>` (the first task with an unchecked box), so each task starts a new session and only the same interrupted current task resumes, with `resumeTaskPrompt` (it tells the session to read the plan again and to check `git status` and the files before it relies on earlier work). The plan hash is `taskPlanHash` (`round.go`, `withTaskIdentity()`): SHA-256 of the plan with `plan.NormalizeCheckboxes` applied, because the task session ticks its own boxes and a raw hash would never match after a partial tick; any other text edit of the plan changes it. A task record carries no base ref and no base commit (a task session reads no review range, and a VCS wrapper without `merge-base` would otherwise block every resume). `Run` keeps one round across iterations and checks position, plan hash, branch and HEAD before each kept round runs again, so an in-process FAILED or timeout retry follows the same rules as a restart. A Ctrl+\ pause drops the in-memory round but keeps the record, so the next iteration applies the restart match; a round that cannot persist (no store, no git) starts fresh after a pause. `Done()` follows a normal iteration end, a completion signal, an exhausted FAILED retry and a dropped round; pause, abort, canceled context, executor or pattern error, timeout and an interrupted sleep keep the record. `TaskPhase.Run` starts no session when no task is open (`all tasks already completed, skipping task execution`)
  - Plan creation, external review and finalize: each phase builds its round through `newRoundStore` options, sends its own resume prompt (`resumePlanPrompt`, `resumeCodexReviewPrompt`, `resumeEvalPrompt`, `resumeFinalizePrompt`, none of which demands a signal by itself) and logs with its phase name (`resuming the interrupted plan session of the previous run`). Step keys: `iteration` (one round per plan iteration; a timed-out iteration keeps its round for the retry; design creation uses `design-iteration` with `resumeDesignPrompt`, see Design Mode), `codex-review`, `claude-eval` and `claude-eval-custom` (`evalStep(tool)`: the evaluation after codex or after a custom script, so a session never resumes after the tool changed) and `finalize`; the custom review script has no round and no record. Plan creation keeps the hash of the plan description (`withDescriptionHash`, `textHash`), because no plan file exists yet, and no base ref or base commit (`withoutBaseRef`), because plan mode would otherwise get `master` and a repo without it would never match. A QUESTION or PLAN_DRAFT keeps the record while the user replies, and the round of the next iteration restores it and sends a continuation prompt (`planAnswerPrompt`, `planAcceptPrompt`, `planRevisePrompt`, each ending with `resumeCompletionRules`), so one session continues in one process and after a restart. It calls `Done()` on PLAN_READY, a FAILED signal, a rejected draft, an output with no signal and the maximum iterations; an executor error, a canceled context, an input error and a timeout keep the record. A mismatch, a refused resume, a wrapper that cannot resume and a round with no store or no git start a new session with the full prompt (plus the revision feedback), which reads the Q&A from the progress file. Only the `ModePlan` and `ModeDesign` runners get the store, the branch reader and the git checker, through `setRestartStores` (`cmd/ralphex.windows/main.go`); `--plan-review` keeps no record. The codex review step records executor `codex` and the codex command whatever the phase executor is (`withCodexExecutor`), runs with no session timeout, calls `Done()` when output came back (also empty output), `noteTimedOut()` on a timeout (the retry iteration resumes it once from the record) and keeps the record on an error or a canceled context. The phase checks the context right after the codex call, so partial output of a canceled call never starts the evaluation round, whose record would replace the codex record. A manual break clears the record of the running step (`endOnBreak`). The evaluation records the review executor and calls `Done()` at its end, also on a timeout, because the retry runs the codex review again and a resumed session would never see the new output. Order rule: at iteration 1, before the codex step, `pendingEvaluation` asks the evaluation round `Pending()`. It peeks at the record (`roundStore.holdsStep`, read only) and restores only a record of its own step, because the codex step would delete the evaluation record as `step changed`. A pending evaluation runs in a resume-only round (`withResumeOnly`), which never starts a new session, because the codex output died with the old process: a refused resume (`previous <phase> session no longer exists`), a HEAD that moved during a `--wait` retry (`previous <phase> session not resumed: HEAD changed`) or a missing id clears the record and returns `errSessionLost`, and the iteration continues with the codex step. A pending evaluation sets `outcome.HadFindings = true` whatever it returns, and so does an evaluation record of the same step that no longer matches (its session may have committed fixes, which moves HEAD), while a record of another tool's evaluation step does not and takes no part in stalemate counting, because no snapshot shows the state before the killed session edited files; counting starts at the next iteration. Finalize keeps `origin/<baseRef>` (`withOriginBaseRef`, which strips an `origin/` prefix the detected default branch already has: the rebase target of `finalize.txt`, from the same `Config.baseRef()` value that fills `{{DEFAULT_BRANCH}}`) and its merge base, so a changed `--base-ref` or `default_branch` and an unreadable target start fresh. It resumes only while HEAD is unchanged, so a finalize that died after its rebase or squash starts fresh (backlog `20261206-finalize-restart-after-head-moved.md`). It calls `Done()` on every end except a canceled or expired context, and a timed-out finalize logs `finalize step timed out (non-blocking)`. `Config.sessionTimeout()` gives plan creation, the evaluation, finalize and the review phase one value, which also bounds the replacement session after a refused resume
- Session resume, codex wrapper contract: `CodexExecutor.CanResume()` is true for every `codex_command`, and ralphex does no wrapper detection. A wrapper such as `codex-agrouter.sh` must forward `exec <options> resume <id> -` to codex; a wrapper that drops those arguments starts a new session that gets only the short resume prompt, or only the continuation prompt after a plan reply (`--plan` resumes after each reply, not only on a retry). Claude resumes only with the real `claude` CLI and `agrouter ... exec claude` (`ClaudeExecutor.CanResume()`); `*-as-claude` wrappers never resume and start every call with the full prompt. The external codex review in default claude mode uses a `*executor.CodexExecutor` too (`buildExternalCodexExecutor`), so it shares that contract
- Session start report: `SessionSpec.OnStart` (optional) gives the caller the session id during a run, at most once, and the call returns before `RunSession` returns. Claude reports `spec.ID` on the caller goroutine before the process and the idle timer start, also when the start then fails; an empty id gives no report. Codex reports the trusted banner id from the stderr reader goroutine, so the callback must return quickly; there is no report without a banner id, with an untrusted banner or after a start error. Only `sessionRound` sets `OnStart` (`round.go`, in the resume call and in the new-session call), and every phase that keeps a record runs through it, so the record is written from the callback; the callback reads no round field, because the codex call runs on the stderr reader goroutine
- Finished-phase skipping: a restarted run of the same plan, mode, branch and executor skips the phases that the previous run finished, with one `skipping <phase>: finished in the previous run` log line each. It works together with session resume: a restart first skips the finished phases, then the first unfinished phase resumes its own session when the session record matches (see the Session resume bullets above). `FinishedPhases` (`pkg/processor/phase/finished.go`) is built in `NewWithExecutors`, kept on the `Runner`, and the runner only calls `Skip(name)` before and `Done(name)` after each phase (`runFinishable`, `runExternalReview`, `runFinalize`, `pkg/processor/runner.go`). The record is `phases-<stem>.json` beside the progress file (`progress.txt` gives `phases.json`), kept by `session.PhasesStore` (`pkg/session/phases.go`): mode 0600, temp file and rename, no locking (the caller holds the progress flock), no `progress-` prefix so the dashboard ignores it, its own version 1 (the session record stays at version 1), and `main.go` wires it with `SetPhasesStore(session.NewPhasesStore(log.Path()))` beside `SetSessionStore`. `Read` deletes an unusable file and returns `ErrDiscarded`, like the session record. Phase names in run order: `task`, `first-review`, `review-loop`, `external-review`, `post-external-review`, `finalize`; a mode uses the part of the order that it runs. Run-level fields are the version, mode and executor kind (`claude` or `codex`, for the task and internal review executors); a mismatch ignores the file, logs the reason and deletes it. Each entry keeps phase name, plan path, plan hash (`planFileHash`, the same as the session record), branch, HEAD at the end of the phase and finish time; every entry after `task` also keeps the review base ref and its base commit (the merge base through `BranchReader.MergeBase`), and `external-review` also keeps `had_findings` and the effective tool (`codex` or `custom`, from `ExternalReviewPhase.Tool()`). The file is a contiguous prefix of finished phases: before a phase runs, every entry from that phase onward is cut, so once one phase runs all later phases run, because it may have made commits. The guard per entry: plan path and hash equal (the path too, because `progressFilename` can map two plans with one basename to one log, so equal contents in two plans must not skip), branch equal, HEAD equal or an ancestor of the current HEAD, and for entries with a base ref the same ref and the same current merge base (an empty base commit on either side is a mismatch while a base ref is set), and for `external-review` the same effective tool. The ancestor test is `MergeBase(recorded) == recorded`, so a commit made outside ralphex still skips (question 9 of the design) and a rewrite does not. An unreadable plan, branch, HEAD or merge base is a mismatch, and the log line `not skipping <phase>: <reason>` names no value. A restart after `external-review` takes `had_findings` from the entry, so the post-external review runs exactly as in the first run. The cut fails closed: it must succeed before a phase runs, so `Skip` returns the error, the runner stops with it without running the phase, and the failed run keeps the file as it was; a stale entry left on disk could let a later run that restores the old plan skip phases. Recording is best effort and only warns, and a phase that is not recorded (`gap`, `Unfinished()`) blocks the entries after it so the file stays a prefix. Only a clean finish is recorded: `ExternalReviewOutcome.Completed` is false after a manual break (`Run` returns nil there), an error, tool `none` and a loop in which every iteration timed out (an empty tool output still counts as a finish); `ReviewPhase.FirstOutcome` (`First` is a thin wrapper) is false when the claude session timed out and the run goes on, while a first pass with no review-done signal is a finish because `review_first.txt` stays silent after fixes; `runFinishable` records a phase only when its run reports completed; `FinalizeOutcome.Completed` (from `FinalizePhase.RunOutcome`, `Run` is a thin wrapper) is false when finalize is disabled, after an executor or pattern error and after a `FAILED` signal; a canceled context records nothing, because a killed wrapper can exit 0. A planless run (`--review` or `--codex-only` with no plan file) is valid: plan path and hash are both empty and two empty values match, while a set plan path with an unreadable plan is never recorded. A `Completed:` log that `NewLogger` archives also loses its phases file in `archiveAndTruncateCompleted` (a failed clear withdraws the archive like a failed session-record delete), so a new `--review` run on that path runs every phase; a failed or interrupted run keeps the file. Known limit: the plan hash is compared with the plan at restart time, so if a later phase edits the plan file the earlier entries no longer match and those phases run again; the task phase then starts no session when every task is ticked. That is the second part of this feature: `TaskPhase.Run` returns at once with `all tasks already completed, skipping task execution` when `HasUncompletedTasks()` is false (no unchecked task, no plan path, or a plan file that no longer exists because it is archived), while an unparseable plan still counts as open, so the loop runs. Runner tests therefore use a plan with one open task and `newTickingExecutor`, whose first call ticks the plan like a finished task session; a mock that only returns the completion signal on an open plan makes the loop continue
- Codex review-phase directives: `prependCodexReviewGuidance` (`pkg/processor/prompts.go`) injects a `=== Codex orchestration directives ===` block through `promptBuilder.FirstReviewPrompt` and `promptBuilder.SecondReviewPrompt` when `cfg.isCodexExecutor()` is true (no-op for claude). Covers two codex multi_agent quirks: (a) spawn_agent must pass only `agent` and `task` — `fork_context=true` with explicit `agent_type` is rejected by the codex API; (b) on a `wait_agent` timeout for a sub-agent that died mid-tool-call, re-spawn that agent ONCE then proceed with partial results. Section-level injection works for embedded and customized review prompts alike; `phase.ReviewPhase` consumes the final prompts.
- Codex task-phase skill-conflict directive: `prependCodexTaskGuidance` (`pkg/processor/prompts.go`) injects the `=== Codex task-execution directives ===` block (`codexTaskGuidance`) through `promptBuilder.TaskPrompt` when `cfg.isCodexExecutor()` is true (no-op for claude). `phase.TaskPhase` consumes the final prompt. It tells codex that ralphex's task prompt is authoritative and a conflicting auto-activated skill from `~/.codex/skills/` must not be followed. Deliberately generic (names no specific skill); a soft prompt-level mitigation, not a hard guard — codex 0.133.0 has no per-invocation skill-disable flag. Task-phase only
- Codex output streaming: codex has no `stream-json` equivalent, so assistant message text + tool dispatch land only in the session rollout file at `~/.codex/sessions/<y>/<m>/<d>/rollout-<ts>-<session-id>.jsonl`. `CodexExecutor.Run` extracts the session id from the stderr header banner (`extractSessionID` + buffered `sessionIDCh`) and spawns `tailRolloutFile` to follow it. `formatRolloutEvent` forwards two rollout record types: assistant message text (`formatAssistantMessage`) and reasoning-summary titles (`formatReasoningSummary`, `**`-stripped). `function_call` and `custom_tool_call_output` records are skipped as tool-machinery noise. Reasoning is taken from the rollout — NOT the live stderr reasoning stream — on purpose: codex 0.144+ echoes loaded skill/tool markdown verbatim onto stderr, and skill headers (`**Detect stale base:**`) are shape-identical to genuine reasoning titles, so no text-shape stderr filter can separate them; the rollout's typed `reasoning` records never carry that echo. `tailCtx` is canceled after stdout EOF so the tailer drains once more and exits; an id still queued at that moment is tailed too, so a very short run keeps its output
- Codex stderr filtering: `shouldDisplay` (`pkg/executor/codex.go`) forwards ONLY codex's resolved `model:`/`sandbox:`/`reasoning effort:` header lines, and only on the executor's first `Run()` call (`headerEmitted atomic.Bool`), so users see what codex resolved from `~/.codex/config.toml`. Everything else on stderr is suppressed — per-iteration startup banner, exec output, hook lifecycle lines, and the reasoning stream (which comes from the rollout instead; see above). The ralphex-side banner (`printExecutorInfo`, `cmd/ralphex.windows/main.go`) emits `sandbox:` (and `model:` / `reasoning effort:` when `codex_model` / `codex_reasoning_effort` are set; empty values skipped)
- Claude subagent progress: newer Claude Code streams Task-tool subagent activity as `system` events with subtype `task_started`/`task_progress` (no text block, so `extractText` drops them) — this is why a multi-agent review phase used to go silent for the whole agent run. `ClaudeExecutor.parseStream` (`pkg/executor/executor.go`) synthesizes a `  <description>` heartbeat line from those events via `subagentLine` and forwards it to `OutputHandler` only (not into `output`/`recentText`/`signal` or the `diagnostics` window). Only the description is shown — the subagent type and tool name are deliberately omitted: stock config runs every review agent as `general-purpose` so a `[general-purpose]` prefix would be pure noise (only user-customized agents with `agent:` frontmatter carry distinct types), and the description already names the action ("QA review of branch", "Running tests"). `task_started` (the agent's task title) is unthrottled; `task_progress` (per step) is throttled to one per `subagentProgressInterval` (10s) so parallel agents don't flood. Completion (`task_updated`/`task_notification`) is not surfaced — without an agent label a bare "done" is ambiguous across parallel agents. The model's own text is never throttled. `nowFn` (unexported, defaults to `time.Now`) makes the throttle window deterministically testable. Only Task-tool SUBAGENT activity is surfaced this way — a skill that runs INLINE in the main session (e.g. `/smells` on a small change) does its Read/Bash tool calls in the main session with no `task_*` events, so those stretches stay quiet by design
- Debugging claude/codex executor streaming: to learn what the real upstream CLIs emit (stream-json shapes, stderr format, rollout records), run controlled experiments in a fresh agterm session — `agtermctl session new --wait --command "zsh -lc '<cli> ... > out 2> err'"` — and inspect the captured files. Nested `claude`/`codex` launched from the agent's OWN tool shell is blocked by the auto-mode classifier, so a separate agterm session is the only way to capture real streams. Useful captures: `claude --dangerously-skip-permissions --output-format=stream-json --verbose --print` (subagent `system/task_*` events, `parent_tool_use_id`); `codex exec --sandbox read-only` stderr (header banner, `**bold**` reasoning, `exec` output echo) plus its rollout file at `~/.codex/sessions/<y>/<m>/<d>/rollout-*-<session-id>.jsonl` (typed `reasoning` / `message` / `custom_tool_call_output` records — the clean source of truth). Gate this whole approach on `AGTERM_ENABLED` (only usable when running inside agterm)
- `--plan-model`/`--task-model`/`--review-model` resolve per-phase model/effort. `plan_model` falls back to `task_model`; `review_model` falls back to `task_model`. `--design-model`/`design_model` selects design creation and falls back to the plan spec (see Design Mode). Claude mode injects `--model`/`--effort` into `claude_command`. Codex mode: `ResolveCodexModelEffort` (`pkg/processor/executor_factory.go`) resolves the `model[:effort]` spec against `codex_model`/`codex_reasoning_effort` defaults; `buildCodexExecutors` builds a separate review `CodexExecutor` when review differs from task. `max` effort does not exist in codex — kept default, `maxDropped` reported, `codexModelBanner` / `codexPlanBanner` (`cmd/ralphex.windows/main.go`) warns
- Story start (`--story`, `runStoryMode` in `cmd/ralphex.windows/main.go`): it only builds the plan description with `pkg/design` and then runs `runPlanMode` (mode `plan`). Porting rule: `pkg/design` is a port of the autopilot `design.py` and must accept exactly the files that the driver accepts, so keep the Python `re`/`str` semantics (`pytext.go`; its own fence rules, not `fenceTracker` of `pkg/plan`) and add a test for each difference. Epic commit rule: `EpicFile` (absolute, empty outside the repository) goes as a companion to `CreateBranchForPlan`, `CreateWorktreeForPlan` and `CommitPlanFile`; it does not block the branch, is committed with the plan by a pathspec commit on the story branch, the story worktree or the current feature branch, and never on the default branch or a detached HEAD. Progress file: `progress-story-<epic file name without .md>-<id>.txt` (`progress.Config.Stem`)

### Finalize Step

Optional post-completion step after successful review phases. Triggers on `ModeFull`, `ModeReview`, `ModeCodexOnly`. Disabled by default (`finalize_enabled`). Runs once, no signal loop — best effort (failures logged, don't block success). Default behavior when enabled: rebase commits onto default branch, optionally squash, run tests.

Key files:
- `pkg/processor/phase/finalize.go` - `FinalizePhase.Run()` method called at end of review modes
- `pkg/config/defaults/prompts/finalize.txt` - default finalize prompt

### Custom External Review

Custom scripts instead of codex for external review (`external_review_tool = custom`, `custom_review_script`). Script gets the prompt file path as its single arg, outputs findings to stdout for Claude to evaluate.

- `{{DIFF_INSTRUCTION}}` expands per iteration: first `git diff main...HEAD`, subsequent `git diff` (uncommitted only)
- `max_external_iterations` 0 = auto, `max(3, max_iterations/5)`
- `review_patience` stalemate detection: terminates after N consecutive no-commit rounds (0 = disabled)
- `session_timeout`/`idle_timeout` (see Configuration): in default Claude mode neither applies to external codex/custom review; under `--codex` `session_timeout` covers every executor call
- Manual break: Ctrl+\ pauses task phase (on continue the same task resumes its session when plan hash, branch and HEAD still match, so an edit of the plan text starts a fresh session that re-reads the plan), terminates external review immediately. Break channel is repeatable (send-on-channel, not close-once); `SetPauseHandler()` sets the task pause callback. Not on Windows
- `codex_enabled = false` backward compat: treated as `external_review_tool = none`

Key files:
- `pkg/executor/custom.go` - CustomExecutor for running external scripts
- `pkg/config/defaults/prompts/codex_review.txt` / `custom_review.txt` / `custom_eval.txt` - external review prompts
- `pkg/processor/prompts.go` and `pkg/processor/prompt_builder.go` - `getDiffInstruction()`, `buildPreviousContext()`, prompt assembly
- `pkg/processor/phase/external_review.go` - tool selection and external review loop

### Alternative Providers for Claude Phases

`claude_command`/`claude_args` replace Claude Code with any `stream-json`-compatible CLI. Included wrappers: `scripts/codex-as-claude/codex-as-claude.sh`, `scripts/copilot-as-claude/copilot-as-claude.sh`, `scripts/gemini-as-claude/gemini-as-claude.sh`, `scripts/agy-as-claude/agy-as-claude.sh`, `scripts/opencode/opencode-as-claude.sh`, `scripts/pi-as-claude/pi-as-claude.sh`. Wrappers must ignore unknown flags gracefully (`*) shift ;;`) — default Claude flags may still be passed via config fallback. See `docs/custom-providers.md`. A `*-as-claude` wrapper never resumes a session (`CanResume()` is false for it), so every call sends the full prompt; the codex executor resumes with any `codex_command` that forwards `exec <options> resume <id> -` (see Session resume, codex wrapper contract).

Env vars:
- Codex: `CODEX_MODEL`, `CODEX_SANDBOX`, `CODEX_VERBOSE`
- Copilot: `COPILOT_MODEL`, `COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN`
- pi: `PI_PROVIDER`, `PI_MODEL`, `PI_THINKING`, `PI_VERBOSE`, `PI_EXTRA_ARGS`
Copilot wrapper: native autopilot mode — `--autopilot --no-ask-user --allow-all` for task/review, `--autopilot --allow-all` for plan runs (so `QUESTION` signals surface).
pi wrapper: line-buffers pi's token-level text deltas so `<<<RALPHEX:...>>>` signals land intact in one `content_block_delta`; suppressed events emit empty keepalive deltas so `idle_timeout` doesn't fire during silent tool runs; literal `<<<RALPHEX:` on re-emitted stderr is neutralized to `<<< RALPHEX:`; the prompt reaches pi via stdin (temp-file redirect), never argv; translation jq runs in the background with an interruptible `wait` so the TERM-forwarding trap fires while pi is alive. Task/review phases only — plan creation mode has no pi adapter.

### AWS Bedrock Provider (Docker Wrapper Only)

`scripts/ralphex-dk.sh` supports AWS Bedrock as a Claude provider (`--claude-provider bedrock` / `RALPHEX_CLAUDE_PROVIDER`). See `docs/bedrock-setup.md`.

Key functions in `scripts/ralphex-dk.sh`:
- `get_claude_provider()` - returns provider from CLI flag or env var
- `build_bedrock_env_args()` - builds docker -e flags for BEDROCK_ENV_VARS
- `export_aws_profile_credentials()` - exports credentials from AWS profile
- `validate_bedrock_config()` - validates bedrock config, returns warnings

### Docker Socket Support (Docker Wrapper Only)

`--docker` flag (or `RALPHEX_DOCKER_SOCKET`) mounts the host Docker socket for testcontainers. Socket path from `DOCKER_HOST` (unix://) or `/var/run/docker.sock`; GID auto-detected and passed via `DOCKER_GID`. Missing socket = fail-fast error.

Key functions in `scripts/ralphex-dk.sh`:
- `is_docker_enabled()` - checks CLI flag and `RALPHEX_DOCKER_SOCKET` env var
- `resolve_docker_socket()` - resolves socket path from `DOCKER_HOST` or default
- `get_docker_socket_gid()` - detects socket file GID via `os.stat()`

### Docker Network Mode (Docker Wrapper Only)

`--network MODE` flag (or `RALPHEX_DOCKER_NETWORK`) passes `--network <value>` to `docker run` — lets the container reach docker-compose services on localhost.

### CLI Refresh at Container Start

The Dockerfile installs claude/codex unpinned, so a published tag freezes both at whatever npm served on that build (#410). Since they ship far more often than ralphex is tagged, a stale image silently resolves a short model alias (`sonnet`) to an older model rather than failing. Claude's own updater cannot apply here: npm installs it root-owned under `/usr/local/lib/node_modules` and the container runs as `app`, so the check only prints a startup notice — hence `ENV DISABLE_AUTOUPDATER=1` in the Dockerfile. The refresh is opt-in (`RALPHEX_CLI_UPDATE`): the base `ralphex` image leaves it off so authors building on it get no surprise npm install, network call, or version drift at start; `Dockerfile-go` bakes `ENV RALPHEX_CLI_UPDATE=1` so the wrapper's default image (`ralphex-go`) stays current.

`update_cli_tools()` in `scripts/internal/init-docker.sh` runs `npm install -g @anthropic-ai/claude-code@latest @openai/codex@latest` at start when the refresh is enabled, as root, before baseimage drops to `app`. Usually ~5s, bounded by `CLI_UPDATE_TIMEOUT` (90s) plus `--fetch-timeout=20000 --fetch-retries=1` — npm's own defaults (300s fetch-timeout, 2 retries) would let a black-holed registry stall every start for minutes. Best effort by design: install failure or deadline leaves the baked versions in place and returns 0. npm exit 0 does not imply working CLIs, so both are smoke-checked via `cli_version()` (bounded by `CLI_SMOKE_TIMEOUT`, 20s); the install replaces the baked packages in place, leaving no fallback, so a broken or hung CLI is reported loudly (pointing at re-running without `RALPHEX_CLI_UPDATE`) rather than failing later unexplained.

Every `timeout` here passes `-k "$CLI_KILL_GRACE"`. Busybox `timeout` sends only SIGTERM by default, and a process ignoring it runs to completion **and exits 0** — so a bare `timeout` would neither bind the deadline nor report the overrun as a failure.

`run_cli_install()` and `cli_version()` exist as stub seams: both wrap a `timeout` that execs a real binary, so a shell-function `npm`/`claude` stub would not intercept and the suite would install for real on the test machine. `cli_update_enabled()` gates on `RALPHEX_CLI_UPDATE` (opt-in, off by default; truthy `1`/`true`/`yes`), lowercasing and stripping whitespace to match `is_docker_enabled()` in `scripts/ralphex-dk.sh`. `build_base_env_vars()` there forwards a host-set `RALPHEX_CLI_UPDATE` into the container; when unset it forwards nothing, leaving the image's own default in charge (off for base, on for `ralphex-go`). The `--help` path pins `RALPHEX_CLI_UPDATE=0` on its own `docker run`, overriding a forwarded opt-in or the baked go-image default: the entrypoint is `/init.sh` and runs `/srv/init.sh` whatever command it is given, so rendering help would otherwise trigger the install.

Exercised by `scripts/internal/init-docker_test.sh` via the `INIT_DOCKER_SOURCE_ONLY` guard — CI runs it as the "test container init script" step in `.github/workflows/ci.yml`; locally run it by hand (`sh scripts/internal/init-docker_test.sh`), since no make target invokes it. `CLI_UPDATE_LOG` exists so that suite does not write to the caller's real `/tmp`.

Known trade-off (applies only when enabled): this pulls `@latest` as root on every start, after the credential/workspace mounts are attached, so an upstream compromise executes npm lifecycle scripts with those mounts present (build-time installs had no user mounts). Off-by-default in the base image keeps that exposure opt-in. `--ignore-scripts` is not an option — claude-code's postinstall fetches its native binary, so the CLI is unusable without it.

### Git Package API

Single public entry point: `git.NewService(path, logger, vcsCmd...) (*Service, error)`
- All git operations are methods on `Service` (CreateBranchForPlan, CreateWorktreeForPlan, MovePlanToCompleted, EnsureLocalGitignore, etc.)
- `Logger` interface for dependency injection, compatible with `*color.Color`
- Uses `backend` interface internally, implemented by `externalBackend` which shells out to the configured VCS command
- Optional `vcsCmd` parameter overrides the default `"git"` command (e.g., path to `hg2git.sh` translation script)
- `MovePlanToCompleted` commits through `commitFiles` (pathspec-restricted), never the bare `commit`. This call used to run against the user's *main* checkout in worktree mode, which stays usable during the run, so a bare commit swept anything staged there into `move completed plan: ...` (#435); #450 moved the call into the worktree, and the pathspec restriction stays because the worktree index can hold unrelated state too. The source path is passed only when the move went through `git mv`, which stages the source deletion; the `os.Rename` fallback is reached both for an untracked source and for a tracked one whose destination already exists, and naming a path git does not know fails the whole commit. An `os.Lstat(destPath)` immediately before that `os.Rename` refuses the move when `completed/<basename>` is already there: `git mv` declines an existing destination but `os.Rename` replaces it silently, and an uncommitted archive copy has no other copy anywhere. `resolvePlanMoveTargets` therefore returns `done=true` only when the source is gone and a `completed/` copy proves the plan already archived — a source that still exists returns `done=false` whatever sits in `completed/`, so the collision reaches the move path and errors instead of passing for a successful archive (the caller reads `done` as archived). The list is therefore built from the branch taken, not by re-testing the file. Consequence: a pathspec commit is refused while a merge or cherry-pick is in progress in the target checkout (`cannot do a partial commit during a merge`), so the archive fails loudly there instead of silently absorbing the user's merge. The archive is best effort in the caller (`executePlan`), and a failure is reported twice on purpose: as a `WARN:` through the progress logger, so the progress file keeps it where the previous bare stderr write left no trace, and as a `plan archive did not complete: ...` line at the end of the completion summary. A watch-mode dashboard picks that line out of the progress file (`detectEventType`, `pkg/web/tail.go`). A `--serve` run gets it too: `BroadcastLogger.Warn` forwards the line to the wrapped progress logger and publishes it as a warn event, because a live session has no tailer to read the file back. A rejected archive commit (e.g. a `commit-msg` hook enforcing conventional commits, #439) leaves the staged rename in the tree, and the `WARN` lands after the runner's `all phases completed successfully` and before the summary block, which is easy to miss. In worktree mode that staged rename is inside the worktree, so the failure also sets the preserve flag that stops cleanup deleting it — see the Worktree Isolation Mode section

Key files:
- `pkg/git/service.go` - `Service` type, `backend` interface
- `pkg/git/external.go` - VCS CLI backend (`externalBackend` type)

### Worktree Isolation Mode

`--worktree` flag or `use_worktree = true` config option runs each plan in an isolated git worktree, enabling parallel execution of multiple plans on the same repo. `--branch` flag overrides the branch name derived from the plan filename (useful when auto-detection is fragile, e.g. generic filenames or spec-driven layouts).

- Worktrees created at `.ralphex/worktrees/<branch-name>` inside main repo
- Progress logger created before chdir so files land in main repo's `.ralphex/progress/`
- The header records two plan paths: `Plan:` is the main-checkout path the run was launched with, `Worktree plan:` (worktree mode only) is the copy the run actually ticks, computed by `worktreePlanFile()` before the logger is built. `handleSessionPlan` (`pkg/web/server.go`) serves the worktree copy while it exists and falls back to `Plan:` once the worktree is removed, so a watch-mode dashboard shows live checkbox state instead of the untouched main copy (#440). Unknown header lines are ignored by `parseHeaderField`, so older readers are unaffected. Not fixed by this: the main-checkout copy stays unticked at its original path, so once the worktree is gone the panel falls back to it and a finished worktree run's plan panel reads 0 done
- The plan archive runs on the feature branch, never in the main checkout (#450). `archivePlan` (`cmd/ralphex.windows/main.go`) always uses `req.GitSvc`/`req.PlanFile`, which in worktree mode are the worktree's service and the ticked copy, so `move completed plan: ...` lands beside the task commits and reaches the PR. Archiving in the main checkout instead put the commit on whatever branch that checkout sat on — unpushable under branch protection, and for an untracked plan it *added* an unticked `completed/` file there that merged cleanly alongside the branch's ticked original, leaving two copies and no real archive. The user's main-checkout copy is deliberately left in place: it is their file, often untracked, and deleting it is not ralphex's call — so the completion summary annotates the archived path with the branch it was committed on (`displayMeta`'s `planNote`), since the path alone stops resolving the moment the worktree is removed. Ordering matters and is not what it first looks like: `DiffStats` runs *before* the archive and `sendNotification` after it. Taking the stats afterwards double-counts the plan under `diff.renames=false`, because the archived copy differs from the base copy by every ticked checkbox and so falls below git's rename-similarity threshold — measured, `-M` does not rescue it and only an implausibly low `-M1%` does. Before the archive the ticked plan is counted exactly once at its source path, which is the same content delta
- A failed archive keeps the worktree instead of removing it. `archivePlan` sets `req.WtPreserve` (an `atomic.Bool`, read from the interrupt watcher's goroutine) and `cleanupWorktree` then restores CWD but skips `RemoveWorktree`; the closure installed in `WtCleanup` is the same one, so the 5-second force-exit path cannot delete it either. Without this, `git worktree remove --force` would discard the staged rename a rejected commit leaves behind (#439) — the ticked plan is already committed on the branch, so what is lost is the archive operation itself, not the plan. The run still exits green: archiving is best effort, and the success notification is sent after the failed attempt. The summary names the retained worktree and says `git -C <root> status`, because a bare `git status` after the chdir back inspects the main checkout
- Worktree auto-removed on completion, failure, or SIGINT; branch preserved for PR. The one exception is a failed plan archive, which retains it (see above)
- Source-checkout cleanliness is enforced only in in-place branch mode. `preparePlanBranch`'s `worktreeMode` flag splits the two: ordinary dirty files are a hard error when the feature branch uses the same checkout, but worktree mode lists them in a warning and does not copy them (#444). An uncommitted selected plan and its companions (the epic of a `--story` run) are the exceptions and are copied by `copyToWorktree`; an existing branch that already holds a companion keeps its own version (`branchHasOwnCopy`), so an old main-checkout epic cannot revert the branch. A new feature branch starts at the current `HEAD`; an existing feature branch keeps its own tip. Local `.ralphex` configuration is loaded before worktree creation and still applies. Unfinished Git operations are a hard error in worktree mode; `externalBackend.operationInProgress` detects merge, cherry-pick, revert, rebase, am, and bisect state through `git rev-parse --git-path`. The guard is a conservative source-state boundary: a worktree forks committed HEAD and carries none of the unfinished operation's index or staged state, so the source checkout is an unsound base to fork from. Its original rationale was that completion archived the plan in that checkout, which #450 changed — the archive now commits in the worktree — so the reason was rewritten rather than the guard relaxed. Reusing an existing feature branch mid-operation may in fact work; whether to narrow the guard is a #445 policy decision with its own blast radius, deliberately not taken in #450
- Only active for `ModeFull` and `ModeTasksOnly` (review/plan/external modes skip worktree)
- `runWithWorktree()` in `cmd/ralphex.windows/main.go` encapsulates the full lifecycle
- Case-insensitive path handling: `CreateBranchForPlan()`, `CreateWorktreeForPlan()`, and `CommitPlanFile()` resolve plan file paths to actual on-disk case via `resolveFilesystemCase()` to handle macOS APFS case-insensitive filesystems. Companion paths and `FileHasChanges()` use the same resolution. `hasChangesOtherThan()` uses case-insensitive comparison to exclude the plan and its companions

Key files:
- `cmd/ralphex.windows/main.go` - `runWithWorktree()`, `selectAndExecutePlan()`, interrupt cleanup
- `pkg/git/service.go` - `CreateWorktreeForPlan()`, `CommitPlanFile()`, `RemoveWorktree()`, `resolveFilesystemCase()`
- `pkg/git/external.go` - `addWorktree()`, `removeWorktree()`, `pruneWorktrees()` (unexported backend methods)

### Plan Creation Mode

The `--plan "description"` flag enables interactive plan creation:

- Claude explores codebase and asks clarifying questions
- Questions use QUESTION signal with JSON: `{"question": "...", "options": [...]}`
- User answers via fzf picker (or numbered fallback); an "Other" option allows typing a custom answer
- Q&A history stored in progress file for context
- When ready, Claude emits PLAN_DRAFT signal with full plan content for user review
- User can Accept, Revise (with feedback), Interactive review, or Reject the draft
- Interactive review opens `$EDITOR` with the plan content; on save, a unified diff is computed and fed back as revision feedback
- If revised (manually or via interactive review), feedback is passed to Claude for plan modifications
- Loop continues until user accepts and Claude emits PLAN_READY signal
- Plan file written to docs/plans/
- After completion, prompts user: "Continue with plan implementation?"
- If "Yes", creates branch and runs full execution mode on the new plan

Session continuation and restart:
- One model session continues after an answer, an accept or a revision (see the Session resume bullets in Key Patterns). The session record is the guard of the continuation; the plan state file only keeps what the user must see again
- Plan state file: `plan-state-<stem>.json` beside the progress file (`progress.txt` gives `plan-state.json`), kept by `session.PlanStateStore` (`pkg/session/plan_state.go`): version 1, mode 0600, temp file and rename, no locking, no `progress-` prefix, no session id. It keeps the hash of the plan description, the first start time and at most one of the open question with its options, the open draft and the plan file base name. `Read` deletes an unusable file and returns `ErrDiscarded`. Persistence is best effort: a failure warns and the run continues. A state of another description is replaced, and ralphex logs `starting plan creation again` (or `design`), so the prompts ignore the draft decisions of the other text. `setRestartStores` wires it (`SetPlanStateStore`) for `runPlanMode` and the design run, also without git; `--plan-review` keeps none
- `planState` (`pkg/processor/phase/plan_state.go`) saves the question or draft before the user is asked and removes it after the reply is in the progress file. A restart shows the saved item with no executor call, then continues with the continuation prompt. A reject or a FAILED signal deletes the record and the state
- Written plan: after PLAN_READY the phase searches `FindRecent(state.Started)` and saves the base name. A restart with a saved name that `PlanFinder.Find` resolves inside the plans directory logs `plan already written by the previous run: <path>`, starts no planner session and goes to the plan review; a saved name that no longer exists logs `saved plan <name> no longer exists, starting plan creation again` and resets the state; `make_plan.txt` ignores the `DRAFT REVIEW` lines before that text, so the planner shows a new draft. When a run died between the plan write and PLAN_READY, the restarted session sends PLAN_READY and the search from the first start time still finds the file. `Runner.PlanFile()` gives the file to the review and to `runPlanMode`
- Ctrl+C at `Continue with plan implementation?` ends the log with `Failed:` (`runPlanMode`), so the restart keeps the state and asks again; an answer of no completes the run
- The state lasts only while the run is not completed: a `Completed:` log is archived on reuse and its plan state is deleted, so the next `--plan` run with the same description starts again
- `make_plan.txt` takes the last `DRAFT REVIEW` line as the current decision, ignores a reject that has a `--- restarted at` line after it, and ignores every decision before a `starting plan creation again` line
- Known limits: backlog `20261207-plan-restart-can-select-another-plan.md` (a newer plan of another task can win the time search) and `20261207-plan-progress-name-collision.md` (two descriptions can share one progress file)

Plan review (after PLAN_READY, and standalone via `--plan-review [plan-file]` = `ModePlanReview`):
- One reusable `PlanReviewPhase` holds the whole loop; `PlanCreationPhase` stays free of review code. `Runner` calls it after plan creation in `ModePlan` (on `PlanCreationPhase.PlanFile()`, found through the `PlanFinder` dep, `plan.Selector`) and directly in `ModePlanReview` (description from `plan.ExtractOverview`; no planner questions, drafts, branch or worktree). Both entry points share the `main.go` helpers `newPlanRunner` (runner setup), `printPlanStartup` (banner), `closePlanLog` and the "Continue with plan implementation?" tail (`confirmContinue` then `runImplementation`). Direct plan execution (full, tasks-only, review modes) runs no plan review
- Stable prompt texts: `Review the plan before implementation?` (`External reviewer` first when available, `Same agent`, `Skip review`), `Which findings should be applied?` (`All findings`, `None`, Other for `1,3` / `2-4`), `Continue with plan implementation?`. Reviewer output is one `CRITICAL|MAJOR|MINOR: <section> - <text>` line per finding or `NO ISSUES FOUND`; `parsePlanFindings` keeps only matching lines and drops exact duplicates, so stdout-only parsing also protects custom scripts that merge stderr into stdout
- Always interactive: there is deliberately no option or flag to preselect the reviewer (an earlier `plan_reviewer` / `--plan-reviewer` was removed); every round asks the reviewer question, and drivers such as autopilot answer it through the fzf shim. `main.go` creates the collector through the `newInputCollector` variable so tests can answer it. External reviewer is hidden when the external tool resolves to `none` (shared `phase.ResolveExternalReviewTool`, also used by `ExternalReviewPhase.Tool()`), so `planProcessorConfig` (`main.go`, applied by `newPlanRunner` for both plan and plan-review modes) must pass `CodexEnabled` and `ExternalReviewToolSet`; the External reviewer also needs `CodexEnabled` itself, which the executor factory clears when the codex binary is missing; under `--codex` it is forced to `none`
- Reuse of existing settings, no new executors: External reviewer uses `execs.External` (`codex_command`, `codex_model`, ...) or `execs.Custom` through the shared `runExternalTool` adapter (`CustomExecutor.Run` writes the prompt file); Same agent uses `execs.Task` built from `claude_command`/`claude_args`/`plan_model` (codex executor under `--codex`). No code calls `claude` or `codex` by name, so agrouter and wrapper scripts work. `ModePlanReview` uses the plan-mode planner settings (`plan_model` falling back to `task_model`)
- Read-only repo guard (`plan_review_guard.go`): the prompt alone is not enough, because the same-agent claude reviewer runs with `--dangerously-skip-permissions` in the main checkout and can edit or commit. `snapshotRepo` records plan bytes, HEAD, `status --porcelain -uall -z` entries and a content hash per listed file (size and mtime above 1 MiB), paths resolved against `RepoStateReader.Root()`, `.ralphex/` skipped (the progress file grows during review). `diffSnapshots` compares after the review. On any change: warn with the changed paths (and HEAD move), discard that round's findings, end the review without error; only the plan file is restored from stored bytes, code files and commits are never reverted. Known limit: it cannot tell a reviewer edit from a user edit or commit in another terminal, so such an edit also discards the round. If repo state cannot be read, the review runs with the plan-bytes check only. The guard wraps only the reviewer call, not the planner revision session
- Failure rule: a failed, timed-out or unparseable review never blocks the plan (warning, continue). Pattern errors (rate limit, quota) go through `HandlePatternMatchError` / `wrapExecutorError` first. Rounds do not use the plan iteration counter; the cap is 5. The revision prompt is a Go-side block (`PlanRevisionPrompt`), not a prompt file, because `make_plan.txt` Step 0 exits at once when the plan exists. Executors already stream reviewer output through `OutputHandler`, so the phase logs only numbered findings, questions, answers and warnings. Each round prints a generic section header under `PhasePlan`. The `--plan-review` progress file is `progress-<plan-stem>-plan-review.txt`

Plan creation signals:
- `QUESTION` - asks user a question with options (JSON payload)
- `PLAN_DRAFT` - presents plan draft for review (plan content between markers)
- `PLAN_READY` - indicates plan file was written successfully

Key files:
- `pkg/input/input.go` - terminal input collector (fzf/fallback, draft review)
- `pkg/status/status.go` - shared signal constants (COMPLETED, FAILED, REVIEW_DONE, etc.)
- `pkg/processor/phase/signals.go` - runtime phase signal parsers for QUESTION and PLAN_DRAFT, plus signal helpers
- `pkg/processor/signals.go` - processor compatibility wrappers around phase signal helpers
- `pkg/config/defaults/prompts/make_plan.txt` - plan creation prompt
- `pkg/processor/phase/plan_creation.go` - `PlanCreationPhase` loop, saved item replay, plan file lookup
- `pkg/processor/phase/plan_state.go`, `pkg/session/plan_state.go` - plan state helper and file store
- `pkg/processor/phase/plan_review_phase.go` - `PlanReviewPhase` review loop
- `pkg/processor/phase/plan_review.go` - findings parser, selection parser, feedback formatter
- `pkg/processor/phase/plan_review_guard.go` - read-only repo guard (snapshot, diff, plan restore)
- `pkg/config/defaults/prompts/plan_review.txt` - plan review prompt

### Design Mode

`--design="<task>"` (`ModeDesign`) writes an epic to `docs/designs/<YYYYMMDD>-<slug>.md`. It is the plan creation phase with a second kind, not a second phase. Questions, the draft menu, the session continuation and the restart rules of Plan Creation Mode apply. No plan review follows (`Runner.runDesign`), no branch, worktree or commit.

Kind (`pkg/processor/phase/plan_kind.go`):
- `creationKind` holds all that differs: prompt, draft title and question (`Design Draft`, `Review the design draft`), log words, step key, resume and continuation prompts, file finder and draft check. Put a new difference there, not in a `design` branch of the loop. The plan kind texts stay as they were
- The session record of a design keeps phase `plan`. `withLogName(kind.noun)` makes the session log lines say `design`, also in the reasons that name the plan
- Signals are QUESTION, PLAN_DRAFT and TASK_FAILED. The design kind ignores PLAN_READY: the run ends when the user accepts a draft
- `make_design.txt` holds the epic template and the story rules. The template in it must pass `design.Parse(...).Check()` (a test checks this). The prompt gets no commit trailer. It names only the TASK_FAILED marker in its SIGNALS rule, and a draft that quotes a full TASK_FAILED marker ends the run as failed

Check and send-back (`sendBack` in `plan_creation.go`):
- ralphex checks each draft with the `--story` check before the user sees it. Problems go back to the session at most `maxDesignSendBacks` (2) times for each draft that reaches the user, and never on the last iteration. Then the user sees the draft with the problem list, also when a restart shows it again
- The pending revision (user feedback, problems, previous draft, send-back count) is in `session.PlanState.Revision`. It is saved before the next session runs and stays until a draft reaches the user, also through a question, a timeout and an output with no signal. It is not an open item, so a restart does not show it
- A session that continues gets the revision in the continuation (`designContinuation`). A continuation that a restart builds from the saved revision alone keeps the `timed_out` flag of the record (`keepTimedOut`). A new session gets the full prompt plus `designRevisionBlock`, which includes the previous draft, because that session did not see it

Epic write (`pkg/design/store.go`, `Deps.Epics`):
- ralphex writes the accepted draft with one final newline; the model session writes no file. The slug comes from the title (`a-z`, `0-9`, `-`, at most 60, `design` when empty), so a title cannot select a path outside the folder
- `Write` adds `-2`, `-3` when the slug exists in `docs/designs/` or `completed/`, ignores the date prefix, and never replaces a file (`O_EXCL`). An epic of the slug with the same content is returned, so a crash after the write makes no second epic
- On accept: write the epic, delete the session record, save the base name in the plan state. A failed write keeps the draft and the record, so a restart shows the draft again
- A restart with a saved epic starts no session and goes to the end of the run. A saved name that `Find` does not resolve logs `starting design creation again` (`make_design.txt` reads this text and ignores the `DRAFT REVIEW` lines before it)

End of the run (`createDesign` / `runDesignMode`, `cmd/ralphex.windows/main.go`):
- Stable texts that drivers such as autopilot read: `design creation completed in <time>, created docs/designs/<file>.md`, `start a story: <program> --story=<id> docs/designs/<file>.md` (`Epic.FirstStory()`, program base name without `.exe`) and `Start the first story now?` with `Start now` and `Stop here`
- An accepted epic with check problems: print them, offer no story, end with success
- An Other answer with a known story id starts that story. Every other answer and input error stops with success. Only an interrupt is an error: a canceled context, or `input.ErrSelectionCanceled` (fzf exit 130, which can leave the context active). It ends the log with `Failed:`, so a restart keeps the state and asks again
- Start: `createDesign` returns first, so the design log is closed and the story result never changes the design result. Then `runStoryMode` runs with the same options without the design flags, with the written epic as the file argument

Settings:
- Model spec (`resolveDesignSpec`): `--design-model` or `design_model`, then `--plan-model` or `plan_model`, then `--task-model` or `task_model`. A value such as `:` is set, so it stops the fallback. `creationSpec` gives it to the processor config and the codex banner
- Progress file `progress-design-<sanitized task>.txt`; the header line is `Design model:`
- `--design` refuses an empty value, other mode flags (`--plan`, `--story`, `--plan-review`, `--review`, `--external-only`, `--codex-only`, `--tasks-only`) and a file argument
- Known limits: backlog `20261207-plan-progress-name-collision.md` (two tasks can share one progress file) and `20261207-copilot-wrapper-design-prompt.md` (the Copilot wrapper does not detect a design prompt)

## Platform Support

- **Linux/macOS/Windows:** supported, with amd64 and arm64 release binaries.
- **Windows platform details:**
  - Descendant cleanup uses a Job Object, not process groups. `newProcessGroupCleanup`
    (`pkg/executor/procgroup_windows.go`) creates an anonymous job with
    `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` and assigns the started process to it, so descendants
    join automatically and one `TerminateJobObject` reaches the whole tree. This matters more on
    Windows than the Unix pgid kill does: an npm-installed CLI always sits behind a `cmd.exe`
    shim (`claude.cmd` -> `cmd.exe` -> `node.exe`, plus another `cmd /C` layer from `execx` for an
    explicit batch path), so killing `cmd.Process` reaches the shim and nothing below it, and
    Windows never reparents orphans. `killProcess` is two-stage like the Unix SIGTERM/SIGKILL
    pair - kill the direct child to break the tree's stdio pipes, wait `gracefulShutdownDelay`,
    then terminate the job - because Windows has no signal that asks a process to shut down.
    `Wait` reaps through `terminateJob` directly (no grace stage: the direct child has already
    exited, so the delay would be paid on every iteration for nothing), mirroring the Unix
    post-exit orphan reap; skipping it was what let stale `find`/`grep`/`head`/MCP processes
    accumulate across a run. `CREATE_NEW_PROCESS_GROUP` is deliberately NOT set, since it would
    suppress the console `CTRL_C_EVENT` broadcast that already tears the tree down on interactive
    Ctrl+C. Job setup failure is logged and degrades to direct-process kill, never fails the run
  - File locking implemented via `LockFileEx` on a sentinel byte at offset 2^63-1 (full-range locks would block the Tailer, since Windows file locks are mandatory)
  - File locking not available (active session detection disabled)
  - Ctrl+\ manual break not available
  - Prompts are passed to the claude CLI via stdin (not `-p` flag) to avoid the cmd.exe 8191-character command-line limit
  - `.cmd`/`.bat` wrapper: a command configured as an explicit batch path (e.g. `claude_command = C:\...\claude.cmd`) is invoked through `cmd /C` by `execx.Command`/`execx.CommandContext` (`pkg/execx`), which mirror `exec.Command`/`exec.CommandContext`. A bare name such as `claude` is left alone — `exec.LookPath` resolves it through `PATHEXT` and `os/exec` runs the resulting shim directly. An unresolvable name is also left alone, so `Start` reports `exec.ErrNotFound` rather than a cmd.exe exit code

### Cross-Platform Development

When adding platform-specific code (syscalls, signals, file locking):
1. Use build tags: `//go:build !windows` for Unix-only code, `//go:build windows` for Windows stubs
2. Create separate files: `foo_unix.go` and `foo_windows.go`
3. Keep common code in the main file, extract platform-specific functions
4. Windows stubs can be no-ops where functionality is optional
5. When platform-specific behavior needs only `runtime.GOOS` (no platform-specific imports), use a single file instead of build-tag pairs. See `pkg/execx/execx.go` for an example

Example files:
- `pkg/executor/procgroup_unix.go` / `procgroup_windows.go` - process group management
- `pkg/progress/flock_unix.go` / `flock_windows.go` - file locking helpers

Cross-compile to verify Windows builds:
```bash
GOOS=windows GOARCH=amd64 go build ./...
```

## Configuration

- Global config location: `~/.config/ralphex/` (override with `--config-dir` or `RALPHEX_CONFIG_DIR`)
- Local config location: `.ralphex/` (per-project, optional)
- Config file format: INI (using gopkg.in/ini.v1)
- Embedded defaults in `pkg/config/defaults/`
- Precedence: CLI flags > local config > global config > embedded defaults
- Custom prompts: `~/.config/ralphex/prompts/*.txt` or `.ralphex/prompts/*.txt`
- Custom agents: `~/.config/ralphex/agents/*.txt` or `.ralphex/agents/*.txt`
- `design_model` config option: `model[:effort]` for design creation (`--design`); falls back to `plan_model`, then `task_model`. CLI flag `--design-model` takes precedence
- `plan_model` / `task_model` / `review_model` config options: `model[:effort]` for plan creation / task / review phases; `plan_model` and `review_model` fall back to `task_model`. CLI flags `--plan-model`/`--task-model`/`--review-model` take precedence. Parsed by executor setup (pkg/processor/executor_factory.go). See the Key Patterns bullet for claude- vs codex-executor behavior. Disabled by default (empty = Claude CLI defaults)
- `default_branch` config option: override auto-detected default branch for review diffs
- `max_iterations` config option: override CLI default (50) for maximum task iterations per plan (CLI flag `--max-iterations` takes precedence)
- `vcs_command` config option: override the VCS binary used by the git backend (default: `"git"`). Set to a translation script path (e.g., `scripts/hg2git/hg2git.sh`) to use ralphex with Mercurial repos. See `docs/hg-support.md`
- `commit_trailer` config option: trailer line appended to all ralphex-orchestrated git commits (both Go-code commits and LLM-prompted commits). When set, the trailer is appended after a blank line at the end of every commit message. Example: `commit_trailer = Co-authored-by: ralphex <noreply@ralphex.com>`. Disabled by default (empty)
- Notification config: `notify_channels`, `notify_on_error`, `notify_on_complete`, `notify_timeout_ms`, plus channel-specific `notify_*` fields (see `docs/notifications.md`)
- `review_patience` config option: terminate external review after N consecutive unchanged rounds (0 = disabled). CLI flag `--review-patience` takes precedence
- `wait_on_limit` config option: duration to wait before retrying on rate limit (e.g., "1h", "30m"). CLI flag `--wait` takes precedence. Disabled by default
- `session_timeout` config option: per-session timeout (e.g., "30m"). Applies to claude in default mode and to every executor call under `--codex` (task/review/finalize/eval); external codex/custom review in Claude mode is not affected. Kills hanging sessions and continues to the next iteration. A timed-out session is resumed once first in the task phase, the review loop (`Loop`) and plan creation (the round keeps its session and `noteTimedOut` sets `timed_out` in the record, so a restart does not grant a second resume); a second timeout drops the session, and a HEAD that moved or cannot be read during a timed-out task or review iteration drops it at once. The first review pass resumes a timed-out session only under the codex executor (a restart then resumes it once); under claude a timed-out `First` ends its round and continues. The claude evaluation of external findings and the finalize step clear their record after a timeout, because the retry runs the codex review again, or finalize is non-blocking (see the Session resume bullets). Applied in `retryPolicy.runWithSessionTimeout` via `context.WithTimeout`, gated on `Executor==ExecutorCodex || toolName=="claude"`. CLI flag `--session-timeout` takes precedence. Disabled by default
- `idle_timeout` config option: kills claude/codex executor sessions when no output for a given duration (e.g., "5m"). Resets on each output line; only fires when the session goes silent. Implemented in `ClaudeExecutor.Run()`/`CodexExecutor.Run()` via `time.AfterFunc`. Wired by `buildCodexExecutor` for first-class `--codex`; NOT by `buildExternalCodexExecutor`, so external codex review in default-claude mode has no idle timeout. Custom external review unaffected. CLI flag `--idle-timeout` takes precedence. Disabled by default
- `move_plan_on_completion` config option: controls whether completed plans move to `docs/plans/completed/` on success. Default `true`. Disable for workflows that manage plan lifecycle externally (spec-driven tooling with separate archive steps)
- `preserve_anthropic_api_key` config option / `--preserve-anthropic-api-key` CLI flag: when true, `ANTHROPIC_API_KEY` is passed through to the child claude process (needed for API-key auth rather than OAuth/keychain). Default `false` strips the key. The merge sentinel `PreserveAnthropicAPIKeySet` lives only on `Values` (load-bearing for local-overrides-global merge); `Config` carries the resolved bool. Plumbed: `Config.PreserveAnthropicAPIKey` → `pkg/processor/executor_factory.go` → `ClaudeExecutor.PreserveAPIKey` → `execClaudeRunner.preserveAPIKey` → `claudeChildEnv()` (`pkg/executor/executor.go`). When enabled, the startup banner emits `auth: ANTHROPIC_API_KEY passthrough enabled`. Claude Code's per-session markers (`CLAUDECODE`, `CLAUDE_CODE_SESSION_ID`, `CLAUDE_CODE_MESSAGING_SOCKET` and the rest of `sessionEnvVars` in `pkg/executor/executor.go`) are always stripped regardless of this setting, which prevents nested-session errors. Marker names are matched exactly, so configuration variables such as `CLAUDE_CODE_USE_BEDROCK` are preserved. The custom review script gets the same session-marker strip (`execCustomRunner.Run`, `pkg/executor/custom.go`) but always keeps `ANTHROPIC_API_KEY`, since a script proxying through Anthropic needs it

### Local Project Config (.ralphex/)

Projects can have local configuration that overrides global settings. Run `ralphex --init` to create the `.ralphex/` directory with commented-out defaults:

```
project/
├── .ralphex/           # optional, project-local config (created by --init)
│   ├── config          # overrides specific settings (per-field merge)
│   ├── prompts/        # per-file fallback: local → global → embedded
│   │   └── task.txt    # only override task prompt
│   └── agents/         # per-file fallback: local → global → embedded
│       └── custom.txt  # project-specific agent
```

**Merge strategy:**
- **Config file**: per-field override (local values override global, missing fields fall back)
- **Prompts**: per-file fallback (local → global → embedded for each prompt file)
- **Agents**: per-file fallback (local → global → embedded for each agent file, same as prompts)

### Config Defaults Behavior

- **Commented templates**: config file, prompts, and agents are installed with all content commented out (prefixed `# `)
- **Auto-update**: files with only comments/whitespace are safe to overwrite on updates - users get new defaults automatically
- **User customization**: uncommenting any line marks the file as customized - it will be preserved and never overwritten
- **Fallback loading**: when loading config/prompts/agents, if file content is all-commented (no actual values), embedded defaults are used
- **Comment handling**: leading meta-comment block (2+ contiguous `# ...` lines at top of file) is stripped when loading prompts and embedded defaults; a single `# Title` at the top is preserved (treated as markdown header, not meta-comment). Full `stripComments` is only used for emptiness detection to trigger fallback
- **scalars/colors**: per-field fallback to embedded defaults if missing
- `*Set` flags (e.g., `CodexEnabledSet`) distinguish explicit `false`/`0` from "not set"

### Error Pattern Detection

Configurable patterns detect rate limit and quota errors in claude/codex output:
- `claude_error_patterns` / `codex_error_patterns`: comma-separated error patterns (default strings in the embedded config, mirrored in the README config table; not carried in `llms.txt`). Codex phrases are tightened so review findings that *talk about* rate limiting do not trip a false positive. The claude error set enumerates `API Error:` by code (`400/401/403/404/413/429/500`) rather than the bare substring, keeping failed-run wrapper output specific; clean assistant narration is excluded separately by source provenance. The transient `529/502/503/504` codes are handled by `claude_retry_patterns`, not here
- Matching is case-insensitive substring search
- Whitespace is trimmed from each pattern
- For claude: `parseStream` separates complete surfaced `Output`, bounded recent surfaced `RecentText`, and bounded trusted `DiagnosticText`. The trusted window contains at most 10 structured result/error, assistant API-error, relevant system/error, and non-JSON CLI blocks in chronological order; ordinary assistant content, successful result summaries, and subagent progress are excluded even if they quote a configured phrase. A `result` record counts as diagnostic when it authenticates itself as an error (`is_error:true`, `terminal_reason:"api_error"`, or a non-zero `api_error_status`) — a bare `terminal_reason` does not qualify, because a successful result can carry one. `subtype` is never consulted: Claude Code has been observed emitting `subtype:"success"` on a genuine rate-limit result (anthropics/claude-code#79500). `system/api_retry` is excluded entirely — it reports an attempt, not an outcome, and Claude often recovers from one
- Claude patterns always check `DiagnosticText`. Surfaced `RecentText` is promoted to pattern input only when the process itself failed — a non-zero exit or a stream read error (an idle timeout cancels the stream context, so it arrives as one). Signal absence is deliberately NOT part of that rule: a successful run often emits no marker by design (`review_first.txt` path B stays silent after fixing issues, `task.txt` emits `ALL_TASKS_DONE` only once the plan has no boxes left), so treating "no signal" as failure evidence would readmit narration on clean runs. The promotion path is what keeps limit classification working for the bundled wrapper scripts (gemini/copilot/opencode/pi/agy), whose result records carry no `is_error` field and which surface child stderr as ordinary deltas. The codex-as-claude wrapper discards child stderr and always exits 0 after the child run, so it is not covered. Explicit parent cancellation bypasses pattern checks
- `Result.DiagnosticText` makes the exact classified window available to executor callers and tests; `Result.Output` and normal progress streaming keep their existing full surfaced output behavior. Debug mode additionally labels non-JSON lines as they are classified
- For codex: patterns checked against stdout AND a live per-line scan of stderr. Stderr scanning runs inside `processStderr` before the 5-line / 256-rune tail truncation, so detection is eviction- and truncation-resistant. The scan is gated by `isCodexErrorLine` (matches `error:`/`fatal:`/`panic:` prefix, case-insensitive) so progress chatter cannot trigger false positives. The first matching limit/error pattern per category is recorded on `stderrResult.{limitMatch,errorMatch}` and consumed by `CodexExecutor.checkPatterns`. Priority is limit-class first across both sources: `stdout limit → stderr limit → stdout error → stderr error` (within a class, stdout wins). Patterns are evaluated only when the process exits non-zero and context is not canceled. Stderr is scanned because OpenAI/ChatGPT plan-quota errors are emitted on stderr while stdout is empty on failure
- For custom executors: stderr is merged into stdout by the executor itself (`cmd.Stderr = cmd.Stdout`), so the same pattern check covers both streams. Patterns checked only when process exits non-zero and context is not canceled
- On match, ralphex exits gracefully with pattern info and help command suggestion

Transient retry patterns for wrapper-level stalls:
- `claude_retry_patterns`: comma-separated transient Claude/fya markers retried like executor timeouts. Default: `FYA_TRANSIENT_TIMEOUT,API Error: 529,API Error: 502,API Error: 503,API Error: 504`. The transient HTTP errors (529 Overloaded, 502/503/504 gateway) live here, not in `claude_limit_patterns`: they are short-lived server hiccups, so they auto-retry without requiring `--wait` (500 is intentionally excluded — it can be a deterministic server failure, caught by the enumerated `API Error: 500` error pattern). Precedence is retry → limit → error, so a no-signal 529 matches the retry tier first; the claude error set enumerates only hard codes (`API Error: 400/401/403/404/413/429/500`), not the transient ones, so a signal-present 529 is no longer flagged as an error and the completed run's signal is honored
- Retry patterns are checked before limit and error patterns. They do not use `wait_on_limit`; the phase receives timeout-style metadata and applies its existing bounded retry behavior. The task loop (`pkg/processor/phase/task.go`) and review-iteration loop (`pkg/processor/phase/review.go`) wait a short fixed `retryBackoff` (5s, defined in `pkg/processor/phase/phase.go`) before re-running the timed-out/transiently-failed iteration; the first-review soft-skip path is not a retry and has no backoff
- Retry detection is suppressed when `result.Signal` is non-empty: a completed run that emitted a structured signal (e.g. `ALL_TASKS_DONE`) must not be discarded and re-run because a trusted diagnostic contains a retry marker. `patternError(patternText, signal)` (`pkg/executor/executor.go`) gates only the retry tier on the signal; trusted limit and error patterns still fire regardless (they surface loudly rather than silently re-running)

Limit patterns for wait+retry behavior:
- `claude_limit_patterns` / `codex_limit_patterns`: comma-separated limit patterns (default strings in the embedded config, mirrored in the README config table and `llms.txt`)
- `wait_on_limit`: duration string (e.g., "1h", "30m"), disabled by default
- `--wait` CLI flag overrides `wait_on_limit` config
- Priority: retry patterns checked first, then limit patterns; if a limit pattern matches AND wait > 0, wait and retry; if match AND wait == 0, fall through to error pattern behavior
- Limit patterns intentionally overlap with error patterns — `wait_on_limit` acts as the toggle

Implementation:
- `PatternMatchError` type in `pkg/executor/executor.go` with `Pattern` and `HelpCmd` fields
- `LimitPatternError` type in `pkg/executor/executor.go` with `Pattern` and `HelpCmd` fields
- `RetryPatternError` type in `pkg/executor/executor.go` with a `Pattern` field
- `matchPattern()` helper for case-insensitive matching (used by error, limit, and retry pattern checks)
- `ClaudeExecutor.extractDiagnostic()` classifies trusted stream events; `resolveRunResult()` combines that provenance with signals, idle timeout, and process exit state
- Patterns passed via `ClaudeExecutor.ErrorPatterns`/`LimitPatterns`/`RetryPatterns` and `CodexExecutor.ErrorPatterns`/`LimitPatterns` (codex has no retry patterns)
- `retryPolicy.Run()` in `pkg/processor/execution_policy.go` wraps executor calls with retry logic

### Agent System

5 default agents are installed on first run to `~/.config/ralphex/agents/` as commented-out templates:
- `implementation.txt` - verifies code achieves stated goals
- `quality.txt` - reviews for bugs, security issues, race conditions
- `documentation.txt` - checks if docs need updates
- `simplification.txt` - detects over-engineering
- `testing.txt` - reviews test coverage and quality

**Loading behavior:** agents are loaded with per-file fallback: local `.ralphex/agents/` → global `~/.config/ralphex/agents/` → embedded default. The 5 embedded agents are always the baseline — deleting an agent file from disk does not disable it, the embedded version is used as fallback. To disable a specific agent, remove its `{{agent:name}}` reference from the prompt files (`review_first.txt`, `review_second.txt`), not the agent file itself.

**Frontmatter options:** Agent files support optional YAML frontmatter (`---` delimited) for per-agent model and subagent type:
- `model: haiku|sonnet|opus|fable` — Claude model for this agent
- `agent: <type>` — Claude Code Task tool subagent type (default: `general-purpose`)
- Parsed by `parseOptions()` in `pkg/config/frontmatter.go`, validated by `Options.Validate()`
- Full model IDs (e.g. `claude-sonnet-4-5-20250929`) are normalized to short keywords (`sonnet`)
- Invalid model values are dropped with a warning, falling back to defaults

**Template variables:** Prompt files support variable expansion via `replacePromptVariables()` in `pkg/processor/prompts.go`:
- `{{PLAN_FILE}}` - path to plan file or fallback text
- `{{PROGRESS_FILE}}` - path to progress log or fallback text
- `{{GOAL}}` - human-readable goal (plan-based or branch comparison)
- `{{PLAN_DESCRIPTION}}` - what the plan should achieve, or the task of a design (plan creation, design creation and plan review prompts only)
- `{{DEFAULT_BRANCH}}` - detected default branch (main, master, origin/main, etc.), overridable via `--base-ref` CLI flag or `default_branch` config option
- `{{DIFF_INSTRUCTION}}` - git diff command for current iteration (first: `git diff main...HEAD`, subsequent: `git diff`)
- `{{PREVIOUS_REVIEW_CONTEXT}}` - previous review context block for external review iterations (empty on first iteration, formatted context on subsequent)
- `{{agent:name}}` - expands to Task tool instructions for the named agent

Variables are also expanded inside agent content, so custom agents can use `{{DEFAULT_BRANCH}}` etc.

**Customization:**
- Edit files in `~/.config/ralphex/agents/` to modify agent prompts
- Add new `.txt` files to create custom agents
- Run `ralphex --init` to create local `.ralphex/` project config with commented-out defaults
- Run `ralphex --reset` to interactively restore defaults, or delete ALL `.txt` files manually
- Run `ralphex --dump-defaults <dir>` to extract raw embedded defaults for comparison or merging
- Alternatively, reference agents installed in your Claude Code directly in prompt files (like `qa-expert`, `go-smells-expert`)

## Testing

```bash
go test ./...           # run all tests
go test -cover ./...    # with coverage
```

### Web UI E2E Tests

Playwright-based e2e tests for the web dashboard are in `e2e/` directory:

```bash
# install playwright browsers (first time only)
go run -mod=mod github.com/mxschmitt/playwright-go/cmd/playwright install --with-deps chromium

# run web ui e2e tests
go test -tags=e2e -timeout=10m -count=1 -v ./e2e/...

# run with visible browser (for debugging)
E2E_HEADLESS=false go test -tags=e2e -timeout=10m -count=1 -v ./e2e/...
```

Tests cover: dashboard loading, SSE connection and reconnection, phase sections, plan panel, session sidebar, keyboard shortcuts, error/warning event rendering, signal events (COMPLETED/FAILED/REVIEW_DONE), task and iteration boundary rendering, auto-scroll behavior, plan parsing edge cases.

## End-to-End Testing

Unit tests mock external calls. After ANY code changes, ask the user before running an e2e test with a toy project because it can take time and consume claude/codex credits. Run it only after explicit approval to verify actual claude/codex integration and output streaming.

### Create Toy Project

```bash
./scripts/internal/prep-toy-test.sh
```

This creates `/tmp/ralphex-test` with a buggy Go file and a plan to fix it.

### Test Full Mode

```bash
cd /tmp/ralphex-test
.bin/ralphex docs/plans/fix-issues.md
```

**Expected behavior:**
1. Creates branch `fix-issues`
2. Phase 1: executes Task 1, then Task 2
3. Phase 2: first Claude review
4. Phase 2.5: codex external review
5. Phase 3: second Claude review
6. Moves plan to `docs/plans/completed/`

### Test Review-Only Mode

```bash
cd /tmp/ralphex-test
git checkout -b feature-test

# make some changes
echo "// comment" >> main.go
git add -A && git commit -m "add comment"

# run review-only (no plan needed)
go run <ralphex-project-root>/cmd/ralphex.windows --review
```

### Test Codex-Only Mode

```bash
cd /tmp/ralphex-test

# run codex-only review
go run <ralphex-project-root>/cmd/ralphex.windows --codex-only
```

### Monitor Progress

```bash
# live stream (use actual filename from ralphex output)
tail -f .ralphex/progress/progress-fix-issues.txt

# recent activity
tail -50 .ralphex/progress/progress-*.txt
```

## Development Workflow

**CRITICAL: After ANY code changes to ralphex:**

1. Run unit tests: `make test`
2. Run linter: `make lint`
3. **MUST** ask the user before running the toy end-to-end test (see above); run it only after explicit approval
4. Monitor `tail -f .ralphex/progress/progress-*.txt` to verify output streaming works

Unit tests don't verify actual codex/claude integration or output formatting. The toy project test is the only way to verify streaming output works correctly.

## Before Submitting a PR

If you're an AI agent preparing a contribution, complete this checklist:

**Code Quality:**
- [ ] Run `make test` - all tests must pass
- [ ] Run `make lint` - fix all linter issues
- [ ] Run `make fmt` - code is properly formatted
- [ ] New code has tests with 80%+ coverage

**Project Patterns:**
- [ ] Studied existing code to understand project conventions
- [ ] One `_test.go` file per source file (not `foo_something_test.go`)
- [ ] Tests use table-driven pattern with testify
- [ ] Test helper functions call `t.Helper()`
- [ ] Mocks generated with moq, stored in `mocks/` subdirectory
- [ ] Interfaces defined at consumer side, not provider
- [ ] Context as first parameter for blocking/cancellable methods
- [ ] Private struct fields for internal state, accessor methods if needed
- [ ] Regex patterns compiled once at package level
- [ ] Deferred cleanup for resources (files, contexts, connections)
- [ ] No new dependencies unless directly needed - avoid accidental additions

**PR Scope:**
- [ ] Changes are focused on the requested feature/fix only
- [ ] No "general improvements" to unrelated code
- [ ] PR is reasonably sized for human review
- [ ] Large changes split into logical, focused PRs

**Self-Review:**
- [ ] Can explain every line of code if asked
- [ ] Checked for security issues (injection, secrets exposure, etc.)
- [ ] Commit messages describe "why", not just "what"

## Documentation Site (Zensical)

- Site source: `site/` directory with `mkdocs.yml` (read natively by Zensical)
- Builder: `zensical` (replaced mkdocs-material; `requirements.txt` lists only `zensical`)
- **Landing page**: `site/docs/index.html` is a manually crafted HTML page, not generated by the SSG. Edit it directly to update the landing page.
- Template overrides: `site/overrides/` with `custom_dir: overrides` in mkdocs.yml
- **Python version**: Zensical requires Python ≥ 3.10. Local builds use a venv at `site/.venv/` (auto-created by `make prep_site`); Cloudflare Pages requires `PYTHON_VERSION` env var ≥ 3.10
- **Brand color**: dark-mode palette uses Material's `teal` keyword, then `site/docs/stylesheets/extra.css` overrides `--md-primary-fg-color` / `--md-accent-fg-color` to `#2dd4bf` (Tailwind teal-400) so the docs match the landing page brand color

## Testing Safety Rules

- **CRITICAL: Tests must NEVER touch real user config directory** (`~/.config/ralphex/`)
- All tests MUST use `t.TempDir()` for any file operations
- Config pollution is hard to debug - corrupted files cause cryptic errors
- Verify tests are clean: compare MD5 checksums of config files before/after `go test ./...`

## Workflow Rules

- **CHANGELOG**: Never modify during development - updates are part of release process only
- **Version sections**: Never add entries to existing version sections - versions are immutable once released
- **Linter warnings**: Add exclusions to `.golangci.yml` instead of `_, _ =` prefixes for fmt.Fprintf/Fprintln
- **Exporting functions**: When changing visibility (lowercase to uppercase), check ALL callers including test files
- **Completed plans are immutable**: Plans in `docs/plans/completed/` represent historical record of changes. Never modify completed plans. If further changes are needed (refactoring, fixes, etc.), create a new plan
