# Marketplace skill for Claude Code and Codex

## Overview
Add one plugin, named ralphex, that Claude Code and Codex users install from this repository as a marketplace. The plugin holds two skills. The skill ralphex teaches the agent what ralphex does, its modes and its configuration. The skill ralphex-setup asks the user what they want (learn, install or upgrade, configure the current repository) and guides them through that path. The change adds the marketplace manifests for both tools and a documentation page on the site. It meets every acceptance criterion of the backlog item docs/backlog/ralphex-marketplace-skill.md and deletes that item and its README line.

## Context
- Backlog item to implement and delete: docs/backlog/ralphex-marketplace-skill.md. Its line is item 10 and the heading "Feature work" in docs/backlog/README.md.
- Working manifest examples (read only): the svtlv-cc-stuff marketplace in ~/.claude/plugins/marketplaces/svtlv-cc-stuff. It has .claude-plugin/marketplace.json, .agents/plugins/marketplace.json, and per plugin .claude-plugin/plugin.json plus .codex-plugin/plugin.json with "skills": "./skills/". Skill files use YAML frontmatter with name, description, argument-hint and allowed-tools.
- This fork names the program ralphex.windows (macOS and Linux Homebrew or go install, and Windows). The skills must detect the installed name (ralphex.windows, then ralphex) and use it in every command. Install paths are in README.md "Installation" and llms.txt: Homebrew cask ralphex.windows, scripts/install.sh, scripts/install-windows.ps1, go install ...@windows, Linux DEB and RPM, and the Docker wrapper scripts/ralphex-dk.sh.
- Config facts the skill must explain: global ~/.config/ralphex/ (override RALPHEX_CONFIG_DIR or --config-dir), local .ralphex/ created by --init, INI format, precedence CLI flags > local > global > embedded, options such as default_branch, plan_model, task_model, review_model, external_review_tool, use_worktree, finalize_enabled, wait_on_limit, session_timeout, idle_timeout, notify_*. Source of truth is README.md "Configuration" and llms.txt.
- Modes for the quick start: full (plan file), --review, --external-only, --tasks-only, --codex, --plan, --plan-review, --design, --design-review, --story, --worktree.
- Site: site/mkdocs.yml has docs_dir docs-src and one nav entry. The Makefile target prep_site rebuilds site/docs-src from README.md only, so a new page needs a source file, a copy line in prep_site and a nav entry.
- AGENTS.md is a symlink to CLAUDE.md, so project notes go in CLAUDE.md. CHANGELOG.md must not be modified.
- Related patterns: Go tests with testify, table-driven, one _test.go file per source file; the CI test step is go test ./... .

## Development Approach
- **Testing approach**: Regular (write the files, then tests that check them). The skills are markdown, so the Go test checks structure and facts that can drift: manifests parse, names and versions agree, paths exist, frontmatter is valid, flags named in the skills exist in llms.txt.
- Complete each task fully before moving to the next.
- Side findings: fix a small issue inside the scope of this plan now. Record any other real issue as a file in docs/backlog/ (one file per item, same format as the other items, add a line in docs/backlog/README.md) and do not fix it in this plan.
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**
- **CRITICAL: a test uses its own new folder (t.TempDir() in Go, mktemp -d in shell) and never deletes or writes the autopilot state folder, a flow file or another worktree. Tests read repository files only and write only inside their own new folder.**

## Design Decisions
- One plugin directory plugin/ at the repository root, so the Go tree stays free of plugin files. Claude marketplace: .claude-plugin/marketplace.json at the repository root with source ./plugin. Codex marketplace: .agents/plugins/marketplace.json with source local path ./plugin.
- Plugin layout: plugin/.claude-plugin/plugin.json, plugin/.codex-plugin/plugin.json (same name, version and description, plus "skills": "./skills/"), plugin/skills/ralphex/SKILL.md, plugin/skills/ralphex-setup/SKILL.md. Plugin name ralphex, version 0.1.0 in both manifests.
- Invocation: /ralphex and /ralphex-setup in Claude Code (the namespaced form /ralphex:ralphex-setup also works when names clash), $ralphex and $ralphex-setup in Codex. The docs state this.
- Skills never run a destructive command without asking, never write to ~/.codex, and ask before editing any config file.

## Safety rules for every task (autopilot)

- Run each test or smoke test with your own folder: make it with `mktemp -d`, keep it in a variable with a new name (for example `TMP_STATE`) and use it inside one shell call.
- Never delete or write the live autopilot state folder (`~/.local/state/autopilot`), a flow file, the state mirror or the worktree of another story.
- Never run `rm` on this worktree, the state root or the mirror, or on `AUTOPILOT_STATE_DIR` or another variable that the runner set.

## Implementation Steps

### Task 1: Create the plugin manifests and marketplace files

**Files:**
- Create: `.claude-plugin/marketplace.json`
- Create: `.agents/plugins/marketplace.json`
- Create: `plugin/.claude-plugin/plugin.json`
- Create: `plugin/.codex-plugin/plugin.json`
- Create: `plugin/plugin_test.go` (package plugin_test, tests only)

- [x] write the Claude marketplace file: name ralphex, owner svtlv, one plugin ralphex with source ./plugin and a description
- [x] write the Codex marketplace file: name ralphex, interface displayName, one plugin with source local path ./plugin, policy AVAILABLE and ON_INSTALL, category Productivity
- [x] write both plugin.json files with name ralphex, version 0.1.0, description, author, homepage, repository https://github.com/svtlv/ralphex, license MIT, keywords; the Codex file adds "skills": "./skills/"
- [x] write tests: all four files parse as JSON; plugin names and versions agree across the four files; each marketplace source path resolves to a directory that holds the plugin manifest; the Claude and Codex descriptions are equal; a negative case in t.TempDir() with a mismatched version fails the same checker function
- [x] test rule: each test uses its own new folder (t.TempDir() in Go, mktemp -d in shell) and never deletes or writes the autopilot state folder, a flow file or another worktree
- [x] run project test suite - must pass before task 2

### Task 2: Write the ralphex skill (learn and use)

**Files:**
- Create: `plugin/skills/ralphex/SKILL.md`
- Modify: `plugin/plugin_test.go`

- [ ] write frontmatter: name ralphex, a description with trigger phrases ("/ralphex", "what is ralphex", "run a plan with ralphex", "ralphex review", "ralphex modes"), argument-hint, allowed-tools Bash, Read, Grep, Glob, AskUserQuestion, Skill (the Skill tool of Claude Code starts another skill; change request flow-20261217-143837-129c.c1)
- [ ] write the install check as the first step of the skill (change request flow-20261217-143837-129c.c1): detect `ralphex.windows`, then `ralphex` (Unix shell: `command -v ralphex.windows ralphex`; Windows: `Get-Command ralphex.windows` or `where.exe ralphex.windows`). When neither is found, the skill starts the ralphex-setup skill itself on its install path and does not only tell the user to run it. In Claude Code it calls the Skill tool with ralphex-setup; in Codex it follows the ralphex-setup skill (`$ralphex-setup`) in the same turn. The install command itself still needs a yes from the user, which the setup skill asks for. After the setup is complete, the skill continues with the original request of the user
- [ ] write the skip rule in the install check (change request flow-20261217-143837-129c.c2): when ralphex is installed and nothing needs configuration, the skill does NOT call ralphex-setup. It goes straight to the request of the user and asks no setup question. It calls ralphex-setup only in these cases: (1) ralphex is not installed, (2) a tool that the request needs is missing (no usable agent CLI: `claude`, or `codex` when the codex executor is configured), (3) the user asks to install, upgrade or configure. A missing `.ralphex/` folder or config file is not a need for configuration, because ralphex works with its built-in defaults: the skill does not start setup for it
- [ ] write a capability overview: task loop, multi-agent reviews, external review, finalize, plan and design creation, web dashboard, session resume, worktrees
- [ ] write a quick-start table of modes (full, review-only, plan, design, story, tasks-only, external-only, codex) with the exact command and when to choose it, using the detected program name
- [ ] write the use guidance: plan file format (Task headers stay English, checkboxes only in Task sections), where progress files live, how to stop and restart, how to watch with --serve
- [ ] state that the skill reads the repository docs (README.md, llms.txt on GitHub) for details instead of copying every option, and route install and configure requests to the ralphex-setup skill
- [ ] write tests: frontmatter parses, name equals the directory name, description is non-empty, every mode flag named in the skill appears in llms.txt, the skill names ralphex.windows detection, the skill has the install check as its first step and names ralphex-setup, its allowed-tools holds Skill, the skill states the skip rule (it does not call ralphex-setup when ralphex is installed and nothing needs configuration, names the three cases that start setup, and says a missing `.ralphex/` folder or config file is no need for setup), and no skill file contains a secret literal (no match for `API_KEY=`, `TOKEN=`, `sk-` followed by 10 or more characters, or `ghp_`)
- [ ] test rule: each test uses its own new folder (t.TempDir() in Go, mktemp -d in shell) and never deletes or writes the autopilot state folder, a flow file or another worktree
- [ ] run project test suite - must pass before task 3

### Task 3: Write the ralphex-setup skill (install, upgrade, configure)

**Files:**
- Create: `plugin/skills/ralphex-setup/SKILL.md`
- Modify: `plugin/plugin_test.go`

- [ ] write frontmatter: name ralphex-setup, trigger phrases ("/ralphex-setup", "install ralphex", "upgrade ralphex", "configure ralphex for this repo"), allowed-tools Bash, Read, Write, Edit, Glob, Grep, AskUserQuestion
- [ ] write Step 1, the first question: ask the user what they want (learn, install or upgrade, configure this repository), then follow the matching path; learn hands over to the ralphex skill; when the ralphex skill started this skill because ralphex is missing, go straight to the install path, and at the end tell the ralphex skill that the setup is complete so it continues with the original request (change request flow-20261217-143837-129c.c1)
- [ ] write the install and upgrade path: detect OS and architecture, detect an installed ralphex.windows or ralphex and its version (Unix shell: `command -v ralphex.windows ralphex`; Windows: `Get-Command ralphex.windows` in PowerShell or `where.exe ralphex.windows`). Explain in the skill that scripts/install.sh installs the binary as `ralphex`, while the Homebrew cask and `go install` install `ralphex.windows`, which is why the skill checks both names. Offer the matching method from the README (Homebrew, install.sh, install-windows.ps1, go install @windows, DEB/RPM, Docker wrapper), explain pinning with RALPHEX_VERSION, verify with --version, check requirements (claude, optional codex, fzf), ask before running any install command
- [ ] write the repository detection path: git root, current and default branch (Unix shell: `git symbolic-ref refs/remotes/origin/HEAD`; on Windows PowerShell the same git command works, so state it once for both; fall back to main or master), existing .ralphex/config and ~/.config/ralphex/config, language and test and lint commands from the repository files, docs/plans/ presence
- [ ] write the configure path: propose defaults from what it detected and ask about models (plan_model, task_model, review_model), external review tool, worktree, finalize, notifications, wait_on_limit and timeouts; create .ralphex/ with --init, uncomment only the chosen lines, show the diff before writing, never overwrite a customized file without asking, never put secrets in the repository
- [ ] write the Docker and Bedrock note: mention scripts/ralphex-dk.sh as an alternative, with a link to docs/bedrock-setup.md
- [ ] write tests: frontmatter valid, name equals directory, the skill mentions each install method of the README (each token present in README.md), each config option the skill names exists in pkg/config/defaults/config, and the skill has the learn, install, upgrade and configure sections; the skill names both `Get-Command ralphex.windows` and `where.exe`
- [ ] test rule: each test uses its own new folder (t.TempDir() in Go, mktemp -d in shell) and never deletes or writes the autopilot state folder, a flow file or another worktree
- [ ] run project test suite - must pass before task 4

### Task 4: Site documentation page and build wiring

**Files:**
- Create: `site/pages/marketplace.md`
- Modify: `site/mkdocs.yml`
- Modify: `Makefile` (target prep_site)
- Modify: `site/docs/sitemap.xml`
- Modify: `plugin/plugin_test.go`

- [ ] write the page: what the plugin gives, add the marketplace in Claude Code (/plugin marketplace add svtlv/ralphex, then /plugin install ralphex@ralphex), add it in Codex (codex plugin marketplace add svtlv/ralphex, then install from the plugin list). Confirm the exact Codex command with `codex plugin marketplace --help` when the codex binary exists, otherwise with the current Codex documentation. If neither source is available, do not state the command as fact: mark it on the page as unverified and list it in Post-Completion for the user to check. Invoke /ralphex and /ralphex-setup, update the plugin, and a short table of what each skill does, a sentence that /ralphex starts the setup skill by itself when ralphex is not installed (the install command still needs a yes) and then continues with the original request, in Claude Code through the Skill tool and in Codex through `$ralphex-setup` (change request flow-20261217-143837-129c.c1), a sentence that /ralphex does not start the setup skill and asks no setup question when ralphex is installed and nothing needs configuration, and that it starts setup only when ralphex is not installed, a tool that the request needs is missing, or the user asks to install, upgrade or configure; a missing `.ralphex/` folder or config file does not start setup, because ralphex uses its built-in defaults (change request flow-20261217-143837-129c.c2), with an ASCII flow of the setup path and a Note under it
- [ ] add a copy line in prep_site so the page lands in the root of site/docs-src (which holds only index.md, assets/ and stylesheets/), and add the nav entry in site/mkdocs.yml with the title `Marketplace skill`
- [ ] links to repository files on the page (for example docs/bedrock-setup.md) must be absolute `https://github.com/svtlv/ralphex/blob/windows/...` URLs, never repo-relative paths such as `../../docs/...`, because the built site has no such files
- [ ] add the page URL ending in `/docs/marketplace/` to site/docs/sitemap.xml
- [ ] write tests: the page file exists, the nav entry (title `Marketplace skill`) and the Makefile copy line name the same file, the commands on the page use the marketplace name from the manifest, the page describes the automatic start of ralphex-setup and the skip rule (no setup when ralphex is installed and nothing needs configuration), every Markdown link to a repository file uses the absolute `https://github.com/svtlv/ralphex/blob/windows/` prefix and no link target starts with `.` or `/docs`, the sitemap holds a URL that ends with the nav page slug `/docs/marketplace/`
- [ ] test rule: each test uses its own new folder (t.TempDir() in Go, mktemp -d in shell) and never deletes or writes the autopilot state folder, a flow file or another worktree
- [ ] run project test suite - must pass before task 5

### Task 5: Link the feature from README, llms.txt and CLAUDE.md, and remove the backlog item

**Files:**
- Modify: `README.md`
- Modify: `llms.txt`
- Modify: `CLAUDE.md` (AGENTS.md is a symlink to it)
- Delete: `docs/backlog/ralphex-marketplace-skill.md`
- Modify: `docs/backlog/README.md`
- Modify: `plugin/plugin_test.go`

- [ ] add a short README section in Installation ("Install the Claude Code or Codex skill") with the two marketplace commands and a link to the site page
- [ ] add the same facts to llms.txt (plugin layout, marketplace commands, skill names)
- [ ] add only the `plugin/` line (plugin manifests and skills) to the Project Structure block of CLAUDE.md; add no Key Patterns bullet, because the P2 backlog item 20261208-claude-md-size.md wants a shorter CLAUDE.md. Put the version-sync rule (the two plugin.json versions must stay equal, the skills use the detected program name) in a comment at the top of plugin/plugin_test.go
- [ ] delete docs/backlog/ralphex-marketplace-skill.md; remove item 10 and the empty "Feature work" heading from docs/backlog/README.md
- [ ] do not touch CHANGELOG.md
- [ ] write tests: README.md and llms.txt mention the marketplace add command from the manifests (no test for the deleted backlog file; Task 6 checks it by hand)
- [ ] test rule: each test uses its own new folder (t.TempDir() in Go, mktemp -d in shell) and never deletes or writes the autopilot state folder, a flow file or another worktree
- [ ] run project test suite - must pass before task 6

### Task 6: Verify acceptance criteria

- [ ] check each acceptance criterion of the backlog item against the files: skill definition, interactive setup flow, repository and branch and config detection, both marketplace manifests, coverage of install, upgrade, configure and quick-start modes, site documentation
- [ ] manual check: docs/backlog/ralphex-marketplace-skill.md does not exist and docs/backlog/README.md has no link to it
- [ ] run the full test suite: make test (test rule: each test uses its own new folder from t.TempDir() or mktemp -d and never deletes or writes the autopilot state folder, a flow file or another worktree)
- [ ] run the linter: make lint
- [ ] run make fmt and confirm no diff
- [ ] run go test ./plugin/... and confirm it passes; confirm go test ./... leaves no file outside t.TempDir() (check git status)
- [ ] confirm real issues found on the way were recorded as separate backlog files and not fixed
- [ ] confirm README.md, llms.txt and CLAUDE.md match the final file names and commands
- [ ] confirm the move of finished plans to docs/plans/completed/ is left to the framework

## Post-Completion
- Manual check by the user in a real Claude Code and Codex session: add the marketplace from the pushed branch, install the plugin, run /ralphex-setup. This needs a published branch and credits, so it is not a task above.
- If the Codex marketplace command could not be confirmed in Task 4, the user checks it against the current Codex documentation and corrects the page.
- Ask the user before the toy end-to-end test of ralphex; this change does not touch Go runtime code.
