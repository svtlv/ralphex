---
name: ralphex-setup
description: This skill should be used when the user runs "/ralphex-setup" or "$ralphex-setup", or asks to "install ralphex", "upgrade ralphex", "update ralphex", "configure ralphex for this repo", "set up ralphex" or "reconfigure ralphex". It asks what the user wants (learn, install or upgrade, configure this repository), then guides the user along that path. The ralphex skill also starts it when ralphex is missing, when a newer release exists, or when ralphex is not configured.
argument-hint: "[learn | install | upgrade | configure]"
allowed-tools: Bash, Read, Write, Edit, Glob, Grep, AskUserQuestion
---

# ralphex-setup

This skill installs, upgrades and configures ralphex. It asks before every command that changes something. It never writes to `~/.codex`. It never puts a secret in the repository.

## Step 1: First question

Find out which path the user needs.

- When the user or the argument already names a path, follow it. Ask no question.
- When the ralphex skill started this skill because ralphex is missing, go straight to the install path.
- When the ralphex skill started this skill after a yes to its upgrade check, go straight to the upgrade path.
- When the ralphex skill started this skill for the configure path (the user asks to reconfigure, or answered yes to its configuration question), go straight to the configure path.
- Otherwise ask one question with AskUserQuestion: learn, install or upgrade, or configure this repository. Then follow the matching path.

When the ralphex skill started this skill, tell it at the end that the setup is complete (the install, the upgrade or the configuration, as the case may be). The ralphex skill then continues with the original request of the user.

## Learn path

Hand over to the ralphex skill: it explains what ralphex does, its modes and how to run them. In Claude Code call the Skill tool with `ralphex`. In Codex follow `$ralphex`. Do not repeat its content here.

## Install and upgrade path

### Detect what is installed

1. Detect the operating system and the architecture (`uname -sm` on a Unix shell, `$env:PROCESSOR_ARCHITECTURE` in PowerShell).
2. Detect an installed program. This fork installs `ralphex.windows` with the Homebrew cask, `go install` and the Windows installer. The `scripts/install.sh` installer installs the binary as `ralphex`. So check both names, `ralphex.windows` first.
   - Unix shell: `command -v ralphex.windows ralphex`
   - Windows PowerShell: `Get-Command ralphex.windows` (then `Get-Command ralphex`)
   - Windows without PowerShell: `where.exe ralphex.windows`
3. Keep the first name that is found as `<program>` and read its version with `<program> --version`.

### Choose a method

Offer the method that fits the system. Show the exact command and ask for a yes before you run it. Run no install command without a yes.

| System | Method | Command |
|--------|--------|---------|
| macOS | Homebrew cask | `brew tap svtlv/ralphex https://github.com/svtlv/ralphex.git` then `brew install --cask ralphex.windows` |
| Linux and macOS | Installer script | `curl -fsSL https://raw.githubusercontent.com/svtlv/ralphex/windows/scripts/install.sh \| sh` (installs `ralphex` into `~/.local/bin`) |
| Windows | PowerShell installer | `irm https://raw.githubusercontent.com/svtlv/ralphex/windows/scripts/install-windows.ps1 \| iex` (installs `ralphex.windows.exe`) |
| Any system with Go | go install | `go install github.com/svtlv/ralphex/cmd/ralphex.windows@windows` |
| Debian, Ubuntu | DEB package | download the `.deb` from the releases, then `sudo apt install ./<package>.deb` |
| Fedora, RHEL | RPM package | download the `.rpm` from the releases, then `sudo dnf install ./<package>.rpm` |
| Any system with Docker | Docker wrapper | `scripts/ralphex-dk.sh` (see the Docker and Bedrock note) |

Notes:

- Pin a release with `RALPHEX_VERSION`, for example `curl -fsSL <install.sh url> | RALPHEX_VERSION=v1.7.0-windows.2 sh`. Use `RALPHEX_INSTALL_DIR` to change the folder.
- `go install` puts the binary in `GOBIN` or in `~/go/bin`. Tell the user to add that folder to `PATH` when `command -v` does not find the program after the install. On Windows the user adds it to the user `Path` and opens a new terminal.
- The Homebrew cask and `go install` give `ralphex.windows`. `scripts/install.sh` gives `ralphex`. After the install, check both names again.

### Verify and check requirements

1. Run `<program> --version` and show the result.
2. Check the requirements: `claude` (the Claude Code CLI, required), `codex` (optional, for external review or `--codex`) and `fzf` (optional, for plan selection). On a Unix shell use `command -v claude codex fzf`. In PowerShell use `Get-Command claude`, `Get-Command codex`, `Get-Command fzf`. Say which tools are missing and how they affect ralphex. Do not install them without a yes.

### Upgrade path

Use this path when ralphex is installed and the user asks to upgrade, or when the ralphex skill starts it after a yes on its upgrade check.

1. Read the installed version with `<program> --version`.
2. Read the releases of https://github.com/svtlv/ralphex/releases (for example `curl -fsS --max-time 5 https://api.github.com/repos/svtlv/ralphex/releases`, or `gh release list --repo svtlv/ralphex`).
3. Keep only tags of the form `vX.Y.Z-windows.N`. Never use upstream tags without the `-windows.N` suffix.
4. Compare X, Y, Z and N as numbers, not as text: `windows.10` is newer than `windows.9`.
5. When the installed version cannot be compared (a development build, or a version without the `-windows.N` suffix), say so plainly: tell the user that the version cannot be compared with the releases and show both values. Do not claim that ralphex is current or outdated.
6. When a newer release exists, use the same method that installed ralphex (a Homebrew install upgrades with `brew update` and `brew upgrade --cask ralphex.windows`; the installer script runs again; a package is downloaded again). Ask for a yes before you run the command. Do not upgrade while a ralphex run is active (Unix `pgrep -x ralphex.windows` and `pgrep -x ralphex`, Windows `Get-Process ralphex.windows,ralphex -ErrorAction SilentlyContinue`).
7. Verify with `<program> --version`.

At the end of the upgrade path, tell the ralphex skill that the upgrade is complete when it started this path, so the original request goes on.

## Repository detection

Run this before the configure path. Detect:

- The git root: `git rev-parse --show-toplevel`.
- The current branch: `git branch --show-current`.
- The default branch: `git symbolic-ref refs/remotes/origin/HEAD` (the same git command works in a Unix shell and in PowerShell). When it fails, fall back to `main`, then `master`, whichever branch exists.
- The existing configuration: the files `.ralphex/config` and `~/.config/ralphex/config` (or `config` in the folder of `RALPHEX_CONFIG_DIR`). A file counts as a configuration only when it has at least one active setting: a line that is not empty and does not start with `#` or `;`. A commented template does not count. A section header such as `[ralphex]` alone is not a setting.
- The language, the test command and the lint command, from the repository files (for example `go.mod` and `Makefile`, `package.json`, `pyproject.toml`, `Cargo.toml`).
- Whether `docs/plans/` exists.

Read files only. Write nothing in this step.

## Configure path

### Step A: show the current configuration

When a configuration exists (the repository file `.ralphex/config` or the global config file has at least one active setting):

1. Show the current active settings first: the active lines of each file, with the file path.
2. Ask one question with AskUserQuestion: keep it, or change it.
3. On keep it: change no file and end the configure path. Tell the ralphex skill that the configuration is complete when it started this path.
4. On change it: go on with Step B.

When no configuration exists, skip this question and go straight to Step B.

### Step B: choose the settings

1. Propose defaults from what repository detection found: the default branch (`default_branch`, only when the detected branch is not what ralphex finds by itself), and the test and lint commands for the plan files.
2. Ask about these settings, a few questions at a time, with a recommended answer for each:
   - Models: `plan_model`, `task_model`, `review_model` (the form is `model[:effort]`, for example `opus:high`).
   - External review: `external_review_tool` (`codex`, `custom` or `none`).
   - Isolation: `use_worktree`.
   - Finalize: `finalize_enabled`.
   - Notifications: `notify_channels`.
   - Rate limits: `wait_on_limit` (for example `1h`).
   - Timeouts: `session_timeout` and `idle_timeout`.
3. Read `pkg/config/defaults/config` of the ralphex repository, or `<program> --dump-defaults <folder>` into a new empty folder, for the exact option names and comments. Do not invent options.

### Step C: write the files

1. Run `<program> --init` to create `.ralphex/` with commented defaults. Ask for a yes first.
2. Uncomment only the chosen lines in `.ralphex/config` and set their values. Leave every other line commented.
3. Show the diff before you write. Write only after a yes.
4. Never overwrite a customized file without asking. A customized file is a file that has an active setting.
5. Never put a secret (an API key, a token, a password) in the repository. For a secret, tell the user to use an environment variable or the global config file in their own home folder, and do not write the value yourself.
6. Tell the user that global settings go in `~/.config/ralphex/config` and that this skill never touches that file without a yes.

When the ralphex skill started this path, tell it at the end that the configuration is complete.

## Docker and Bedrock

`scripts/ralphex-dk.sh` is an alternative: it runs ralphex in a Docker container with Claude Code and Codex inside. It needs Python 3.9 or newer and Docker. For AWS Bedrock as the Claude provider, see https://github.com/svtlv/ralphex/blob/windows/docs/bedrock-setup.md.
