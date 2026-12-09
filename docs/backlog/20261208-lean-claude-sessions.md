---
worth: yes
added: 2026-12-08
where: pkg/config/defaults/config:23
finding_key: lean-claude-sessions
priority: P2
---
# Claude sessions load plugins, skills and connectors that they do not use

## Evidence

Found in a token analysis of 601 Claude transcripts (397 main sessions and 204 subagents) of 2026-12-06 to 2026-12-08.

Each ralphex session starts with about 48,000 tokens in a small repository. About 17,000 of them (estimated from the text size) are the lists of skills, agents, deferred tools and connectors of the user's Claude setup. A task or review prompt does not need most of them. Claude reads these tokens again on each call. The estimated saving is about 3% of the total cost.

## Acceptance criteria

- [ ] A run can start Claude without the user's unused plugins, skills and connectors. The default behavior stays the same for existing users
- [ ] The instructions and the skills of the repository (`CLAUDE.md`, `.claude/`) still load
- [ ] The review agents of ralphex still work
- [ ] A test shows the arguments that ralphex gives to Claude, also through a wrapper such as agrouter
- [ ] First check whether `claude_args` alone is sufficient (for example `--strict-mcp-config` and `--settings`). If it is, the change is only documentation

## Related work

- [Shorter CLAUDE.md](20261208-claude-md-size.md)
