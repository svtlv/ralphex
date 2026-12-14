---
worth: yes
where: site/
added: 2026-12-08
finding_key: ralphex-marketplace-skill
priority: P3
---
# Add a marketplace skill so users can install and use ralphex through Claude or Codex

## Evidence

Currently installing ralphex requires manual steps (build, copy binary, configure). There is no
discovery path for a user who already has Claude Code or Codex installed — they would need to
find this repo, read the README, and figure out configuration on their own.

Claude Code supports plugins/skills installed from a marketplace (`.claude/` directory with
`plugin.json` and skills). Codex has a comparable mechanism. Adding a skill to this repository
gives users a single command (`/ralphex` or `/ralphex-setup`) to:

1. Learn what ralphex can do (capabilities, modes, configuration)
2. Install or upgrade ralphex in the current environment
3. Configure ralphex for the repo they are currently working in (models, review tools,
   notifications, worktree settings, etc.)

## Acceptance criteria

- [ ] A skill definition exists in the repository (e.g. `skills/ralphex/SKILL.md`) that teaches
      the agent how to install, configure and use ralphex
- [ ] The skill handles the interactive setup flow: ask the user what they want (learn, install,
      setup/configure), then guide them through the appropriate path
- [ ] The skill knows how to detect the current repo, its default branch, and existing config
      so it can suggest sensible defaults
- [ ] A marketplace manifest is added so users can add this repo as a Claude or Codex marketplace
      and invoke `/ralphex` or `/ralphex-setup` directly
- [ ] The skill covers: first-time install, upgrade, per-repo configuration, and a quick-start
      explanation of modes (full, review-only, plan, design, story)
- [ ] Documentation in `site/` explains how to add the marketplace and use the skill

## Related work

- `site/` — docs site that would host marketplace instructions
- `pkg/config/` — config loading logic the skill needs to explain
- `scripts/ralphex-dk.sh` — Docker wrapper alternative the skill can mention