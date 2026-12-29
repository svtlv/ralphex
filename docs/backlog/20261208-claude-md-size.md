---
worth: yes
added: 2026-12-08
where: CLAUDE.md:69
finding_key: claude-md-size
priority: P2
---
# CLAUDE.md adds about 30,000 tokens to each session in this repository

## Evidence

Found in the token analysis of 2026-12-08. `CLAUDE.md` has 108,343 bytes in 601 lines. Claude loads all of it in each session and each subagent that uses the project instructions. A ralphex session in this repository started with about 91,000 tokens. A session in the cc-stuff repository started with about 48,000 tokens.

The file also comes from upstream, where most of its commits are. A large edit in this fork can cause a conflict in each sync of `master` into `windows`.

## Acceptance criteria

- [ ] `CLAUDE.md` keeps only the rules that each task needs. The details move to files that the agent reads when it needs them
- [ ] No rule is lost: each removed part has a link from `CLAUDE.md`
- [ ] The change keeps the upstream sync simple. First decide: offer the change upstream, or keep a short file only in this fork
- [ ] The start size of a session is measured before and after

## Related work

- [Lean Claude sessions](20261208-lean-claude-sessions.md)
