---
worth: later
added: 2026-12-03
where: pkg/executor/codex.go:815
finding_key: codex-rollout-ignores-codex-home
priority: P3
---
# Codex rollout lookup ignores CODEX_HOME

## Evidence

`CodexExecutor.lookupRolloutFile` (`pkg/executor/codex.go:815`) builds the rollout path from `os.UserHomeDir()` and a fixed `.codex/sessions` folder:

```go
pattern := filepath.Join(home, ".codex", "sessions", "*", "*", "*", "rollout-*-"+sessionID+".jsonl")
```

Codex keeps its state under `$CODEX_HOME` when that variable is set (default `~/.codex`). With `CODEX_HOME` set, `findRolloutFile` finds no file, so the rollout tailer streams no assistant text or reasoning titles to the progress log. Found by the story 2 planner of flow-20261203-143539-9fab; outside the story scope.

## Acceptance criteria

- [ ] lookupRolloutFile uses $CODEX_HOME/sessions when CODEX_HOME is set, else ~/.codex/sessions
- [ ] a test with CODEX_HOME set to a temp dir finds the rollout file

## Related work

- None recorded.
