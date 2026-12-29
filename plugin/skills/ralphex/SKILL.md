---
name: ralphex
description: This skill should be used when the user runs "/ralphex" or "$ralphex", or asks "what is ralphex", "run a plan with ralphex", "ralphex review", "ralphex modes", "how do I use ralphex", "execute this plan autonomously with ralphex" or "review my branch with ralphex". It checks that ralphex is installed (and starts the ralphex-setup skill when it is not), offers an upgrade when a newer release exists, checks that ralphex is configured (and offers the configure path of ralphex-setup when it is not), then explains what ralphex does, its modes and how to run them.
argument-hint: "[question | mode | plan file]"
allowed-tools: Bash, Read, Grep, Glob, AskUserQuestion, Skill
---

# ralphex

ralphex runs an implementation plan task by task, each task in a fresh agent session. After the tasks it runs multi-agent code reviews. The user writes a plan, starts ralphex and walks away.

Work through the steps in order. Answer the request of the user after Step 3.

## Step 1: Install check

Find the program first. This fork installs the program as `ralphex.windows` (Homebrew cask, `go install`, Windows installer). The `scripts/install.sh` installer installs it as `ralphex`. So check both names, `ralphex.windows` first.

- Unix shell: `command -v ralphex.windows ralphex`
- Windows PowerShell: `Get-Command ralphex.windows` (then `Get-Command ralphex`)
- Windows without PowerShell: `where.exe ralphex.windows`

Keep the first name that is found as `<program>` and use it in every command you show or run. Never write a bare `ralphex` command when the program is `ralphex.windows`.

When neither name is found, do not only tell the user to run the setup skill. Start it yourself on its install path:

- Claude Code: call the Skill tool with `ralphex-setup`.
- Codex: follow the ralphex-setup skill (`$ralphex-setup`) in the same turn.

The setup skill asks the user for a yes before it runs any install command. When the setup is complete, continue with the original request of the user.

### When this skill calls ralphex-setup (skip rule)

When ralphex is installed and configured, and the user does not ask for install, upgrade or reconfigure, do NOT call ralphex-setup and ask no setup question. Go straight to the request of the user. Call ralphex-setup only in these five cases:

1. ralphex is not installed.
2. A tool that the request needs is missing: no usable agent CLI (`claude`, or `codex` when the codex executor is configured).
3. The user asks to install, upgrade, configure or reconfigure.
4. The upgrade check below finds a newer release and the user answers yes.
5. ralphex is not configured and the user answers yes to the configuration question below.

"Not configured" does not block the request. When the user answers no to the configuration question, go on with the built-in defaults.

## Step 2: Upgrade check

Run this check only when ralphex is installed.

1. Read the installed version: `<program> --version`.
2. Read the releases of https://github.com/svtlv/ralphex/releases. Examples: `curl -fsS --max-time 5 https://api.github.com/repos/svtlv/ralphex/releases`, or `gh release list --repo svtlv/ralphex` when `gh` exists. On Windows PowerShell use `Invoke-RestMethod -TimeoutSec 5`.
3. Keep only tags of the form `vX.Y.Z-windows.N`. Never use upstream tags without the `-windows.N` suffix.
4. Take the newest tag. Compare X, Y, Z and N as numbers, not as text, so `windows.10` is newer than `windows.9`.
5. When a newer release exists, show the installed and the newest version and ask one question with AskUserQuestion: upgrade now, or continue with the current version.
   - On yes: start the upgrade path of ralphex-setup (Skill tool with `ralphex-setup` in Claude Code, `$ralphex-setup` in Codex). When it is complete, continue with the original request.
   - On no: continue at once. Do not ask again in this conversation.

Limits:

- Run the check at most once in a conversation.
- It is best effort with a short timeout (5 seconds).
- With no network, or with a version that cannot be compared (a development build, or a version without the `-windows.N` suffix), say nothing and continue.
- Never upgrade without a yes.
- Do not offer the upgrade while a ralphex run is active. Check for a running process: Unix `pgrep -x ralphex.windows` and `pgrep -x ralphex`; Windows `Get-Process ralphex.windows,ralphex -ErrorAction SilentlyContinue`.

## Step 3: Configuration check

Run this check only when ralphex is installed. It reads files only. It never writes them.

ralphex counts as configured when at least one of these files has an active setting:

- `.ralphex/config` in the repository.
- The global config file: `~/.config/ralphex/config`, or `config` in the folder of `RALPHEX_CONFIG_DIR` when that variable is set.

An active setting is a line that is not empty and does not start with `#` or `;`, for example `plan_model = opus`, also inside an INI section. A section header such as `[ralphex]` alone is not a setting. A file with only comments or blank lines does not count, because ralphex installs its config as a commented template. A missing file does not count.

Check a file with a command (replace `<file>` with the path):

- Unix shell: `grep -Evq '^[[:space:]]*([#;[]|$)' <file>` (exit code 0 means an active setting exists)
- Windows PowerShell: `Select-String -Path <file> -Pattern '^\s*[^#;\s\[]' -Quiet` (True means an active setting exists)

Apply one of three rules:

1. Configured, and the user does not ask to reconfigure: do NOT call ralphex-setup. Ask no setup question. Go straight to the request.
2. Configured, and the user asks to reconfigure: call ralphex-setup on its configure path (Skill tool with `ralphex-setup` in Claude Code, `$ralphex-setup` in Codex).
3. Not configured: ask one question with AskUserQuestion: configure now, or continue with the built-in defaults.
   - On yes: call ralphex-setup on its configure path. When it is complete, continue with the original request.
   - On no: continue at once. Do not ask again in this conversation.

Ask the question at most once in a conversation.

## What ralphex does

- Task loop: executes the unchecked tasks of a plan, one fresh session per task, and commits after each task.
- Multi-agent reviews: a first review and a second review run specialist review agents (implementation, quality, documentation, simplification, testing) and fix what they find.
- External review: an optional second opinion from codex or from a custom script, evaluated and applied by the agent.
- Finalize: an optional last step that rebases onto the default branch, can squash, and runs the tests.
- Plan and design creation: an interactive loop with questions, a draft and a review that produces a plan file or an epic.
- Web dashboard: a live browser view of a run.
- Session resume: a restarted run skips finished phases and resumes the interrupted session.
- Worktrees: each plan can run in an isolated git worktree, so several plans run in parallel.

## Quick start: modes

Use `<program>` for the name that Step 1 found.

| Mode | Command | Choose it when |
|------|---------|----------------|
| Full | `<program> docs/plans/feature.md` | A plan file exists and you want tasks, reviews and a finished branch |
| Review only | `<program> --review` | Changes already exist on a branch (from any tool) and you want the review phases |
| Plan | `<program> --plan="add user authentication"` | You have an idea and no plan file yet |
| Plan review | `<program> --plan-review docs/plans/feature.md` | A plan file exists and you want findings before you run it |
| Design | `<program> --design="add data export"` | The task is large and needs an epic with several stories |
| Design review | `<program> --design-review docs/designs/epic.md` | An epic exists and you want it checked |
| Story | `<program> --story=2 docs/designs/epic.md` | You plan one story of an epic |
| Tasks only | `<program> --tasks-only docs/plans/feature.md` | You want the task loop and no reviews |
| External only | `<program> --external-only` | You want only the external review of existing changes |
| Codex | `<program> --codex docs/plans/feature.md` | You want the whole pipeline on the codex executor |
| Worktree | `<program> --worktree docs/plans/feature.md` | You want the run isolated from your checkout |

Before you start a run for the user, show the command and ask for a yes: a run edits files and creates commits.

## Using ralphex

- Plan file format: a markdown file in `docs/plans/`. Task headers are `### Task N:` or `### Iteration N:`, and the words Task and Iteration stay in English even when the plan text is in another language. Put checkboxes (`- [ ]`) only in Task sections. Add a `## Validation Commands` section with the test and lint commands.
- Progress: ralphex writes a progress log for each run in `.ralphex/progress/` (for example `progress-<plan name>.txt`). Read it with `tail -f` to follow a run.
- Watch a run in a browser: add `--serve` (default port 8080, change it with `--port`).
- Stop and restart: press Ctrl+C to stop. Run the same command again: finished phases are skipped and the interrupted session resumes. Ctrl+\ pauses the task phase on Linux and macOS.
- Every flag: run `<program> --help`.
- Configuration: global `~/.config/ralphex/`, project `.ralphex/` (create it with `<program> --init`). Precedence: CLI flags, then local, then global, then built-in defaults.

## More detail

Do not copy every option into the answer. Read the repository documentation for details: `README.md` and `llms.txt` at https://github.com/svtlv/ralphex. When the user asks to install, upgrade or configure ralphex, hand over to the ralphex-setup skill.
