---
worth: later
added: 2026-12-06
where: pkg/executor/codex.go:387
finding_key: codex-session-id-in-error-tail
priority: P3
---
# Codex failure errors can carry the session id into the progress log

## Evidence

Found by the external plan review of Story 3 (flow-20261203-143539-9fab, finding 9) and checked in the code.

`CodexExecutor.finalError` (`pkg/executor/codex.go:377-389`) puts the last stderr lines (`stderrRes.lastLines`, up to 5 lines) into the returned error on a non-zero exit. The codex stderr header banner holds the `session id: <uuid>` line. When codex fails within the first few stderr lines, the banner line can still be in that tail, so the session id can reach the error text and then the progress log or its failure footer. The project rule says session ids stay out of the progress log (CLAUDE.md, "Session resume" bullets; epic `docs/designs/completed/20261203-persistent-session-resume.md`, Non-goals).

## Acceptance criteria

- [ ] The stderr tail in a codex error never contains a session id line from the banner
- [ ] A test covers a codex run that fails right after the banner

## Related work

- None recorded.
