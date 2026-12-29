<p align="center">
  <img src="assets/ralphex-wordmark-split.png" alt="ralphex" width="400">
</p>

<p align="center">
  <a href="https://github.com/svtlv/ralphex/actions/workflows/ci.yml"><img src="https://github.com/svtlv/ralphex/actions/workflows/ci.yml/badge.svg" alt="build"></a>
  <a href="https://coveralls.io/github/svtlv/ralphex?branch=windows"><img src="https://coveralls.io/repos/github/svtlv/ralphex/badge.svg?branch=windows" alt="Coverage Status"></a>
  <a href="https://goreportcard.com/report/github.com/svtlv/ralphex"><img src="https://goreportcard.com/badge/github.com/svtlv/ralphex?v=2" alt="Go Report Card"></a>
</p>

<h2 align="center">Autonomous plan execution with Claude Code and codex</h2>

> This cross-platform fork is maintained by [Artem Svetlov](https://github.com/svtlv). It is based on [Umputun's original ralphex project](https://github.com/umputun/ralphex), which made this work possible. Thank you, Umputun, for creating and sharing it.
>
> Development and releases use the `windows` branch. The `master` branch is preserved for synchronizing changes from the upstream repository.

*ralphex is a standalone CLI tool that runs in your terminal from the root of a git repository. It orchestrates Claude Code or codex to execute implementation plans autonomously - no IDE plugins or cloud services required, just a coding agent and a single binary.*

Claude Code is powerful but interactive - it requires you to watch, approve, and guide each step. For complex features spanning multiple tasks, this means hours of babysitting. Worse, as context fills up during long sessions, the model's quality degrades - it starts making mistakes, forgetting earlier decisions, and producing worse code.

ralphex solves both problems. Each task executes in a fresh Claude Code session with minimal context, keeping the model sharp throughout the entire plan. Write a plan with tasks and validation commands, start ralphex, and walk away. Come back to find your feature implemented, reviewed, and committed - or check the progress log to see what it's doing.

<details markdown>
<summary>Task Execution Screenshot</summary>

![ralphex tasks](assets/ralphex-tasks.png)

</details>

<details markdown>
<summary>Review Mode Screenshot</summary>

![ralphex review](assets/ralphex-review.png)

</details>

<details markdown>
<summary>Web Dashboard Screenshot</summary>

![ralphex web dashboard](assets/ralphex-web.png)

</details>

## Features

- **Zero setup** - works out of the box with sensible defaults, no configuration required
- **Autonomous task execution** - executes plan tasks one at a time with automatic retry
- **Interactive plan creation** - create plans through dialogue with Claude via `--plan` flag
- **Multi-phase code review** - 5 agents → codex → 2 agents review pipeline
- **Custom review agents** - configurable agents with `{{agent:name}}` template system and user defined prompts
- **Automatic branch creation** - creates git branch from plan filename
- **Plan completion tracking** - moves completed plans to `completed/` folder
- **Automatic commits** - commits after each task and review fix
- **Real-time monitoring** - streaming output with timestamps, colors, and detailed logs
- **Web dashboard** - browser-based real-time view with `--serve` flag
- **Docker support** - run in isolated container for safer autonomous execution
- **Notifications** - optional alerts on completion/failure via Telegram, Email, Slack, Webhook, or custom script
- **Worktree isolation** - run multiple plans in parallel via `--worktree` flag
- **Multiple modes** - full execution, tasks-only, review-only, external-only, plan creation, plan review, design creation, or design review
- **Plan review** - review a plan file before implementation with an external reviewer or the same agent, via `--plan-review` or after `--plan`
- **Design mode** - write a design document (epic) for a large task through dialogue via `--design`
- **Design review** - review an epic before you plan its stories, via `--design-review` or after `--design`
- **Story start** - plan one story of a design document (epic) via `--story`

## Quick Start

Make sure ralphex is [installed](#installation) and your project is a git repository. You need a  [plan file](#plan-creation) in `docs/plans/`, for example:

```markdown
# Plan: My Feature

## Validation Commands
- `go test ./...`

### Task 1: Implement feature
- [ ] Add the new functionality
- [ ] Add tests
```

Then run:

```bash
ralphex docs/plans/my-feature.md
```

ralphex will create a branch, execute tasks, commit results, run multi-phase reviews, and move the plan to `completed/` when done (on the feature branch under `--worktree`).

## How It Works

ralphex executes plans in four phases with automated code reviews, plus an optional finalize step.

<details markdown>
<summary>Execution Flow Diagram</summary>

![ralphex flow](assets/ralphex-flow.png)

</details>

### Phase 1: Task Execution

1. Reads plan file and finds first incomplete task (`### Task N:` with `- [ ]` checkboxes)
2. Sends task to Claude Code for execution
3. Runs validation commands (tests, linters) after each task
4. Marks checkboxes as done `[x]`, commits changes
5. Repeats until all tasks complete or max iterations reached

**Steering mid-run:** Press Ctrl+\ (SIGQUIT) during a task iteration to pause execution. ralphex cancels the current Claude session and prompts "press Enter to continue, Ctrl+C to abort". While paused, you can edit the plan file — on Enter, the same task resumes its session when the plan text, the branch and HEAD are unchanged (ticking a checkbox is not a change). After an edit it starts a fresh session that re-reads the plan. Press Ctrl+C to abort cleanly. Not available on Windows.

### Phase 2: First Code Review

Launches 5 review agents **in parallel** via Claude Code Task tool:

| Agent | Purpose |
|-------|---------|
| `quality` | bugs, security issues, race conditions |
| `implementation` | verifies code achieves stated goals |
| `testing` | test coverage and quality |
| `simplification` | detects over-engineering |
| `documentation` | checks if docs need updates |

Claude verifies findings, fixes confirmed issues, and commits.

*[Default agents](https://github.com/svtlv/ralphex/tree/windows/pkg/config/defaults/agents) provide common, language-agnostic review steps. They can be customized and tuned for your specific needs, languages, and workflows. See [Customization](#customization) for details.*

### Phase 3: External Review (optional)

1. Runs external review tool (codex by default, or custom script)
2. Claude evaluates findings, fixes valid issues
3. Iterates until no open issues

The loop terminates when: all issues resolved, max iterations reached, stalemate detected (via `--review-patience`), or manual break via Ctrl+\ (SIGQUIT).

**Stalemate detection:** When the external tool and Claude can't agree on findings, the loop can waste tokens iterating to the max. Set `--review-patience=N` (or `review_patience` in config) to terminate after N consecutive rounds with no commits or working tree changes.

**Manual break:** Press Ctrl+\ (SIGQUIT) during the external review loop to terminate it immediately. The current executor run is cancelled via context cancellation. During the task phase, Ctrl+\ pauses instead — see [Phase 1: Task Execution](#phase-1-task-execution). Not available on Windows.

Supported tools:
- **codex** (default): OpenAI Codex for independent code review
- **custom**: Your own script wrapping any AI (OpenRouter, local LLM, etc.)
- **none**: Skip external review entirely

See [Custom External Review](#custom-external-review) for details on using custom scripts.

### Phase 4: Second Code Review

1. Launches 2 agents (`quality` + `implementation`) for final review
2. Focuses on critical/major issues only
3. Iterates until no issues found
4. Moves plan to `completed/` folder on success (on the feature branch under `--worktree`)

*Second review agents are configurable via `prompts/review_second.txt`.*

### Finalize Step (optional)

After all review phases complete successfully, ralphex can run an optional finalize step. Disabled by default.

**What it does:** runs a single Claude Code session with a customizable prompt. The default `finalize.txt` prompt rebases commits onto the default branch and optionally squashes related commits into logical groups.

**How to enable:**

Set `finalize_enabled = true` in `~/.config/ralphex/config` or `.ralphex/config`.

**Behavior:**
- Runs once (no iteration loop)
- Best-effort — failures are logged but don't block success
- Triggers on modes with review pipeline: full, review-only, external-only
- Uses task color (green) for output

**Customization:**

Edit `~/.config/ralphex/prompts/finalize.txt` (or `.ralphex/prompts/finalize.txt`) to change what happens after reviews. Examples: push to remote, send notifications, run deployment scripts, or any post-completion automation. Template variables like `{{DEFAULT_BRANCH}}` are available.

### Plan Move Behavior (optional)

After successful execution, ralphex moves the plan file into `docs/plans/completed/`. Enabled by default.

Under `--worktree` the archive is committed on the feature branch, alongside the ticked plan. The copy in your main checkout is left exactly as it was — for a plan you never committed, it stays there unticked even after the branch merges. Delete it yourself if you don't want it.

A plan that git does not track is moved without a commit when git ignores `completed/` too. `docs/plans/` in `.gitignore` does that; `docs/plans/*.md` does not, so there the plan is committed. A plan outside the repository is also moved without a commit, but it works only from an existing feature branch. An ignored plan is not copied into a worktree, and a worktree whose plan was moved without a commit is kept.

**How to disable:**

Set `move_plan_on_completion = false` in `~/.config/ralphex/config` or `.ralphex/config`. Default is `true`.

**When to disable:** workflows that manage plan file lifecycle externally (e.g. spec-driven tooling where the plan lives inside a bundle that a separate archive step consumes) should opt out so ralphex doesn't fight the external tool's file layout.

### Review-Only Mode

Review-only mode (`--review`) runs the full review pipeline (Phase 2 → Phase 3 → Phase 4) on changes already present on the current branch. This is useful when changes were made outside ralphex — via Claude Code's built-in plan mode, manual edits, other AI agents, or any other workflow.

**Workflow:**

1. Make changes on a feature branch (using any tool or workflow)
2. Commit the changes
3. Run `ralphex --review`

ralphex compares the branch against the default branch (`git diff master...HEAD`), launches multi-agent reviews, and iterates fixes until all agents report clean, an iteration makes no commit, or the review iteration limit is reached. No plan file is required — if provided, it gives reviewers additional context about the intended changes.

```bash
# switch to feature branch with existing changes
git checkout feature-auth

# run review pipeline on those changes
ralphex --review

# optionally pass a plan file for context
ralphex --review docs/plans/add-auth.md
```

### External-Only Mode

External-only mode (`--external-only`, alias `-e`) skips the task and first review phases and runs the external review pipeline (Phase 3 → Phase 4) on changes already present on the current branch. The flag name follows the same cutoff convention as `--review`: it marks where execution starts, not which single phase runs. After the external review loop converges (or hits its iteration limit), the post-external critical/major review (Phase 4) runs to catch regressions from fixes applied during the loop.

If the external review loop finds no issues on its first pass, Phase 4 is skipped automatically because there is nothing to regress.

```bash
# run external review pipeline on current branch changes
ralphex --external-only

# optionally pass a plan file for context
ralphex --external-only docs/plans/feature.md
```

### Codex Executor Mode

The `--codex` flag routes interactive plan creation (`--plan`), design creation and design review (`--design`, `--design-review`), task execution, both review phases, and the optional finalize step through the codex CLI instead of Claude Code. The external review phase is automatically skipped because codex-reviewing-codex is a same-model self-review with weak signal; the cross-model independence between Claude and codex was the original reason that phase existed.

**Why this exists:** users who prefer Codex can run the entire ralphex pipeline through the Codex CLI with one flag.

```bash
# create a plan through codex
ralphex --codex --plan "add user authentication"

# run the full pipeline (task, first review, second review, finalize) through codex
ralphex --codex docs/plans/feature.md

# additionally let codex read project CLAUDE.md as AGENTS.md
ralphex --codex --pass-claude-md docs/plans/feature.md
```

**How it differs from `codex-as-claude.sh`:** the `--codex` flag is the native codex path. It calls the codex CLI directly and configures multi-agent reviews through additive `-c` flag overrides on the codex command line. Review prompts are shared with claude. The `{{agent:<name>}}` expansion produces `spawn_agent` calls for codex and Task-tool calls for claude at runtime. The `scripts/codex-as-claude/codex-as-claude.sh` wrapper still exists for backwards compatibility. It translates codex JSONL output into Claude stream-json events, which adds overhead and keeps Claude-flavored prompt vocabulary in front of a codex model.

**Project CLAUDE.md passthrough (`--pass-claude-md`):** adds `-c project_doc_fallback_filenames=["CLAUDE.md"]` to the codex invocation so codex's native AGENTS.md walk picks up the project-level `./CLAUDE.md` file. This works for project-level CLAUDE.md only. For user-level `~/.claude/CLAUDE.md`, ralphex never modifies the user's codex home (`$CODEX_HOME` when set, else `~/.codex/`). If `~/.claude/CLAUDE.md` exists and the codex home has neither `AGENTS.md` nor `AGENTS.override.md`, ralphex prints a one-time hint suggesting `ln -s ~/.claude/CLAUDE.md ~/.codex/AGENTS.md` for the default home. For a custom home, the hint shows only the destination path and continues; the user opts in by running the command themselves.

**Configuration alternative:** instead of passing `--codex` every run, set it in `~/.config/ralphex/config` or `.ralphex/config`:

```ini
executor       = codex
pass_claude_md = true
```

When `executor = codex` is set in config and the user has also set `external_review_tool = codex` (or `custom`), ralphex automatically overrides `external_review_tool` to `none` and prints a warning to stderr that the config-file value was overridden. Only CLI-flag conflicts are hard errors; config-only conflicts resolve with a warning.

**Mutual exclusion:** the codex executor (whether enabled via `--codex` or `executor = codex` in config) cannot be combined with `--external-only` (alias `-e`), `--codex-only` (alias `-c`), or `--external-review-tool=<X>` where `<X>` is not `none`. `--pass-claude-md` requires the codex executor (CLI `--codex` or config `executor = codex`). Each combination fails with a clear error message at startup.

**Requirements:** `--codex` requires the codex CLI version 0.130.0 or newer. The mode relies on `[features] multi_agent`, `[agents.<name>]` agent registration, and (with `--pass-claude-md`) `project_doc_fallback_filenames`, all supported in 0.130.0. Older codex versions silently ignore unknown `-c` overrides, so a misconfigured run will not error visibly. It will simply behave as if the overrides were absent. There is no runtime version check; verify your codex version with `codex --version` if behavior is unexpected.

**Model selection under `--codex`:** under `--codex` the `--plan-model` / `--task-model` / `--review-model` flags (and their config equivalents `plan_model` / `task_model` / `review_model`) select the model and effort per phase. `--plan-model` sets plan creation and falls back to `--task-model` when unset. `--design-model` (or `design_model`) sets design creation and design review, and falls back to `--plan-model`, then `--task-model`. `--task-model` sets the task phase. `--review-model` sets the review phase and falls back to `--task-model` when unset. Codex builds a separate review executor when the resolved review model/effort differs from task, so tasks and reviews can run on different codex models. Each `model[:effort]` spec is resolved against `codex_model` / `codex_reasoning_effort` (default `gpt-5.6-sol` / `high`): an unset spec inherits those defaults, and each populated half overrides its default (`--task-model=:low` changes effort only). The `max` effort level is claude-only. A spec requesting it under `--codex` is warned about and ignored. So codex model selection is: `--plan-model` / `--design-model` / `--task-model` / `--review-model` (CLI or config), then `codex_model` / `codex_reasoning_effort` in ralphex config, applied as `-c` overrides to the codex CLI; set either codex value to empty (e.g. `codex_model =`) in your user config to inherit that field from `~/.codex/config.toml` instead. Commenting the line out keeps the embedded default. The startup banner under `--codex` shows the resolved plan, design or task model/effort for the current mode, plus a separate `review model` / `review reasoning effort` line when the review phase resolves differently.

### Worktree Isolation

The `--worktree` flag runs plan execution in an isolated git worktree at `.ralphex/worktrees/<branch>`, enabling parallel execution of multiple plans on the same repo without branch conflicts.

**Supported modes:** `--worktree` applies to full mode and `--tasks-only`. `--review`, `--external-only`, `--plan-review` and `--design-review` ignore it for their own work and operate from the current directory. `--plan` and `--story` create the plan in the current directory; if you continue with the implementation, it runs in a worktree. `--design` writes the epic in the current directory. A story that you start from `--design` or `--design-review` follows the `--story` rule.

**Source checkout state:** Uncommitted files in the source checkout do not have to be stashed first. Ralphex lists them in a warning and does not copy them into the generated worktree. An uncommitted selected plan is copied so it can be committed on the feature branch. When you run a plan that was never committed again after an interruption, your file is compared with the copy on its feature branch and with the text that ralphex last committed there as `add plan: <branch>`. If it equals one of them, the branch's copy is kept and finished tasks stay ticked. Any other text is an edit and replaces that copy, ticks included. So a task that you untick back to the committed text does not run again; to start over, delete the branch or pass a new name with `--branch`. A plan that git ignores is refused unless it is already committed, because the worktree would not contain it. Run `git add -f` and `git commit` on the plan first. If its feature branch already exists, that branch does not get the new commit, so pass a new name with `--branch`. A committed plan is also refused when its existing feature branch has that name only in `completed/`, with or without `--worktree`, because the run would take the archived plan and report it as done. For a new plan, pass a new name with `--branch`; without `--worktree`, switch back to the default branch first. To repeat the reviews of a plan that this branch finished, run `ralphex --review` on it. A [`--story`](#story-start) run also copies its uncommitted epic, unless the existing feature branch already has that file: then the branch version stays and ralphex prints a warning. A new feature branch starts at the current `HEAD`; an existing feature branch keeps its own tip. Project configuration, prompts, and agents are loaded from the `.ralphex/` of the checkout ralphex starts in, before the worktree is created, and govern the whole run; a different `.ralphex/` committed on the feature branch is not read. Commit any repository changes the plan needs before starting. An unfinished Git operation in the source checkout remains a hard error, because the worktree is forked from committed state and would carry none of that operation's staged or in-progress changes. In-place branch mode also requires a clean checkout because it creates the feature branch in that same working tree.

**Re-running reviews on a worktree branch:** if the task phase completed in a worktree but the review phase needs to be re-run, `cd` into the worktree directory and run the review from there:

```bash
# find the worktree
ls .ralphex/worktrees/

# run review from inside it
cd .ralphex/worktrees/my-feature-branch
ralphex --review
# or
ralphex --external-only
```

Worktrees are automatically removed on successful completion. Two cases leave one behind: a run that was killed before it could clean up (Ctrl+C removes the worktree and keeps the branch), and a run whose plan archive was not committed — the worktree is kept so anything the archive staged or moved without a commit can be recovered. When the agent moved the plan itself, any other uncommitted file in `completed/` keeps the worktree too. The run still reports success and names the retained worktree; inspect it with `git -C <path> status --ignored`, copy anything you need, and run `git worktree remove <path>` before running that plan again, or the next run refuses with `worktree already exists`. Git refuses to remove a worktree with modified or untracked files, but deletes ignored ones without a warning. If it refuses, commit those files there first, or add `--force` once everything you need is saved.

### Plan Creation

Plans can be created in several ways:
- **Claude Code** - use your own planning workflows
- **Manually** - write markdown files directly in `docs/plans/`
- **`--plan` flag** - integrated option that handles the entire flow
- **Auto-detection** - running `ralphex` without arguments on master/main prompts for plan creation if no plans exist

The `--plan` flag provides a simpler integrated experience:

```bash
ralphex --plan "add health check endpoint"
```

Claude explores your codebase, asks clarifying questions via a terminal picker (fzf or numbered fallback), and generates a complete plan file in `docs/plans/`. When reviewing the draft, you can accept, revise with text feedback, open it in `$EDITOR` for interactive annotation, or reject it.

**Example session:**
```
$ ralphex --plan "add caching for API responses"
[10:30:05] analyzing codebase structure...
[10:30:12] found existing store layer in pkg/store/

QUESTION: Which cache backend?
  > Redis
    In-memory
    File-based
    Other (type your own answer)

[10:30:45] ANSWER: Redis
[10:31:00] continuing plan creation...
[10:32:05] plan written to docs/plans/add-api-caching.md

Review the plan before implementation?
  > External reviewer
    Same agent
    Skip review

Continue with plan implementation?
  > Yes, execute plan
    No, exit
```

**One session and restart:** after an answer, an accept or a revision, ralphex continues the same model session with a short prompt, so the planner does not repeat its research. A new session with the full prompt starts when the executor cannot resume (for example a `*-as-claude` wrapper), there is no git repository, the branch or HEAD changed, or the CLI refuses the resume. Under `--codex`, a `codex_command` wrapper must forward `exec <options> resume <id> -` to codex. If it drops these arguments, each reply starts a new session without the plan instructions.

When a run stops or fails, run `ralphex --plan` again with the same description. ralphex shows the saved question or draft again with no model session. A plan that the earlier run already wrote goes straight to the [plan review](#plan-review). ralphex keeps this state in `plan-state-<stem>.json` beside the progress file. A run that completed starts again from the beginning.

After plan creation and the optional [plan review](#plan-review), you can choose to continue with immediate execution or exit to run ralphex later. Progress is logged to `.ralphex/progress/progress-plan-<name>.txt`.

#### Plan Review

After the plan file is written, ralphex offers a review of that file before implementation. There are two entry points and one implementation:

- `ralphex --plan "description"` - the review runs after the plan is ready. A run that continues into implementation gets the review before the tasks.
- `ralphex --plan-review [plan-file]` - reviews an existing plan file. It asks no planner questions, makes no drafts, and creates no branch or worktree. Without a file argument, the plan selector (fzf or numbered list) picks the plan. After the review it asks `Continue with plan implementation?`, the same as plan mode.

Executing an existing plan directly (full, `--tasks-only`, `--review` modes) runs no plan review.

**Flow:**

```
plan file written
   |
   v
"Review the plan before implementation?"
   External reviewer | Same agent | Skip review
   |
   v
reviewer reads the plan and the code, prints findings
   |
   v
numbered findings --> "Which findings should be applied?"
   |
   v
chosen findings --> planner session edits the plan in place
   |
   v
repeat (max 5 rounds) until Skip review, no issues, or no findings applied
```

**Reviewers:**

| Reviewer | What runs |
|----------|-----------|
| External reviewer | The configured external tool: codex (`codex_command`, `codex_model`, ...) or the custom review script (`custom_review_script`). Listed first when available |
| Same agent | The plan executor (`claude_command`, or codex under `--codex`), read-only |
| Skip review | No review. Always present |

External reviewer is hidden when `external_review_tool = none`, when no custom script is set, and under `--codex` (which forces the external tool to `none`).

**Prompt texts (stable):**

- Reviewer question: `Review the plan before implementation?` with options `External reviewer`, `Same agent`, `Skip review`
- Findings question: `Which findings should be applied?` with options `All findings`, `None`. Use the Other option to type numbers such as `1,3`, `1 3` or `2-4`. An invalid answer is asked again up to 2 times, then counts as none
- Continue question: `Continue with plan implementation?`

**Finding format:** the reviewer prints one finding per line as `CRITICAL|MAJOR|MINOR: <section> - <text>`, or exactly `NO ISSUES FOUND`. ralphex parses findings from stdout only. It keeps only lines that match the format and drops exact duplicates. A custom review script must therefore print its findings on stdout.

**Always interactive:** ralphex asks the reviewer question every time. There is no config option or flag to preselect a reviewer; choose `Skip review` to go on without one. `--plan-review` cannot be combined with `--plan`, `--story`, `--design`, `--design-review`, `--review`, `--external-only`, `--codex-only` or `--tasks-only`. [Design Mode](#design-mode) uses the same review loop for an epic.

```bash
ralphex --plan-review docs/plans/feature.md
```

**Read-only guard:** the review prompt tells the reviewer not to edit files. Because the same-agent reviewer runs with `--dangerously-skip-permissions` in your checkout, the prompt alone cannot stop an edit or a commit. ralphex therefore compares git HEAD, `git status --porcelain` and file content hashes before and after each review (paths under `.ralphex/` are skipped). If anything changed, ralphex logs a warning that names the changed paths, discards that round's findings and ends the review. It restores only the plan file from stored bytes. It does not revert code files or commits. Known limit: the guard cannot tell a reviewer edit from your own edit or commit in another terminal during a review, so such an edit also discards that round's findings.

**Failure rule:** a failed, timed-out or unparseable review never blocks the plan. ralphex logs a warning and continues. Rate limit and quota errors follow the usual `--wait` handling first.

Customize the review prompt with `plan_review.txt` (see [Custom prompts](#custom-prompts)). The review and its questions, answers and warnings are logged to the progress file. In `--plan-review` mode the file is `.ralphex/progress/progress-<plan-stem>-plan-review.txt`.

### Design Mode

A large task needs more than one plan. `--design` writes an epic for it: a design document with one story per future plan. ralphex then reviews the epic, as it reviews a plan. [`--story`](#story-start) plans one story at a time.

```bash
ralphex --design="add data export"                              # write and review a new epic
ralphex --design-review docs/designs/20261207-data-export.md    # review an existing epic
```

```
--design="<task>"                                    --design-review [epic-file]
   |                                                    |
   v                                                    v
question <--> your answer                            select the epic
   |                                                    |
   v                                                    |
draft --> format check --> problems go back             |
   |                       (max 2 times)                |
   v                                                    |
"Review the design draft"                               |
   |  Accept                                            |
   v                                                    |
ralphex writes docs/designs/<YYYYMMDD>-<slug>.md        |
   |                                                    |
   +-------------------------+--------------------------+
                             v
              "Review the design before planning?"  <---+
                External reviewer | Same agent | Skip   |
                             |                          |
                             v                          |
              findings --> revision --> format check ---+
                             |
                             v
              result line, "start a story: ..." command
                             |
                             v
              "Start the first story now?": Start now | Stop here
```

**Note:** the two commands share the review and the end. The creation session never writes a file: ralphex checks each draft before you see it, and writes the draft that you accept. Only a revision session of the review edits the epic.

**Draft and check:** the model reads the code, asks one question at a time and presents the whole epic as a draft. ralphex checks the draft with the rules of the [epic format](#story-start). It sends the problems back to the session, at most 2 times for each draft that you see. After that, it shows the draft with a list of the problems. The last iteration never sends a draft back. You can accept a draft that still has problems: ralphex writes it, and the review can still correct it.

**The epic file:** ralphex writes the accepted draft with one final newline. The slug comes from the title of the draft. It has only `a-z`, `0-9` and `-`, at most 60 characters, and is `design` when nothing else is left. ralphex adds `-2`, `-3` when the slug exists in `docs/designs/` or `docs/designs/completed/`. It never replaces a file. When a file with this slug in `docs/designs/` already has the same content, ralphex uses that file. The folder is not configurable. A design run makes no commit.

**Design review:** the review is the [plan review](#plan-review) loop on an epic. The reviewers, the findings question, the finding format, the limit of 5 rounds, the read-only guard and the failure rule are the same. The differences:

- The reviewer question is `Review the design before planning?`.
- The review prompt is `design_review.txt`. It checks the design, the story split, the dependencies and the facts about the code.
- A revision session applies the chosen findings to the epic in place. It makes no commit.
- After each revision session, ralphex checks the epic format and prints each problem as a warning. A problem never blocks the epic or ends the review.
- The log lines say `design review`. The round header `plan review round N` and the line `plan review findings:` are the same as for a plan.

`--design-review [epic-file]` reviews an existing epic. Without a file argument, ralphex takes the epic from `docs/designs/*.md` (fzf when there is more than one). It uses the title of the epic as the task, asks no design questions and creates no branch or worktree. It keeps no restart state: when a run stops, run the command again. Progress is logged to `.ralphex/progress/progress-<epic file name without .md>-design-review.txt`.

**End of the run:** after the review, ralphex prints the result line and the command line, and then asks `Start the first story now?`. The proposed story is the first one in the file that depends on nothing.

```
design creation completed in <time>, created docs/designs/<file>.md
start a story: ralphex --story=<id> docs/designs/<file>.md
```

`--design-review` prints `design review completed in <time>` in place of the first line. When the epic has format problems at this point, ralphex prints them, offers no story and ends with success.

| Answer | Result |
|---|---|
| `Start now` | Plans the proposed story in the same process, as `--story` does |
| `Stop here` | Ends with success |
| Other, with a story id of the epic | Plans that story |
| Any other answer, or an input error | Ends with success, no story |
| Ctrl+C, or Escape in fzf | The run ends as failed. Run the same command again to get the question again |

A story that you start gets all flags of the run, except `--design`, `--design-model` and `--design-review`. Its plan uses `--plan-model`. An uncommitted epic goes with the story: the story run commits it with the plan on the story branch (see [Story Start](#story-start)).

**Model:** `--design-model` or `design_model` sets the model and effort of design creation, of the `Same agent` reviewer and of the revision session, as `model[:effort]`. An empty value falls back to `--plan-model` / `plan_model`, then `--task-model` / `task_model`. A value of `:` is a set value: it stops the fallback and selects no model or effort. The External reviewer uses the external review settings. The startup banner and the progress file header show the value.

**One session and restart:** the rules are those of [plan creation](#plan-creation). One session continues after each answer or revision. When a run stops or fails, run `--design` again with the same task. ralphex shows the saved question or draft with no model session. Check problems and revision feedback that no new draft has applied go to the session again. When the epic is already written, ralphex starts no creation session and goes to the review. When that file no longer exists, design creation starts again. A run that completed starts again from the beginning.

Customize the prompts with `make_design.txt` and `design_review.txt` (see [Custom prompts](#custom-prompts)). Progress of `--design` is logged to `.ralphex/progress/progress-design-<task>.txt`. `--design` needs a task. It cannot be combined with `--plan`, `--story`, `--plan-review`, `--design-review`, `--review`, `--external-only`, `--codex-only`, `--tasks-only` or a file argument. `--design-review` cannot be combined with `--design`, `--plan`, `--story`, `--plan-review`, `--review`, `--external-only`, `--codex-only` or `--tasks-only`.

#### Contract for autopilot

A driver such as the autopilot plugin can run the design step and read these texts. They are stable. `ralphex` in the command line stands for the name of the installed program.

| Item | Value |
|---|---|
| Start | `ralphex --no-color --design "<task>"`, or `ralphex --no-color --design-review <epic-file>`. `--wait` and `--codex` work as for `--plan` |
| Questions | The same menus as plan creation (fzf, or the numbered list on stdin) |
| Draft title line | `━━━ Design Draft ━━━` |
| Draft question and menu | `Review the design draft`: `Accept`, `Revise`, `Interactive review`, `Reject` |
| Review question | `Review the design before planning?`: `External reviewer` (only when available), `Same agent`, `Skip review` |
| Review round header and findings line | `plan review round N` and `plan review findings:`, also in a design review |
| Findings question | `Which findings should be applied?`: `All findings`, `None` |
| Result line | `design creation completed in <time>, created docs/designs/<file>.md`; for `--design-review`: `design review completed in <time>` |
| Command line | `start a story: ralphex --story=<id> <epic-file>`. The path is relative to the repository root, absolute for an epic outside it, and in double quotes only when it holds a space. Not printed for an epic with format problems |
| End question | `Start the first story now?`: `Start now`, `Stop here`. Not asked for an epic with format problems |
| Git | ralphex does not commit the epic. A revision session is told to make no commit |

### Story Start

An epic is a design document that splits a large task into stories, one story per future plan. You can write one with [`--design`](#design-mode) or by hand. `--story` plans one story of an epic:

```bash
ralphex --story=2 docs/designs/20261207-native-design-step.md
```

ralphex makes the plan description from the story: the epic path, the scope, `Depends on`, `Done when` and the open questions of the story. Plan creation, the [plan review](#plan-review) and `Continue with plan implementation?` then work as with `--plan`, with `--plan-model`. Without a file argument, ralphex takes the epic from `docs/designs/*.md` (fzf when there is more than one).

**Epic format:** ralphex applies the rules of the autopilot design check. An epic must have:

- a table row `| Status | ... |` before the first `##` heading
- the `##` sections Goal, Non-goals, Today (or Current state), Target architecture, Implementation steps (or Implementation stories), Open questions and Decision log
- in Implementation steps, a code block with the dependency graph and a `**Note:**` line after it
- one `### Story <id> — <title>` (or `### Step`) heading for each story, where the id is a number with an optional letter
- in each story, one `**Depends on:**` line (`none` or ids) and one `**Done when:**` line

Ids must be unique, and dependencies must exist and must not form a cycle. A row of an Open questions table belongs to a story when its Story or Step column names the id; in a table without that column, a cell must say `Story <id>` or `Step <id>`. See [this epic](docs/designs/completed/20261203-persistent-session-resume.md) for an example.

**Epic check:** Check problems or an unknown story id stop the run before a model session starts, and the message says what to do. ralphex prints the `Depends on` line of the story but does not block on it, because it keeps no story states.

**An uncommitted epic goes with the story.** It does not block the story branch. When you continue with the implementation, ralphex commits it with the plan:

| Where the run starts | Where the epic is committed |
|---|---|
| Default branch | The new story branch, or the story worktree with `--worktree` (the main checkout copy stays) |
| Existing feature branch | That branch. ralphex prints the branch name before the commit |
| Detached HEAD | No commit |

With `--worktree`, start on the default branch: on another branch or a detached HEAD, the implementation stops with an error after plan creation.

ralphex never commits the epic to the default branch. An epic outside the repository is never committed. If you answer no to `Continue with plan implementation?`, ralphex prints how to commit the epic before a later run.

Progress is logged to `.ralphex/progress/progress-story-<epic file name without .md>-<id>.txt`. `--story` cannot be combined with `--plan`, `--design`, `--design-review`, `--plan-review`, `--review`, `--external-only`, `--codex-only` or `--tasks-only`.

## Installation

### macOS with Homebrew

This fork's Homebrew package is named `ralphex.windows`. Tap the repository and install the release for Apple Silicon or Intel Macs:

```bash
brew tap svtlv/ralphex https://github.com/svtlv/ralphex.git
brew install --cask ralphex.windows
ralphex.windows --version
```

The package installs the `ralphex.windows` command and Bash, Zsh, and Fish completions. Use `ralphex.windows` in place of `ralphex` in the examples below. To update:

```bash
brew update
brew upgrade --cask ralphex.windows
```

If an older cask installed the executable as `ralphex`, reinstall after updating the tap to get the corrected command name, even when the release version is unchanged:

```bash
brew update
brew reinstall --cask ralphex.windows
ralphex.windows --version
```

### Linux and macOS installer

Install the latest published release for `amd64` or `arm64`, without Go or root access:

```bash
curl -fsSL https://raw.githubusercontent.com/svtlv/ralphex/windows/scripts/install.sh | sh
```

The installer verifies the archive's SHA-256 checksum and installs `ralphex` into `~/.local/bin`. Add that directory to your shell configuration (`~/.zshrc` for Zsh or `~/.bashrc` for Bash), then open a new terminal:

```bash
export PATH="$HOME/.local/bin:$PATH"
ralphex --version
```

Run the installer again to update. To pin a release or choose another installation directory:

```bash
curl -fsSL https://raw.githubusercontent.com/svtlv/ralphex/windows/scripts/install.sh \
  | RALPHEX_VERSION=v1.7.0-windows.2 RALPHEX_INSTALL_DIR="$HOME/.local/bin" sh
```

### Linux packages

Download the `.deb` or `.rpm` matching your architecture (`amd64` or `arm64`) from [this fork's releases](https://github.com/svtlv/ralphex/releases), then install it with your package manager:

```bash
# Debian / Ubuntu (replace the filename with the downloaded package)
sudo apt install ./ralphex_1.7.0-windows.2_linux_amd64.deb

# Fedora / RHEL
sudo dnf install ./ralphex_1.7.0-windows.2_linux_amd64.rpm

ralphex --version
```

Packages include shell completions. To update, download and install the newer package using the same command.

### From source (all platforms)

```bash
go install github.com/svtlv/ralphex/cmd/ralphex.windows@windows
```

Use `@windows` to install the latest commit on this fork's `windows` branch, which may include changes newer than the latest published release. Go treats `-windows.N` tags as prereleases, so `@latest` prefers the stable upstream tag instead.

On Windows, `go install` names the binary `ralphex.windows.exe`, allowing this fork to coexist with another `ralphex.exe`. On Linux and macOS, it installs `ralphex.windows`; use that command in place of `ralphex` in the examples. To build from a Windows checkout, run `make -f build/windows/Makefile build`; the output is `.bin/ralphex.windows.exe` for the `windows` branch and `.bin/ralphex.windows.<branch>.exe` for other branches (or tags).

Go installs commands into `GOBIN` when set, otherwise the first `GOPATH` directory's `bin` folder (normally `~/go/bin`). Add the installation directory to your shell configuration on Linux or macOS:

```bash
export PATH="$HOME/go/bin:$PATH"
# If you configured GOBIN or GOPATH, use its bin directory instead.
ralphex.windows --version
```

On Windows, add the Go bin directory to your user `Path` and open a new terminal.

### Manual Linux and macOS installation

Download the archive for your OS and architecture from [this fork's releases](https://github.com/svtlv/ralphex/releases), extract `ralphex`, and place it in a directory on your `PATH`. Linux releases also include DEB and RPM packages. Archives include shell completions.

### Windows installer

Run this in PowerShell:

```powershell
irm https://raw.githubusercontent.com/svtlv/ralphex/windows/scripts/install-windows.ps1 | iex
```

The installer downloads the latest Windows release from this repository, installs only `ralphex.windows.exe` under `%LOCALAPPDATA%\Programs\ralphex`, and adds that directory to your user `PATH`. Use `ralphex.windows.exe` in place of `ralphex` in the examples to run this fork alongside another `ralphex.exe`. Open a new terminal, then verify the installation:

```powershell
ralphex.windows.exe --version
```

If you used an older installer, its `ralphex.exe` copy remains in the installation directory. You can remove that old copy manually; keep any separately installed `ralphex.exe` you want to continue using.

### Manual Windows installation

Download the archive for your architecture from [this fork's releases](https://github.com/svtlv/ralphex/releases), extract `ralphex.windows.exe`, and place it in a directory on your `PATH`.

Release tags use `v<upstream-version>-windows.<increment>`. For example, `v1.7.0-windows.1` is the first fork release based on upstream `v1.7.0`. The `windows` suffix identifies the fork; releases include Linux, macOS, and Windows. Increment the final number for fork-only releases and reset it to `1` after adopting a newer upstream version.

See [Release setup](docs/windows-release.md) for the release procedure and repository permissions.

### Install the Claude Code or Codex skill

This repository is also a plugin marketplace. The plugin `ralphex` holds two skills: `ralphex` explains the modes and options, and `ralphex-setup` installs, upgrades and configures ralphex for the current repository.

```
# Claude Code
/plugin marketplace add svtlv/ralphex
/plugin install ralphex@ralphex

# Codex
codex plugin marketplace add svtlv/ralphex
codex plugin add ralphex@ralphex
```

Then call `/ralphex` or `/ralphex-setup` in Claude Code, or `$ralphex` or `$ralphex-setup` in Codex. See the [marketplace skill page](https://svtlv.github.io/ralphex/docs/marketplace/) for details.

### Using Docker

Download the wrapper script and install to PATH:

```bash
curl -sL https://raw.githubusercontent.com/svtlv/ralphex/windows/scripts/ralphex-dk.sh -o /usr/local/bin/ralphex
chmod +x /usr/local/bin/ralphex
```

The script defaults to the Go image (`ralphex-go`). For other languages, build a custom image from the base with your toolchain installed (see [Available images](#available-images) for examples), then point the wrapper at it:
```bash
export RALPHEX_IMAGE=my-ralphex
```

Then use `ralphex` as usual - it runs in a container with Claude Code and Codex pre-installed. The script shows which image it's using at startup.

**Why use Docker?** ralphex runs Claude Code with `--dangerously-skip-permissions`, giving it full access to execute commands and modify files. Running in a container provides isolation - Claude can only access the mounted project directory, not your entire system. This makes autonomous execution significantly safer.

<details markdown>
<summary>Isolation details</summary>

**Container CAN access (read-write):**
- Project directory mounted at `/workspace` - full access to create, modify, delete files
- Git operations within the project (branch, commit, etc.)
- `~/.claude/.credentials.json` and `~/.codex/auth.json` - bind-mounted individually into the container's home so OAuth token refreshes persist back to the host instead of being lost when the container exits. Claude credentials kept only in the macOS keychain are copied instead, see "Claude login in the macOS keychain" below

**Container CAN access (read-only):**
- `~/.claude/` - settings, commands, skills, and agents (copied into the container at startup)
- `~/.codex/` - codex config if present
- `~/.config/ralphex/` - user-level ralphex configuration
- `~/.gitconfig` - git identity for commits
- Global gitignore (`core.excludesFile`) - auto-detected and mounted
- `.ralphex/` - project-level configuration if present

**Container CANNOT access:**
- Host filesystem outside mounted directories
- Other projects or repositories
- SSH keys, AWS credentials, or other secrets in `~/.ssh`, `~/.aws`, etc.
- System files, binaries, or configurations
- Other running processes or containers

**Network:** Full network access (required for Claude API calls)

**Privileges:** Runs as non-root user with no elevated capabilities

</details>

**Volume mounts:**
- **Read-only**: `~/.claude` and `~/.codex` mounted to `/mnt/`, copied at startup to preserve isolation (the two credential files below are bind-mounted separately instead of copied)
- **Read-write (single-file)**: `~/.claude/.credentials.json` and `~/.codex/auth.json` bind-mounted to the matching paths under the container's home, so refreshed OAuth tokens are written back to the host. Only when the file exists on the host; macOS keychain credentials are mounted read-only and copied
- **Read-write**: project directory (`/workspace`) - where ralphex creates branches, edits code, and commits
- **Extra mounts**: user-defined volumes via `-v`/`--volume` flags or `RALPHEX_EXTRA_VOLUMES` env var

**Requirements:**
- Python 3.9+ (for the wrapper script)
- Docker installed and running
- Claude Code credentials in `~/.claude/` (or in `$CLAUDE_CONFIG_DIR` when set)
- Codex credentials in `~/.codex/` (optional, for codex review phase)
- Git config in `~/.gitconfig` (for commits)

**Environment variables:**
- `RALPHEX_IMAGE` - Docker image to use (default: `ghcr.io/svtlv/ralphex-go:latest`). CLI flag: `--image`
- `RALPHEX_PORT` - Port for web dashboard when using `--serve` (default: `8080`). CLI flag: `--port`
- `RALPHEX_CONFIG_DIR` - Custom config directory (default: `~/.config/ralphex`). Overrides global config location for prompts, agents, and settings
- `CLAUDE_CONFIG_DIR` - Claude config directory (default: `~/.claude`). Use for alternate Claude installations (e.g., `~/.claude2`). Works both with Docker wrapper (volume mounts and keychain derivation) and non-Docker usage (passed through to Claude Code directly). Keychain service name is derived automatically from the path.
- `RALPHEX_EXTRA_VOLUMES` - Extra volume mounts, comma-separated (e.g., `/data:/mnt/data:ro,/models:/mnt/models`). Entries without `:` are silently skipped
- `RALPHEX_EXTRA_ENV` - Extra environment variables, comma-separated (e.g., `DEBUG=1,API_KEY`). Format: `VAR=value` or `VAR` (inherit from host). Security warning emitted for sensitive names (KEY, SECRET, TOKEN, etc.) with explicit values - use name-only form for secure credential passing
- `RALPHEX_DOCKER_SOCKET` - Enable Docker socket mount: `1`, `true`, or `yes` (Docker wrapper only). CLI flag: `--docker`
- `RALPHEX_DOCKER_NETWORK` - Docker network mode (e.g., `host`, `my-network`). Useful for reaching docker-compose services. CLI flag: `--network`
- `RALPHEX_CLI_UPDATE` - Refresh claude/codex to their current npm releases at container start: `1`, `true`, or `yes` (Docker images only). Off by default in the base image; baked on in `ralphex-go`
- `TZ` - Override container timezone (default: auto-detected from host via `/etc/localtime`). Example: `TZ=Europe/Berlin ralphex docs/plans/feature.md`
- `RALPHEX_CLAUDE_PROVIDER` - Claude provider mode: `default` or `bedrock` (Docker wrapper only)

**CLI freshness in the container:**

The image installs claude and codex unpinned, so a published tag freezes them at whatever npm served on that build. Both ship far more often than ralphex is tagged, and a stale claude fails silently rather than loudly: a short model alias like `sonnet` resolves to whatever that build knew about, so `--task-model=sonnet` can quietly run an older model. Claude's own updater cannot help here, since npm installs it root-owned and the container runs as the `app` user.

Setting `RALPHEX_CLI_UPDATE=1` refreshes both CLIs to their current npm releases on start, before dropping privileges. It usually adds about 5 seconds and is capped by a 90 second deadline. Best effort: if npm fails or the deadline is hit, the versions baked into the image are used and the run continues. If the install succeeds but a CLI does not run, the container says so rather than failing later without explanation.

The base `ralphex` image leaves this **off** so anyone building on it gets no surprise npm install, network call, or version drift at container start. The `ralphex-go` image (the wrapper's default) bakes it **on**, so the common path stays current. Enable it yourself for a single run:

```bash
RALPHEX_CLI_UPDATE=1 ralphex docs/plans/feature.md
```

Or bake it into a custom image so every run refreshes:

```dockerfile
FROM ghcr.io/svtlv/ralphex:latest
ENV RALPHEX_CLI_UPDATE=1
```

**Claude login in the macOS keychain:**

On macOS, Claude Code often keeps its login in the keychain rather than in `~/.claude/.credentials.json`. The wrapper mounts an extracted keychain entry read-only, then copies it into the container's writable home. Refreshed credentials stay inside the container and are not written back to the keychain. Refresh tokens rotate, so the next run, or Claude Code on the host, can find the stored refresh token already used and require signing in again. Codex is not affected: `~/.codex/auth.json` is a file on disk and refreshes are written through to it.

To use a long-lived token instead of the copied login credentials, generate one on the host and pass it by name:

```bash
claude setup-token                    # prints a one-year OAuth token (Pro, Max, Team or Enterprise plan)
export CLAUDE_CODE_OAUTH_TOKEN=<token>
ralphex -E CLAUDE_CODE_OAUTH_TOKEN docs/plans/feature.md
```

Claude Code prefers this token over stored login credentials. The name-only `-E` form (or `RALPHEX_EXTRA_ENV=CLAUDE_CODE_OAUTH_TOKEN`) inherits the value from the host environment, so it never appears on the docker command line. The wrapper still requires a regular Claude login on the host (keychain or `~/.claude/.credentials.json`) before it starts, so the token adds to that login and does not replace it.

**Docker socket support:**

The `--docker` flag (or `RALPHEX_DOCKER_SOCKET=1`) mounts the host Docker socket into the container, enabling testcontainers and Docker-dependent workflows:

```bash
ralphex --docker docs/plans/feature.md
ralphex --docker --dry-run   # verify socket mount in command
```

- Auto-detects socket GID and passes `DOCKER_GID` env var for baseimage group setup
- Emits security warning on Linux (macOS has VM isolation, no warning needed)
- Exits with error if socket file doesn't exist (fail-fast, no silent degradation)

**AWS Bedrock support:**

When `--claude-provider=bedrock` or `RALPHEX_CLAUDE_PROVIDER=bedrock` is set:
- Keychain credential extraction is skipped (not needed for Bedrock auth)
- AWS credentials are automatically exported from `AWS_PROFILE` via `aws configure export-credentials`
- Required Bedrock env vars are passed to container: `CLAUDE_CODE_USE_BEDROCK`, `AWS_REGION`, credentials

Required environment for Bedrock:
- `AWS_REGION` - AWS region where Bedrock is enabled
- `AWS_PROFILE` or `AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY` - authentication

Note: `CLAUDE_CODE_USE_BEDROCK=1` is automatically set when using `--claude-provider=bedrock`.

```bash
# with AWS profile (credentials exported automatically)
export AWS_PROFILE=my-bedrock-profile
export AWS_REGION=us-east-1
ralphex --claude-provider=bedrock docs/plans/feature.md

# or use env var for session-wide setting
export RALPHEX_CLAUDE_PROVIDER=bedrock
ralphex docs/plans/feature.md
```

See [Bedrock setup documentation](docs/bedrock-setup.md) for detailed IAM policies and setup instructions.

**Extra volume mounts:**
```bash
# via CLI flags (can use multiple -v)
ralphex -v /data:/mnt/data:ro -v /models:/mnt/models docs/plans/feature.md

# via environment variable (comma-separated)
RALPHEX_EXTRA_VOLUMES="/data:/mnt/data:ro,/models:/mnt/models" ralphex docs/plans/feature.md
```

**Extra environment variables:**
```bash
# via CLI flags (can use multiple -E)
ralphex -E DEBUG=1 -E API_KEY docs/plans/feature.md

# via environment variable (comma-separated)
RALPHEX_EXTRA_ENV="DEBUG=1,LOG_LEVEL=verbose" ralphex docs/plans/feature.md

# name-only form inherits value from host (recommended for secrets)
export API_KEY=secret123
ralphex -E API_KEY docs/plans/feature.md

# values containing commas require -E flag (env var splits on commas)
ralphex -E "TAGS=foo,bar,baz" docs/plans/feature.md
```

**Debugging:**
```bash
ralphex --dry-run docs/plans/feature.md  # show docker command without executing
```

The `--dry-run` flag prints the full `docker run` command that would be executed. Useful for debugging container configuration or copying the command for manual execution.

Note: inherited env vars (`-E FOO` without `=value`) won't work when copying the command to a different shell. Use explicit values for portability.

**Updating:**
```bash
ralphex --update         # pull latest docker image
ralphex --update-script  # update the wrapper script itself
```

<a id="available-images"></a>
<details markdown>
<summary>Available images</summary>

Two images are published:

| Image | Description |
|-------|-------------|
| `ghcr.io/svtlv/ralphex:latest` | Base image with Claude Code, Codex, and core tools |
| `ghcr.io/svtlv/ralphex-go:latest` | Go development (extends base with Go toolchain) |

**Base image includes:**

| Tool | Version | Purpose |
|------|---------|---------|
| Claude Code | latest | AI coding assistant |
| Codex | latest | External code review |
| fya | latest | Optional claude print-mode wrapper (PTY-backed) |
| Node.js/npm | 24.x | Required for Claude Code |
| Python/pip | 3.x | Scripts and automation |
| git | 2.x | Version control |
| docker-cli | - | Docker client for container workflows |
| make | 4.x | Build automation |
| gcc, musl-dev | - | C compiler for native extensions |
| bash | 5.x | Shell |
| fzf | - | Fuzzy finder for plan selection |
| ripgrep | - | Fast search (used by Claude Code) |

**Go image adds:**

| Tool | Version | Purpose |
|------|---------|---------|
| Go | 1.27.5 | Go compiler and runtime |
| golangci-lint | latest | Go linter |
| moq | latest | Mock generator |
| goimports | latest | Import formatter |

**For Go projects**, use the `-go` image:
```bash
RALPHEX_IMAGE=ghcr.io/svtlv/ralphex-go:latest ralphex docs/plans/feature.md
```

**For other languages**, create a custom image by extending the base with your language toolchain. The Go image (`Dockerfile-go`) shows the pattern:

```dockerfile
FROM ghcr.io/svtlv/ralphex:latest

# install go from official distribution
ARG GO_VERSION=1.27.5
RUN ARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/') && \
    wget -qO- "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz" | tar -xz -C /usr/local

ENV GOROOT=/usr/local/go
ENV GOPATH=/home/app/go
ENV PATH="${PATH}:${GOROOT}/bin:${GOPATH}/bin"

# install go tools
RUN wget -qO- https://raw.githubusercontent.com/golangci/golangci-lint/HEAD/install.sh | sh -s -- -b /usr/local/bin && \
    GOBIN=/usr/local/bin go install github.com/matryer/moq@latest && \
    GOBIN=/usr/local/bin go install golang.org/x/tools/cmd/goimports@latest
```

Same approach for Rust, Java, or any other language:
```dockerfile
FROM ghcr.io/svtlv/ralphex:latest

# rust
RUN apk add --no-cache rust cargo
ENV CARGO_HOME=/home/app/.cargo PATH="${PATH}:${CARGO_HOME}/bin"

# java
RUN apk add --no-cache openjdk21-jdk
ENV JAVA_HOME=/usr/lib/jvm/java-21-openjdk PATH="${PATH}:${JAVA_HOME}/bin"
```

Add `ENV RALPHEX_CLI_UPDATE=1` to your image if you want it to refresh claude/codex to the latest npm release on every container start, the way `ralphex-go` does. The base image leaves it off.

Build and use:
```bash
docker build -t my-ralphex -f Dockerfile.python .
RALPHEX_IMAGE=my-ralphex ralphex docs/plans/feature.md
```

</details>

Example with custom port:
```bash
RALPHEX_PORT=3000 ralphex --serve --port=3000 docs/plans/feature.md
```

## Usage

**Note:** ralphex must be run from the repository root directory (where `.git` is located).

```bash
# execute plan with task loop + reviews
ralphex docs/plans/feature.md

# select plan with fzf, or create one interactively if none exist
ralphex

# review-only mode (skip task execution)
ralphex --review docs/plans/feature.md

# external-only mode (skip tasks and first review, run only external review loop)
ralphex --external-only

# codex executor mode (run task, review, and finalize phases through codex; skip external review)
ralphex --codex docs/plans/feature.md

# codex executor mode with project CLAUDE.md passthrough (codex reads CLAUDE.md as AGENTS.md)
ralphex --codex --pass-claude-md docs/plans/feature.md

# tasks-only mode (run only task phase, skip all reviews)
ralphex --tasks-only docs/plans/feature.md

# run in isolated git worktree (full and tasks-only modes only)
ralphex --worktree docs/plans/feature.md

# override default branch for review diffs
ralphex --review --base-ref develop
ralphex --review --base-ref abc1234 --skip-finalize

# initialize local .ralphex/ config in current project (commented-out defaults)
ralphex --init

# interactive plan creation
ralphex --plan "add user authentication"

# review an existing plan file before implementation
ralphex --plan-review docs/plans/feature.md

# write an epic for a large task, review it, then optionally start its first story
ralphex --design="add data export"

# review an existing epic (without a file, pick one from docs/designs/)
ralphex --design-review docs/designs/20261207-native-design-step.md

# plan story 2 of an epic, then optionally implement it
ralphex --story=2 docs/designs/20261207-native-design-step.md

# with custom max iterations
ralphex --max-iterations=100 docs/plans/feature.md

# limit external review iterations (0 = auto, derived from max-iterations)
ralphex --max-external-iterations=5 docs/plans/feature.md

# terminate external review after 3 unchanged rounds (stalemate detection)
ralphex --review-patience=3 docs/plans/feature.md

# wait and retry on rate limit (instead of exiting)
ralphex --wait=1h docs/plans/feature.md

# use a stronger model for plan creation
ralphex --plan-model=fable:high --plan="add caching"

# use different models for tasks and reviews
ralphex --task-model=opus --review-model=sonnet:low docs/plans/feature.md

# use provider overrides for one run without editing config
ralphex --claude-command=/path/to/codex-as-claude.sh --external-review-tool=custom --custom-review-script=/path/to/review.sh docs/plans/feature.md

# set per-session timeout to kill hanging sessions (external review in Claude mode excluded)
ralphex --session-timeout=30m docs/plans/feature.md

# kill claude/codex executor session when no output for 5 minutes
ralphex --idle-timeout=5m docs/plans/feature.md

# preserve ANTHROPIC_API_KEY in the claude child env (for API-key auth users)
ralphex --preserve-anthropic-api-key docs/plans/feature.md

# with web dashboard
ralphex --serve docs/plans/feature.md

# web dashboard on custom port
ralphex --serve --port=3000 docs/plans/feature.md
```

### Options

| Flag | Description | Default |
|------|-------------|---------|
| `-m, --max-iterations` | Maximum task iterations | 50 |
| `--max-external-iterations` | Override external review iteration limit (0 = auto) | 0 |
| `--review-patience` | Terminate external review after N unchanged rounds (0 = disabled) | 0 |
| `-r, --review` | Skip task execution, run full review pipeline | false |
| `-e, --external-only` | Skip tasks and first review, run only external review loop | false |
| `-c, --codex-only` | Alias for `--external-only` (deprecated) | false |
| `--codex` | Use codex CLI as the executor for plan and design creation, design review, task, review, and finalize phases. Skips the external review phase (codex-reviewing-codex is a same-model self-review with weak signal). Requires codex CLI ≥ 0.130.0 | false |
| `--pass-claude-md` | Pass project `CLAUDE.md` to codex via `-c project_doc_fallback_filenames=["CLAUDE.md"]`. User-level `~/.claude/CLAUDE.md` is NOT auto-passed (a one-time setup hint is shown). Requires the codex executor (`--codex` or `executor = codex`) | false |
| `-t, --tasks-only` | Run only task phase, skip all reviews | false |
| `-b, --base-ref` | Override default branch for review diffs (branch name or commit hash) | auto-detect |
| `--skip-finalize` | Skip finalize step even if enabled in config | false |
| `--plan-model` | Model for plan creation as `model[:effort]` (falls back to `--task-model`). Same syntax and wrapper behavior as `--task-model`. Under `--codex`, selects the codex plan-creation model/effort | empty |
| `--design-model` | Model for design creation and design review as `model[:effort]` (falls back to `--plan-model`, then `--task-model`). Same syntax and wrapper behavior as `--task-model`. Under `--codex`, selects the codex design model/effort | empty |
| `--task-model` | Model for task execution as `model[:effort]` (e.g., `opus`, `opus:high`, `:medium`). Effort values: `low`, `medium`, `high`, `xhigh`, `max`. Appended as `--model <m>` and/or `--effort <e>` to `claude_command`; custom wrappers may ignore or implement the flags. Under `--codex`, selects the codex task-phase model/effort instead (see *Model selection under `--codex`*) | empty |
| `--review-model` | Model for review phases as `model[:effort]` (falls back to `--task-model`). Same syntax and wrapper behavior as `--task-model`. Under `--codex`, selects the codex review-phase model/effort | empty |
| `--claude-command` | Override the Claude-compatible command for this run | config/default |
| `--claude-args` | Override Claude-compatible command arguments for this run. Use `--claude-args=` to clear configured/default args | config/default |
| `--external-review-tool` | Override external review tool for this run (`codex`, `custom`, or `none`) | config/default |
| `--custom-review-script` | Override custom external review script for this run | config/default |
| `--wait` | Wait duration before retrying on rate limit (e.g., `1h`, `30m`) | disabled |
| `--session-timeout` | Per-session timeout for task/review executor (e.g., `30m`, `1h`). Applies to Claude calls in default executor mode and every executor call under `--codex`; external codex/custom review in Claude mode is not affected. A timed-out session is resumed once in the task phase, the review loop and plan or design creation, then dropped (see Transient retry) | disabled |
| `--idle-timeout` | Kill executor session when no output for specified duration (e.g., `5m`). Resets on each output line. Applies to the claude executor in default mode and to every executor call under `--codex`; external codex review in default-claude mode is NOT affected (preserves master behavior). Custom review is also not affected | disabled |
| `--worktree` | Run in isolated git worktree (full and tasks-only modes only) | false |
| `--preserve-anthropic-api-key` | Pass `ANTHROPIC_API_KEY` through to claude (for users authenticating Claude Code via API key rather than OAuth/keychain) | false |
| `--plan` | Create plan interactively (provide description) | - |
| `--plan-review` | Review an existing plan file (positional argument, or pick with the selector) and apply chosen findings; no branch or worktree is created | false |
| `--design` | Write an epic interactively (provide the task) to `docs/designs/` and review it. See [Design Mode](#design-mode) | - |
| `--design-review` | Review an existing epic (positional argument, or pick from `docs/designs/`) and apply chosen findings; no branch or worktree is created. See [Design Mode](#design-mode) | false |
| `--story` | Plan one story of an epic (story id; epic file as positional argument, or pick from `docs/designs/`). See [Story Start](#story-start) | - |
| `-s, --serve` | Start web dashboard for real-time streaming | false |
| `-p, --port` | Web dashboard port (used with `--serve`) | 8080 |
| `-w, --watch` | Directories to watch for progress files (repeatable) | - |
| `-d, --debug` | Enable debug logging | false |
| `--no-color` | Disable color output | false |
| `--init` | Initialize local `.ralphex/` config in current project | - |
| `--reset` | Interactively reset global config to embedded defaults | - |
| `--dump-defaults` | Extract raw embedded defaults to specified directory | - |
| `--config-dir` | Custom config directory (env: `RALPHEX_CONFIG_DIR`) | `~/.config/ralphex` |

## Plan File Format

Plans are markdown files with task sections. Each task has checkboxes that claude marks complete.

```markdown
# Plan: Add User Authentication

## Overview
Add JWT-based authentication to the API.

## Validation Commands
- `go test ./...`
- `golangci-lint run`

### Task 1: Add auth middleware
- [ ] Create JWT validation middleware
- [ ] Add to router for protected routes
- [ ] Add tests
- [ ] Mark completed

### Task 2: Add login endpoint
- [ ] Create /api/login handler
- [ ] Return JWT on successful auth
- [ ] Add tests
- [ ] Mark completed
```

**Requirements:**
- Task headers must use `### Task N:` or `### Iteration N:` format (N can be integer or non-integer like `2.5`, `2a`)
- Checkboxes: `- [ ]` (incomplete) or `- [x]` (completed)
- Checkboxes belong only in Task sections (`### Task N:` or `### Iteration N:`). Do not put checkboxes in Success criteria, Overview, or Context — they cause extra loop iterations. The agent handles them gracefully when present, but plan authors should avoid them for best behavior.
- Include `## Validation Commands` section with test/lint commands
- Place plans in `docs/plans/` directory (configurable via `plans_dir`)

## Review Agents

The review pipeline is fully customizable. ralphex ships with sensible defaults that work for any language, but you can modify agents, add new ones, or replace prompts entirely to match your specific workflow.

### Default Agents

These 5 agents cover common review concerns and work well out of the box. Customize or replace them based on your needs:

| Agent | Phase | Purpose |
|-------|-------|---------|
| `quality` | 1st & 2nd | bugs, security issues, race conditions |
| `implementation` | 1st & 2nd | verifies code achieves stated goals |
| `testing` | 1st only | test coverage and quality |
| `simplification` | 1st only | detects over-engineering |
| `documentation` | 1st only | checks if docs need updates |

### Agent Options (Frontmatter)

Agent files support optional YAML frontmatter for per-agent configuration:

```txt
---
model: haiku
agent: code-reviewer
---
Review the code for quality issues...
```

| Option | Values | Description |
|--------|--------|-------------|
| `model` | `haiku`, `sonnet`, `opus`, `fable` | Claude model for this agent |
| `agent` | any string | Claude Code Task tool subagent type |

Both options are optional. Without frontmatter, agents use default model and `general-purpose` subagent type. Full model IDs (e.g. `claude-sonnet-4-5-20250929`) are normalized to short keywords (`sonnet`) since Claude Code only accepts `haiku`, `sonnet`, `opus`, `fable`. Invalid model values are dropped with a warning.

### Template Syntax

Custom prompt files support variable expansion. All variables use the `{{VARIABLE}}` syntax.

**Available variables:**

| Variable | Description | Example value |
|----------|-------------|---------------|
| `{{PLAN_FILE}}` | Path to the plan file being executed | `docs/plans/feature.md` |
| `{{PROGRESS_FILE}}` | Path to the progress log file | `.ralphex/progress/progress-feature.txt` |
| `{{GOAL}}` | Human-readable goal description | `implementation of plan at docs/plans/feature.md` |
| `{{DEFAULT_BRANCH}}` | Default branch name (overridable via `--base-ref` or `default_branch` config) | `main`, `master`, `origin/main` |
| `{{PLAN_DESCRIPTION}}` | What the plan should achieve, or the task of a design (plan creation, design creation, plan review and design review prompts only) | `add health check endpoint` |
| `{{agent:name}}` | Expands to Task tool instructions for the named agent | (see below) |

**Agent references:**

Reference agents in prompt files using `{{agent:name}}` syntax:

```
Launch the following review agents in parallel:
{{agent:quality}}
{{agent:implementation}}
{{agent:testing}}
```

Each `{{agent:name}}` expands to Task tool instructions that tell Claude Code to run that agent. Variables inside agent content are also expanded, so agents can use `{{DEFAULT_BRANCH}}` or other variables.

### Customization

The entire system is designed for customization - both task execution and reviews:

**Agent files** (`~/.config/ralphex/agents/`):
- On first run, ralphex installs 5 default agent files as commented-out templates. These serve as examples — while fully commented out, they are inactive and the embedded defaults are used instead. Uncomment and edit to customize
- Per-file fallback: for each agent, ralphex checks local `.ralphex/agents/` → global `~/.config/ralphex/agents/` → embedded default. The 5 embedded agents are always the baseline — deleting an agent file from disk does not disable it, the embedded version is used as fallback
- To disable a specific agent, remove its `{{agent:name}}` reference from the prompt files (`review_first.txt`, `review_second.txt`), not the agent file itself
- Add new `.txt` files to create custom agents (reference them in prompts with `{{agent:name}}`)
- Run `ralphex --init` to create local `.ralphex/` project config with commented-out defaults
- Run `ralphex --reset` to interactively restore defaults, or delete all files manually
- Run `ralphex --dump-defaults <dir>` to extract raw defaults for comparison
- Use `ralphex --dump-defaults=<dir>` to extract defaults for comparison with customized files
- Alternatively, reference agents already installed in your Claude Code directly in prompt files (see example below)

**Prompt files** (`~/.config/ralphex/prompts/`):
- `task.txt` - task execution prompt
- `review_first.txt` - comprehensive review (default: 5 language-agnostic agents - quality, implementation, testing, simplification, documentation; customizable)
- `codex.txt` - codex evaluation prompt (Claude evaluates codex output)
- `codex_review.txt` - codex review prompt (sent to codex external review tool)
- `custom_review.txt` - custom external review prompt (sent to custom review script)
- `custom_eval.txt` - custom evaluation prompt (Claude evaluates custom tool output)
- `review_second.txt` - final review, critical/major issues only (default: 2 agents - quality, implementation; customizable)
- `make_plan.txt` - interactive plan creation prompt
- `make_design.txt` - interactive design creation prompt (holds the epic template and the story rules)
- `plan_review.txt` - plan review prompt (sent to the plan reviewer; findings as `CRITICAL|MAJOR|MINOR: <section> - <text>`)
- `design_review.txt` - design review prompt (sent to the design reviewer; the same finding format; `{{PLAN_FILE}}` is the epic)
- `finalize.txt` - optional finalize step prompt (disabled by default)

**Comment lines and markdown headers:**
A leading block of 2+ contiguous comment lines (starting with `#`) at the top of a file is treated as a meta-comment and stripped when loading. A single `# Title` at the top is preserved (treated as a markdown header). Comment lines appearing later in the file body are always preserved:

```txt
# This single title line is preserved as a markdown header
check for SQL injection
# this mid-body comment is also preserved
check for XSS
```

Files containing *only* comment lines (every line starts with `#`) are treated as unmodified templates and fall back to embedded defaults. This is how commented-out default files work — once you add any non-comment content, the file is used as-is.

Note: Inline comments are not supported (`text # comment` keeps the entire line).

**Examples:**
- Add a security-focused agent for fintech projects
- Remove `{{agent:simplification}}` from prompt files if over-engineering isn't a concern
- Create language-specific agents (Python linting, TypeScript types)
- Modify prompts to change how many agents run per phase

**Using Claude Code agents directly:**

Instead of creating agent files, you can reference agents installed in your Claude Code directly in prompt files:

```txt
# in review_first.txt - just list agent names with their prompts
Agents to launch:
1. qa-expert - "Review for bugs and security issues"
2. go-test-expert - "Review test coverage and quality"
3. go-smells-expert - "Review for code smells"
```

## Requirements

- `claude` - Claude Code CLI
- `fzf` - for plan selection (optional)
- `codex` - for external review (optional)
- `gemini` - alternative provider for Claude phases (optional, via `scripts/gemini-as-claude/`)
- `agy` - Antigravity CLI, alternative provider for Claude phases (optional, via `scripts/agy-as-claude/`)
- `pi` - alternative provider for Claude phases (optional, via `scripts/pi-as-claude/`)

## Platform Support

Linux, macOS, and Windows are supported. Releases include `amd64` and `arm64` binaries for all three platforms.

On Windows, the Ctrl+\ break (SIGQUIT) is unavailable. File-lock-based active session detection and descendant process cleanup are supported.

## Configuration

ralphex uses a configuration directory at `~/.config/ralphex/` (override with `--config-dir` or `RALPHEX_CONFIG_DIR`) with the following structure:

```
~/.config/ralphex/
├── config              # main configuration file (INI format)
├── prompts/            # custom prompt templates
│   ├── task.txt
│   ├── review_first.txt
│   ├── review_second.txt
│   ├── codex.txt
│   ├── codex_review.txt
│   ├── custom_review.txt
│   ├── custom_eval.txt
│   ├── make_plan.txt
│   ├── make_design.txt
│   ├── plan_review.txt
│   ├── design_review.txt
│   └── finalize.txt
└── agents/             # custom review agents (*.txt files)
```

On first run, ralphex creates this directory with default configuration.

**Commented templates:**
- Config files are installed with all content commented out (`# ` prefix)
- Uncomment only the settings you want to customize
- Files that remain all-commented receive automatic updates with new defaults
- Once you uncomment any setting, the file is preserved and won't be overwritten

### Local Project Config

Projects can override global settings with a `.ralphex/` directory in the project root. Run `ralphex --init` to create it with commented-out defaults:

```
project/
├── .ralphex/           # optional, project-local config
│   ├── config          # overrides specific settings
│   ├── prompts/        # custom prompts for this project
│   └── agents/         # custom agents for this project
```

**Priority:** CLI flags > local `.ralphex/` > global `~/.config/ralphex/` > embedded defaults

Use `--config-dir` or `RALPHEX_CONFIG_DIR` to override the global config location. This is useful for maintaining separate agent/prompt sets for different workflows.

Provider-related CLI flags (`--claude-command`, `--claude-args`, `--external-review-tool`, and `--custom-review-script`) follow the same priority and override config only for the current invocation. This is useful for switching wrappers or review tools without maintaining separate config directories.

**Merge behavior:**
- **Config file**: per-field override (local values override global, missing fields fall back)
- **Prompts**: per-file fallback (local → global → embedded for each prompt file)
- **Agents**: per-file fallback (local → global → embedded for each agent file, same as prompts)

### Configuration options

| Option | Description | Default |
|--------|-------------|---------|
| `claude_command` | Claude CLI command | `claude` |
| `claude_args` | Claude CLI arguments | `--dangerously-skip-permissions --output-format stream-json --verbose` |
| `executor` | Executor for plan and design creation, design review, task, review, and finalize phases. `""` (default) uses Claude Code; `codex` routes the full pipeline through the codex CLI and skips the external review phase. CLI flag `--codex` takes precedence | empty |
| `pass_claude_md` | When `executor = codex`, pass project `CLAUDE.md` to codex as `AGENTS.md` via `-c project_doc_fallback_filenames=["CLAUDE.md"]`. CLI flag `--pass-claude-md` takes precedence | `false` |
| `plan_model` | Model for plan creation as `model[:effort]` (e.g., `opus`, `opus:high`, `:medium`). Falls back to `task_model` if empty. Same syntax and wrapper behavior as `task_model`. Under `--codex`, selects the codex plan-creation model/effort instead (see *Model selection under `--codex`*) | empty |
| `design_model` | Model for design creation and design review as `model[:effort]`. Falls back to `plan_model`, then `task_model`, if empty. Same syntax and wrapper behavior as `task_model`. Under `--codex`, selects the codex design model/effort. CLI flag `--design-model` takes precedence | empty |
| `task_model` | Model for task execution as `model[:effort]` (e.g., `opus`, `opus:high`, `:medium`). Effort: `low`, `medium`, `high`, `xhigh`, `max`. Appended as `--model <m>` and/or `--effort <e>` to `claude_command`; custom wrappers may ignore or implement the flags. Under `--codex`, selects the codex task-phase model/effort instead (see *Model selection under `--codex`*) | empty |
| `review_model` | Model for review phases as `model[:effort]`. Falls back to `task_model` if empty. Same syntax and wrapper behavior as `task_model`. Under `--codex`, selects the codex review-phase model/effort | empty |
| `codex_enabled` | Enable codex review phase | `true` |
| `codex_command` | Codex CLI command; a wrapper must forward `exec <options> resume <id> -` to codex, because the codex executor (`--codex` or `executor = codex`) and the external codex review resume retried and restarted sessions (see Transient retry), and `--plan` and `--design` resume after each user reply | `codex` |
| `codex_model` | Codex model ID. Set to an empty value (`codex_model =`) in user config to inherit from `~/.codex/config.toml` instead | `gpt-5.6-sol` |
| `codex_reasoning_effort` | Reasoning effort level. Set to an empty value (`codex_reasoning_effort =`) in user config to inherit from `~/.codex/config.toml` instead | `high` |
| `codex_timeout_ms` | Deprecated, has no effect. ralphex no longer passes it to codex, because codex has no top-level `stream_idle_timeout_ms` key and codex 0.175.0 rejects it. Use `idle_timeout` and `session_timeout` | - |
| `codex_sandbox` | Sandbox mode. External codex review defaults to `read-only`; first-class `executor = codex` uses `danger-full-access` (task/review/finalize need to write git metadata and commit) unless explicitly overridden | `read-only` (claude mode) / `danger-full-access` (codex mode) |
| `external_review_tool` | External review tool (`codex`, `custom`, `none`) | `codex` |
| `custom_review_script` | Path to custom review script (when `external_review_tool = custom`) | - |
| `max_external_iterations` | Override external review iteration limit (0 = auto, derived from `max_iterations`) | `0` |
| `review_patience` | Terminate external review after N consecutive unchanged rounds (0 = disabled) | `0` |
| `iteration_delay_ms` | Delay between iterations | `2000` |
| `task_retry_count` | Task retry attempts | `1` |
| `finalize_enabled` | Enable finalize step after reviews | `false` |
| `move_plan_on_completion` | Move completed plan file into `docs/plans/completed/` on success (disable for external plan-lifecycle workflows) | `true` |
| `use_worktree` | Run each plan in an isolated git worktree (full and tasks-only modes only) | `false` |
| `preserve_anthropic_api_key` | Pass `ANTHROPIC_API_KEY` through to the claude child process (for users authenticating Claude Code via API key rather than OAuth/keychain). Default `false` strips the key so a host-set value cannot silently override OAuth credentials | `false` |
| `plans_dir` | Plans directory | `docs/plans` |
| `default_branch` | Override auto-detected default branch for review diffs | auto-detect |
| `vcs_command` | VCS command for the git backend (set to a translation script for hg repos) | `git` |
| `commit_trailer` | Trailer line appended to all ralphex-orchestrated git commits | disabled |
| `color_task` | Task execution phase color (hex) | `#00ff00` |
| `color_review` | Review phase color (hex) | `#00ffff` |
| `color_codex` | Codex review color (hex) | `#ff00ff` |
| `color_claude_eval` | Claude evaluation color (hex) | `#64c8ff` |
| `color_warn` | Warning messages color (hex) | `#ffff00` |
| `color_error` | Error messages color (hex) | `#ff0000` |
| `color_signal` | Completion/failure signals color (hex) | `#ff6464` |
| `color_timestamp` | Timestamp prefix color (hex) | `#8a8a8a` |
| `color_info` | Informational messages color (hex) | `#b4b4b4` |
| `claude_error_patterns` | Error patterns to detect in Claude diagnostics or failed-run output (comma-separated) | `You've hit your limit,You've hit your session limit,You've hit your weekly limit,API Error: 400,API Error: 401,API Error: 403,API Error: 404,API Error: 413,API Error: 429,API Error: 500,cannot be launched inside another Claude Code session,Not logged in,Your usage allocation has been disabled by your admin,You've hit your org's monthly usage limit,You've hit your individual spend limit` |
| `codex_error_patterns` | Patterns to detect in codex output (comma-separated) | `Rate limit exceeded,rate limit reached,429 Too Many Requests,quota exceeded,insufficient_quota,You've hit your usage limit,Selected model is at capacity` |
| `claude_limit_patterns` | Limit patterns in Claude diagnostics or failed-run output that trigger wait+retry (comma-separated) | `You've hit your limit,You've hit your session limit,You've hit your weekly limit,API Error: 429,Your usage allocation has been disabled by your admin,You've hit your org's monthly usage limit,You've hit your individual spend limit` |
| `codex_limit_patterns` | Limit patterns for codex triggering wait+retry (comma-separated) | `Rate limit exceeded,rate limit reached,429 Too Many Requests,quota exceeded,insufficient_quota,You've hit your usage limit,Selected model is at capacity` |
| `claude_retry_patterns` | Transient Claude/fya diagnostic or failed-run markers retried like executor timeouts (comma-separated) | `FYA_TRANSIENT_TIMEOUT,API Error: 529,API Error: 502,API Error: 503,API Error: 504` |
| `wait_on_limit` | Wait duration before retrying on rate limit (e.g., `1h`, `30m`) | disabled |
| `session_timeout` | Per-session timeout for task/review executor (e.g., `30m`, `1h`). Applies to Claude calls in default executor mode and every executor call under `executor = codex`; external codex/custom review in Claude mode is not affected. A timed-out session is resumed once in the task phase, the review loop and plan or design creation, then dropped (see Transient retry) | disabled |
| `idle_timeout` | Kill executor session when no output for specified duration (e.g., `5m`). Resets on each output line. Applies to the claude executor in default mode and to every executor call under `--codex`; external codex review in default-claude mode is NOT affected (preserves master behavior). Custom review is also not affected | disabled |

Colors use 24-bit RGB (true color), supported natively by all modern terminals (iTerm2, Kitty, Terminal.app, Windows Terminal, GNOME Terminal, Alacritty, Zed, VS Code, etc). Older terminals will degrade gracefully. Use `--no-color` to disable colors entirely.

Patterns use case-insensitive substring matching, and multiple patterns are separated by commas with whitespace trimmed from each pattern. For Claude, successful assistant messages and successful result summaries are not pattern input: ralphex checks a bounded window of structured CLI diagnostics and non-JSON CLI lines. If the process exits non-zero or the stream fails (an idle timeout cancels the stream, so it counts), it also checks bounded recent surfaced output, which is what keeps limit detection working for wrapper scripts that report failures as ordinary text. A clean assistant response can therefore discuss or quote a configured phrase without being treated as a fresh CLI failure. Codex and custom executors keep their existing failed-exit checks. When an error pattern is detected, ralphex exits gracefully with an informative message suggesting how to check usage/status.

**Transient retry:** Claude retry patterns (`claude_retry_patterns`) are checked before limit and error patterns. They cover wrapper-level stalls such as fya's `FYA_TRANSIENT_TIMEOUT` and transient server-side HTTP errors (`API Error: 529` Overloaded and the `502`/`503`/`504` gateway errors); matches are retried through the existing timeout-style phase path and do not use `wait_on_limit`, so they recover automatically without `--wait`. The task and review retry loops wait a short fixed backoff (5s) before re-running the failed iteration. `API Error: 500` is intentionally excluded — it can be a deterministic server failure and is caught by the enumerated `API Error: 500` error pattern instead. Retries in the same process resume the session of the step instead of repeating its research: a rate-limit wait retry, a transient retry and a session timeout (resumed once, then a new session). This covers the task, review, plan and design creation, external review (the codex review and the evaluation of its findings) and finalize steps; the evaluation and finalize start a new session after a timeout. It works for the real `claude` CLI, for `agrouter` running `exec claude`, and for the codex executor (`--codex` or `executor = codex`) with every `codex_command` (a wrapper must forward `exec <options> resume <id> -` to codex; ralphex does not check this, and a wrapper that drops these arguments starts a new session that gets only the short resume prompt); other `claude_command` wrappers, including every `*-as-claude` wrapper, start fresh with the full prompt. While a step runs, ralphex saves its session id in a `session-<stem>.json` record beside the progress file; the progress log never holds the id. A restarted ralphex resumes the interrupted step when the record matches the phase and step, the executor and command, the plan, the branch, the review base and HEAD. Any difference starts a new session and logs the reason without a session id. Every task starts its own session; only the same interrupted task resumes, and ticking a checkbox does not change the plan for this check. Finalize resumes only while HEAD is unchanged. The custom review script has no session.

**Rate limit retry:** Limit patterns (`claude_limit_patterns`, `codex_limit_patterns`) work similarly but support optional wait+retry behavior. When `--wait` is set (or `wait_on_limit` in config), a limit pattern match triggers a wait followed by automatic retry instead of exiting. Without `--wait`, limit patterns fall through to error pattern behavior. Limit patterns are checked before error patterns — if the same string matches both, the limit pattern takes priority when wait is enabled. After a `--wait`, the interrupted step (task, review, plan or design creation, external review evaluation or finalize) resumes its session when the executor supports it and HEAD did not move during the wait; otherwise a new session starts with the full prompt (see Transient retry).

**Note for upgrades:** the codex defaults are tightened so review findings that *talk about* rate limiting in a codebase do not trip a false positive. Earlier defaults (`Rate limit,quota exceeded` or `Rate limit,quota exceeded,You've hit your usage limit`) substring-matched any text containing "rate limit", which fired on findings text when codex exited non-zero for an unrelated reason. Users who customized `codex_limit_patterns` or `codex_error_patterns` keep their values on update; comment the line out to inherit the new embedded default. The phrase `You've hit your usage limit` is retained because codex emits it on stderr when the ChatGPT plan quota is exhausted, and it never appears in findings text.

### Custom prompts

Place custom prompt files in `~/.config/ralphex/prompts/` to override the built-in prompts. Missing files fall back to embedded defaults. See [Review Agents](#review-agents) section for agent customization.

### Custom External Review

Use your own AI tool for external code review instead of codex. This allows integration with OpenRouter, local LLMs, or any custom pipeline.

**Configuration:**

```ini
# in ~/.config/ralphex/config
external_review_tool = custom
custom_review_script = ~/.config/ralphex/scripts/my-review.sh
```

For a one-off run without editing config, use `--external-review-tool=custom --custom-review-script=/path/to/script.sh`.

**Script interface:**

Your script receives a single argument: path to a prompt file containing review instructions. The script outputs findings to stdout - ralphex passes them to Claude for evaluation and fixing.

The script inherits ralphex's environment, including `ANTHROPIC_API_KEY`, minus Claude Code's per-session markers (`CLAUDECODE`, `CLAUDE_CODE_SESSION_ID`, `CLAUDE_EFFORT` and the rest), so a script that calls `claude` runs it as a standalone session even when ralphex itself was started from inside Claude Code.

```bash
#!/bin/bash
# example: ~/.config/ralphex/scripts/my-review.sh
prompt_file="$1"

# read the prompt (contains diff instructions, goal, review focus)
prompt=$(cat "$prompt_file")

# call your AI tool (OpenRouter, local LLM, etc.)
# example with curl to OpenRouter:
curl -s https://openrouter.ai/api/v1/chat/completions \
  -H "Authorization: Bearer $OPENROUTER_API_KEY" \
  -H "Content-Type: application/json" \
  -d "{
    \"model\": \"anthropic/claude-3.5-sonnet\",
    \"messages\": [{\"role\": \"user\", \"content\": $(echo "$prompt" | jq -Rs .)}]
  }" | jq -r '.choices[0].message.content'
```

**Expected output format:**

- Write findings to stdout as a structured list
- Use format: `file:line - description of issue`
- Output `NO ISSUES FOUND` when there are no problems

**Iteration behavior:**

The external review loop runs up to `max(3, max_iterations/5)` iterations by default. Override with `max_external_iterations` config option or `--max-external-iterations` CLI flag (0 = auto).

The prompt's `{{DIFF_INSTRUCTION}}` variable adapts per iteration:
- **First iteration**: `git diff main...HEAD` (all changes in feature branch)
- **Subsequent iterations**: `git diff` (only uncommitted changes from previous fixes)

This lets the review tool focus on remaining issues after fixes.

### Notifications

ralphex can send notifications when execution completes or fails. Notifications are optional, disabled by default, and best-effort - failures are logged but never affect the exit code.

```ini
# in ~/.config/ralphex/config or .ralphex/config
notify_channels = telegram, webhook
notify_telegram_token = 123456:ABC-DEF
notify_telegram_chat = -1001234567890
notify_webhook_urls = https://hooks.example.com/notify
```

Supported channels: `telegram`, `email`, `slack`, `webhook`, `custom` (script). Misconfigured channels are detected at startup.

See [notifications documentation](https://github.com/svtlv/ralphex/blob/windows/docs/notifications.md) for setup guides, message format examples, and custom script integration.

**Prompt customization:**

Customize `~/.config/ralphex/prompts/custom_review.txt` to modify the prompt sent to your script. Available variables:
- `{{DIFF_INSTRUCTION}}` - git diff command appropriate for current iteration
- `{{GOAL}}` - human-readable description of what's being implemented
- `{{PLAN_FILE}}` - path to the plan file
- `{{PROGRESS_FILE}}` - path to progress log with previous review iterations
- `{{DEFAULT_BRANCH}}` - detected default branch (main, master, etc.)
- `{{PREVIOUS_REVIEW_CONTEXT}}` - previous review context (empty on first iteration, populated on subsequent)

Customize `~/.config/ralphex/prompts/custom_eval.txt` to modify how Claude evaluates your tool's output.

**Docker considerations:**

When running ralphex in Docker, your script must be accessible inside the container:
- Mount your scripts directory: `-v ~/.config/ralphex/scripts:/home/app/.config/ralphex/scripts:ro`
- Ensure script dependencies are available (curl, jq, etc. are included in base image)
- Environment variables (API keys) must be passed to container: `-e OPENROUTER_API_KEY`

### Using Alternative Providers for Claude Phases

The `claude_command` and `claude_args` config options let you replace Claude Code with any CLI that produces compatible `stream-json` output. This means codex, GitHub Copilot CLI, Gemini CLI, local LLMs, or any other tool can drive task execution and review phases — you just need a wrapper script that translates the tool's output format. Use `--claude-command` and `--claude-args` to choose a wrapper for a single run without changing config.

To keep Claude Code and only route its requests through an Anthropic-compatible gateway, no wrapper is needed: set `ANTHROPIC_BASE_URL` and `ANTHROPIC_AUTH_TOKEN` (with the Docker wrapper, pass them with `-E`). See [Anthropic-compatible gateways](https://github.com/umputun/ralphex/blob/master/docs/custom-providers.md#anthropic-compatible-gateways-no-wrapper-needed) for model IDs and other details.

Working examples are included:

- [`scripts/codex-as-claude/codex-as-claude.sh`](https://github.com/svtlv/ralphex/blob/windows/scripts/codex-as-claude/codex-as-claude.sh) wraps codex to produce Claude-compatible events
- [`scripts/copilot-as-claude/copilot-as-claude.sh`](https://github.com/svtlv/ralphex/blob/windows/scripts/copilot-as-claude/copilot-as-claude.sh) wraps GitHub Copilot CLI and translates its native JSONL stream into Claude-compatible events
- [`scripts/gemini-as-claude/gemini-as-claude.sh`](https://github.com/svtlv/ralphex/blob/windows/scripts/gemini-as-claude/gemini-as-claude.sh) wraps Gemini CLI for the implementation slot
- [`scripts/agy-as-claude/agy-as-claude.sh`](https://github.com/svtlv/ralphex/blob/windows/scripts/agy-as-claude/agy-as-claude.sh) wraps the Antigravity (`agy`) CLI — Google's successor to Gemini CLI — for the implementation slot
- [`scripts/opencode/opencode-as-claude.sh`](https://github.com/svtlv/ralphex/blob/windows/scripts/opencode/opencode-as-claude.sh) wraps OpenCode CLI for the implementation slot, and `scripts/opencode/opencode-review.sh` is shipped alongside as a turn-key custom review script
- [`scripts/pi-as-claude/pi-as-claude.sh`](https://github.com/svtlv/ralphex/blob/windows/scripts/pi-as-claude/pi-as-claude.sh) wraps the pi CLI, translating its `--mode json` JSONL events into Claude-compatible events

To use the included Copilot wrapper:

```ini
# in ~/.config/ralphex/config or .ralphex/config
claude_command = /path/to/scripts/copilot-as-claude/copilot-as-claude.sh
```

Authenticate with `copilot login` or set one of `COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, or `GITHUB_TOKEN`. Set `COPILOT_MODEL` to choose the model.
The wrapper runs Copilot in native autopilot mode with `--autopilot --no-ask-user --allow-all` so task and review phases can continue across multiple model turns without manual intervention.
For ralphex plan creation, it switches to `--autopilot --allow-all` so clarification can surface through `<<<RALPHEX:QUESTION>>>` signals instead of being suppressed by the unattended question path.
The wrapper does not detect a design prompt, so do not use it for `--design`.

To use the included codex wrapper:

```ini
# in ~/.config/ralphex/config or .ralphex/config
claude_command = /path/to/scripts/codex-as-claude/codex-as-claude.sh
```

Or choose it for one invocation:

```bash
ralphex --claude-command=/path/to/scripts/codex-as-claude/codex-as-claude.sh docs/plans/feature.md
```

Wrapper scripts should ignore unknown flags gracefully — the included script does this via its `*) shift ;;` catch-all. If a wrapper cannot tolerate the default Claude flags (`--dangerously-skip-permissions`, `--output-format stream-json`, `--verbose`), use `--claude-args=` to explicitly clear configured/default args for that single run.

The included Codex, Copilot, and pi wrappers require `jq` on `PATH` for JSON translation.

Provider-specific environment variables:
- `COPILOT_MODEL`, `COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, `GITHUB_TOKEN` - Copilot model selection and headless authentication
- `CODEX_MODEL` - codex model to use (default: codex default)
- `CODEX_SANDBOX` - sandbox mode (default: `danger-full-access`)
- `CODEX_VERBOSE` - set to `1` to include command execution output in the stream (default: `0`, only agent messages are shown)
- `PI_PROVIDER`, `PI_MODEL`, `PI_THINKING` - pi provider, model, and thinking-level selection (used when ralphex does not append `--model`/`--effort`)
- `PI_VERBOSE` - set to `1` to include tool execution events in the stream (default: `0`, only assistant text is shown)
- `PI_EXTRA_ARGS` - extra flags appended verbatim to the pi invocation (word-split on whitespace); e.g. `--nolo-mode full` to auto-approve tools in non-interactive runs

See [custom providers documentation](https://github.com/svtlv/ralphex/blob/windows/docs/custom-providers.md) for a detailed guide on writing wrappers for other providers.

### Swapping Implementation and Review Roles

The default pairing is Claude for implementation and Codex for external review. The same mechanisms that replace Claude with another tool can also flip the roles, putting another tool in the implementation slot and Claude (or anything else) in the review slot. Combine `claude_command` with `external_review_tool = custom` and `custom_review_script`:

```ini
# in ~/.config/ralphex/config or .ralphex/config
claude_command       = /path/to/scripts/codex-as-claude/codex-as-claude.sh
external_review_tool = custom
custom_review_script = /path/to/scripts/opencode/opencode-review.sh
```

The `claude_command` slot is documented above. The `custom_review_script` slot, including the script interface and expected output format, is documented in [Custom External Review](#custom-external-review).

The repository ships a working custom review script at [`scripts/opencode/opencode-review.sh`](https://github.com/svtlv/ralphex/blob/windows/scripts/opencode/opencode-review.sh) that uses OpenCode CLI to produce review findings. Use it directly, or read it as a template when writing your own (for example, a `claude-as-review.sh` that calls Claude in the review slot).

The wrappers under `scripts/codex-as-claude/`, `scripts/copilot-as-claude/`, `scripts/gemini-as-claude/`, `scripts/agy-as-claude/`, `scripts/opencode/`, and `scripts/pi-as-claude/` ship in the source tree but are not bundled with the binary. Vendor the one you need into your project (`.ralphex/scripts/`) or reference it from a checkout.

**Log labels reflect the slot, not the underlying tool.** Phase output keeps the internal slot names (`claude execution`, `codex execution`) regardless of what `claude_command` and the external review tool resolve to at runtime. With a wrapper in place, "claude execution" means whatever `claude_command` points at.

**Per-project config on feature branches.** If tool-swap configuration lives inside the project (`.ralphex/config`, scripts under `.ralphex/scripts/`), commit those files on the default branch before creating a feature branch. Otherwise the reviewer sees its own infrastructure as new in the feature branch, which can trigger `RALPHEX:TASK_FAILED` when project rules forbid modifying `.ralphex/`. Keeping the configuration in `~/.config/ralphex/` instead avoids that case entirely.

### Configurable VCS Backend

ralphex can work with Mercurial repositories through the `vcs_command` config option and custom prompt files.

```ini
# in ~/.config/ralphex/config or .ralphex/config
vcs_command = ~/.config/ralphex/scripts/hg2git.sh
```

A reference translation script is included at [`scripts/hg2git/hg2git.sh`](https://github.com/svtlv/ralphex/blob/windows/scripts/hg2git/hg2git.sh). It maps the ~15 git subcommands ralphex uses internally to Mercurial equivalents, with phase-based commit logic (amend on draft, commit on public). Requires bash 4.0+ (for associative arrays used in diff stats parsing).

You will also need to customise prompt files to replace git commands that Claude executes as bash commands during reviews. See [Mercurial support documentation](https://github.com/svtlv/ralphex/blob/windows/docs/hg-support.md) for full setup instructions, prompt replacement examples, `.hgignore` setup, and known limitations.

<details markdown>
<summary><b>FAQ</b></summary>

**I installed ralphex, what do I do next?**

Create a plan file in `docs/plans/` (see [Quick Start](#quick-start) for format), then run `ralphex docs/plans/your-plan.md`. ralphex will create a branch, execute tasks, and run reviews automatically.

**Why are there two review phases?**

First review is comprehensive (5 agents by default), second is a final check focusing on critical/major issues only (2 agents). See [How It Works](#how-it-works).

**How do I use my own Claude Code agents?**

Reference them directly in prompt files by name, e.g., `qa-expert - "Review for bugs"`. See [Customization](#customization).

**What if codex isn't installed?**

Codex is optional. If not installed, the codex review phase is skipped automatically.

**Can I run just reviews without task execution?**

Yes, use `--review` flag to run the full review pipeline (Phase 2 → Phase 3 → Phase 4) on changes already on the current branch. This works for changes made by any tool — Claude Code's built-in mode, manual edits, other agents, etc. Switch to the feature branch, commit your changes, and run `ralphex --review`. See [Review-Only Mode](#review-only-mode) for details.

**Can I run ralphex in a non-git directory?**

Not directly, but ralphex supports Mercurial repos through the `vcs_command` config option and a translation script. See [Configurable VCS Backend](#configurable-vcs-backend) for setup.

**What if my repository has no commits?**

ralphex prompts to create an initial commit when the repository is empty. This is required because ralphex needs branches for feature isolation. Answer "y" to let ralphex stage all files and create an initial commit, or create one manually first with `git add . && git commit -m "initial commit"`.

**Should I run ralphex on master or a feature branch?**

For full mode, start on master - ralphex creates a branch automatically from the plan filename. For `--review` mode, switch to your feature branch first - reviews compare against master using `git diff master...HEAD`.

**How do I restore default agents after customizing?**

Run `ralphex --reset` to interactively reset global config. Select which components to reset (config, prompts, agents). Alternatively, delete all `.txt` files from `~/.config/ralphex/agents/` manually. To smart-merge updated defaults into customized files (preserving your changes), use `ralphex --dump-defaults=<dir>` to extract defaults for manual comparison.

**How do I disable a default agent?**

Deleting an agent file from `~/.config/ralphex/agents/` does not disable it — the embedded default is used as fallback. To disable a specific agent, edit the prompt files (`review_first.txt`, `review_second.txt`) and remove the `{{agent:name}}` reference for that agent.

**How does local .ralphex/ config interact with global config?**

Priority: CLI flags > local `.ralphex/config` > global `~/.config/ralphex/config` > embedded defaults. Each local setting overrides the corresponding global one—no need to duplicate the entire file. For agents: per-file fallback (local → global → embedded), same as prompts. Override one agent without copying all others.

**What happens to uncommitted changes if ralphex fails?**

Ralphex commits after each completed task. If execution fails, completed tasks are already committed to the feature branch. Uncommitted changes from the failed task remain in the working directory for manual inspection.

**What if ralphex is interrupted mid-execution?**

Completed tasks are already committed to the feature branch. To resume, re-run `ralphex docs/plans/<plan>.md`. Ralphex detects completed tasks via `[x]` checkboxes in the plan and continues from the first incomplete task. A restart of the same plan, mode, branch and executor skips the phases that the previous run finished (task, first review, review loop, external review, post-external review, finalize) and logs `skipping <phase>: finished in the previous run` for each one. A changed plan, branch, base ref, external tool or a rewritten HEAD runs the phases again. ralphex keeps the finished phases in `phases-<stem>.json` beside the progress file. The first unfinished phase resumes its interrupted session when the session record (`session-<stem>.json`) matches the plan, branch, review base and HEAD; otherwise it starts a new session, and fixes from previous iterations remain in the codebase. A plan whose tasks are all ticked starts no task session. Before reusing a completed progress log, ralphex archives it under `.ralphex/progress/history/<stem>/`; the current log plus its nine newest completed archives are retained. Failed or interrupted runs keep appending to the canonical log with a restart separator.

**Can I adjust the plan or change direction while ralphex is running?**

Yes, two approaches depending on the situation:

1. **Edit CLAUDE.md** — for behavioral changes (coding style, libraries, constraints). Each task runs in a fresh Claude Code session that reads CLAUDE.md at startup, so changes take effect on the next task or iteration automatically. No need to stop ralphex.

2. **Stop, edit plan, re-run** — for structural changes (reorder tasks, add/remove tasks, change requirements). Press Ctrl+C to stop, edit the plan file (uncheck `[x]` → `[ ]` to redo tasks, add new tasks, modify descriptions), then re-run `ralphex docs/plans/<plan>.md`. Ralphex picks up from the first incomplete task and adapts to the updated plan.

**What's the difference between progress file and plan file?**

Progress file (`.ralphex/progress/progress-*.txt`) is a real-time execution log—tail it to monitor. The plan file holds the task state (`[ ]` vs `[x]`). Small files beside the progress file hold the rest of the restart state: `session-<stem>.json` holds the id of the running session, `phases-<stem>.json` holds the finished phases and, for `--plan` and `--design`, `plan-state-<stem>.json` holds the open question, the open draft or the written plan or epic. ralphex deletes them when it archives a completed log. To resume, re-run ralphex on the plan file; it finds incomplete tasks automatically.

**Do I need to commit changes before running ralphex?**

It depends on the mode. If the plan file is the only uncommitted change, ralphex auto-commits it after creating the feature branch and continues execution.

In the default in-place branch mode, other uncommitted files (except the epic of a `--story` run) stop the run with a helpful error and options: stash temporarily (`git stash`), commit first (`git commit -am "wip"`), or use review-only mode (`ralphex --review`). The feature branch is created in that same working tree, so unrelated changes would be mixed into the plan's work.

With `--worktree`, they do not stop the run — ralphex lists them in a warning and leaves them alone. The catch is the other way round: the worktree is built from committed content, so those edits are not in it. Commit anything the plan depends on before starting. See [Worktree Isolation](#worktree-isolation).

**What's the difference between agents/ and prompts/?**

Agents define *what* to check (review instructions). Prompts define *how* the workflow runs (execution steps, signal handling).

**Can I run a custom step before or after all tasks complete?**

Yes. Customize `prompts/task.txt` to inject extra steps at any point in the task lifecycle. A common pattern is adding a "gate step" that runs after all tasks are done but before signaling completion. For example, to run a code smells check after the last task:

```txt
STEP 3 - COMPLETE (after validation passes):
- ...existing steps...
- If NO more [ ] checkboxes in the entire plan, proceed to STEP 4

STEP 4 - STYLE CHECK (only when all tasks are done):
- Use /smells skill to analyze all files changed on this branch
- Fix all reported style and code quality issues
- Run tests and linter again to verify fixes
- Commit fixes if any: fix: address code smell findings
- Output exactly: <<<RALPHEX:ALL_TASKS_DONE>>>
```

This works because ralphex only checks for the `ALL_TASKS_DONE` signal — it doesn't care how many steps precede it. The same approach works for any tool or skill: security scanning, formatting, documentation generation, etc. Place it in `~/.config/ralphex/prompts/task.txt` for global use or `.ralphex/prompts/task.txt` for a specific project.

**Can I use ralphex with Claude Pro plan?**

Yes. Pro plans hit rate limits more frequently. Use `--wait` to pause and retry automatically instead of exiting:

```bash
ralphex --wait=1h docs/plans/feature.md
```

When a rate limit is detected, ralphex waits the specified duration and retries. Execution takes longer but completes unattended. You can also set `wait_on_limit = 1h` in config to make it the default.

**Can I use Cursor CLI instead of Claude Code?**

Yes. [Cursor CLI](https://cursor.com/cli) is community-tested as a drop-in alternative. Configure in `~/.config/ralphex/config`:

```ini
claude_command = agent
claude_args = --force --output-format stream-json
```

Key differences: `agent` command (not `claude`), `--force` flag (not `--dangerously-skip-permissions`). Stream format and signals are compatible. *Note: this is community-tested, not officially supported. Compatibility depends on Cursor maintaining Claude Code compatibility.*

**Can I use codex, GitHub Copilot CLI, or another model for task execution instead of Claude?**

Yes. Use one of the included wrapper scripts that translate provider output to Claude's stream-json format:

```ini
claude_command = /path/to/scripts/copilot-as-claude/copilot-as-claude.sh
```

For Copilot, authenticate with `copilot login` or one of `COPILOT_GITHUB_TOKEN`, `GH_TOKEN`, or `GITHUB_TOKEN`, and set `COPILOT_MODEL` if you want to override the default model.
The included Copilot wrapper runs Copilot in native autopilot mode with `--autopilot --no-ask-user --allow-all` for unattended task and review execution.
For ralphex plan creation, it switches to `--autopilot --allow-all` so clarification can surface through `<<<RALPHEX:QUESTION>>>` signals instead of being suppressed by the unattended question path.
The wrapper does not detect a design prompt, so do not use it for `--design`.

Codex works the same way through its wrapper:

```ini
claude_command = /path/to/scripts/codex-as-claude/codex-as-claude.sh
```

Set `CODEX_MODEL` env var to choose the model. See [Using Alternative Providers](#using-alternative-providers-for-claude-phases) and [custom providers documentation](https://github.com/svtlv/ralphex/blob/windows/docs/custom-providers.md) for the included Copilot example and for writing wrappers for other tools.

**How do I use multiple Claude accounts?**

Set the `CLAUDE_CONFIG_DIR` environment variable to point to the alternate Claude config directory:

```bash
CLAUDE_CONFIG_DIR=~/.claude2 ralphex docs/plans/feature.md
```

This is the same env var Claude Code itself uses. With Docker, the wrapper script mounts the specified directory and derives the correct macOS Keychain service name from the path. Without Docker, the env var passes through to the child Claude Code process directly. Each Claude installation stores credentials under a unique Keychain entry based on its config directory. No additional configuration is needed — just point `CLAUDE_CONFIG_DIR` to the right directory.

**Can I run something after all phases complete (notifications, rebase commits, etc.)?**

Yes. Enable the finalize step with `finalize_enabled = true` in config. It runs once after successful review phases (best-effort—failures are logged but don't block success). The default `finalize.txt` prompt rebases onto the default branch and optionally squashes commits into logical groups. Customize `~/.config/ralphex/prompts/finalize.txt` for other actions like sending notifications, pushing to remote, or running custom scripts.

</details>

## Web Dashboard

The `--serve` flag starts a browser-based dashboard for real-time monitoring of plan execution.

```bash
ralphex --serve docs/plans/feature.md
# web dashboard: http://localhost:8080
```

### Features

- **Real-time streaming** - SSE connection for live output updates
- **Phase navigation** - filter by All/Task/Review/Codex phases
- **Collapsible sections** - organized output with expand/collapse
- **Text search** - find text with highlighting (keyboard: `/` to focus, `Escape` to clear)
- **Auto-scroll** - follows output, click to disable
- **Late-join support** - new clients receive full history

The dashboard uses a dark theme with phase-specific colors matching terminal output. All file and stdout logging continues unchanged when using `--serve`.

### Multi-Session Mode

The `--watch` flag enables monitoring multiple ralphex sessions simultaneously:

```bash
# watch specific directories for progress files
ralphex --serve --watch ~/projects/frontend --watch ~/projects/backend

# configure watch directories in config file
# watch_dirs = /home/user/projects, /var/log/ralphex
```

Multi-session features:
- **Session sidebar** - lists all discovered sessions, click to switch (keyboard: `S` to toggle)
- **Active detection** - pulsing indicator for running sessions via file locking
- **Auto-discovery** - new sessions appear automatically as they start

## For LLMs

See [llms.txt](llms.txt) for LLM-optimized documentation.

## License

MIT License - see [LICENSE](LICENSE) file.
