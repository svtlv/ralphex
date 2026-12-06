---
worth: later
where: pkg/executor/codex.go:820
added: 2026-12-03
---
# codex rollout lookup ignores CODEX_HOME, so the tailer streams nothing when it is set

`CodexExecutor.lookupRolloutFile` (`pkg/executor/codex.go:815`) builds the rollout path from
`os.UserHomeDir()` and a fixed `.codex/sessions` folder:

```go
pattern := filepath.Join(home, ".codex", "sessions", "*", "*", "*", "rollout-*-"+sessionID+".jsonl")
```

Codex keeps its state under `$CODEX_HOME` when that variable is set (default `~/.codex`). With
`CODEX_HOME` set, `findRolloutFile` finds no file, so the rollout tailer streams no assistant text or
reasoning titles to the progress log. Found by the story 2 planner of flow-20261203-143539-9fab, outside
the story scope.

Done when `lookupRolloutFile` uses `$CODEX_HOME/sessions` if `CODEX_HOME` is set and `~/.codex/sessions`
otherwise, and a test with `CODEX_HOME` set to a temp dir finds the rollout file.
