# Session record store

## Overview

This plan implements Story 1 of the epic `docs/designs/20261203-persistent-session-resume.md`.

It adds a new package, `pkg/session`. The package stores one session record beside the progress file. It writes, reads, matches and clears that record. `pkg/progress` deletes the record when it archives and truncates a completed log.

No phase writes or reads the record in this story. Story 3 adds that. A user sees no change in behavior.

```
 progress-<stem>.txt ── session.Path() ──▶ session-<stem>.json
                                                  ▲
                                                  │ Write / Read / Clear
                                                  │
 pkg/progress NewLogger ──── Clear() ──────▶ session.Store ◀── Story 3 (later)
 (completed log: archive, clear, truncate)
```

**Note:** the record path comes from the progress path. In this story only `pkg/progress` calls the store, to delete an old record.

## Open questions (settled)

| # | Question | Answer |
|---|---|---|
| 1 | Package of the store | New `pkg/session`. It imports only the standard library, `pkg/status` and `pkg/execx`. `pkg/progress` imports it directly. Story 3 adds the consumer-side interface in `pkg/processor/phase`. |
| 2 | Command identity in the record | Only the base name of the configured command. It is lowercase, without `.exe`, `.cmd` or `.bat`, and split on `/` and `\`. An empty command gives the executor name (`claude` or `codex`). Args and model stay out. `session.CommandName` applies this rule. |

## Other decisions

| Topic | Decision | Reason |
|---|---|---|
| Match result | `Record.Mismatch(State)` returns `""` for a match, otherwise a short reason without values or ids | Story 3 puts the reason in the progress log |
| Unknown HEAD | An empty HEAD on either side is a mismatch | The in-process round also treats an unknown HEAD as moved |
| Empty branch or plan hash | Empty on both sides matches | A detached HEAD has no branch name. A review without a plan has no hash |
| Fields not matched | `plan_file`, `started`, `timed_out` | The epic match table does not list them |
| Unusable file | `Read` deletes it, returns `ok=false` and an error that wraps `ErrDiscarded` | The caller treats it as no record and can log the cause |
| Unusable file, delete fails | `Read` returns `ok=false` and an error that wraps the delete error and names the cause. It does not wrap `ErrDiscarded` | `ErrDiscarded` means that the file is gone |
| Delete on archive | Delete after a successful archive and before the truncate. A delete failure removes the new archive, keeps the log and makes `NewLogger` return an error | The `Completed:` footer stays until the record is gone. A crash or a delete failure cannot leave a record that a later run resumes |
| Command base name | Add `execx.BaseName` with the same rules as `commandBaseName` in `pkg/executor`. This story does not change `pkg/executor` | Story 2 runs in parallel and changes the executor. Edits there cause merge conflicts |

## Follow-up for Story 3

Two copies of the base name rule exist after this story. Story 3 depends on stories 1 and 2. Story 3 switches `pkg/executor` to `execx.BaseName` and removes `commandBaseName` and its test.

## Context

- Files involved:
  - Create: `pkg/session/session.go`, `pkg/session/session_test.go`
  - Modify: `pkg/execx/execx.go`, `pkg/execx/execx_test.go`
  - Modify: `pkg/progress/progress.go`, `pkg/progress/progress_test.go`
  - Modify (tests only): `pkg/web/watcher_test.go`, `pkg/web/session_manager_test.go`
  - Modify: `CLAUDE.md`
- Related patterns:
  - Temp file, sync, close, rename: `archiveCompletedProgress` in `pkg/progress/progress.go`
  - Rollback of a new archive and a test seam: `rollbackProgressArchive` and `removeProgressArchive` in `pkg/progress/progress.go`
  - Progress file names: `progressFilename` and `modeSuffix` in `pkg/progress/progress.go`
  - Dashboard discovery: `isProgressFile` in `pkg/web/watcher.go`, `Discover` in `pkg/web/session_manager.go`
- Dependencies: none new.
- `.ralphex/.gitignore` already ignores `progress/`. No ignore rule changes.

## Development Approach

- **Testing approach**: Regular (code first, then tests)
- Complete each task fully before you start the next task
- Use table-driven tests with testify, one `_test.go` file for each source file
- Use `t.TempDir()` for all file operations
- Write comments in lowercase, except godoc
- Do not edit `CHANGELOG.md`, completed plans or the epic design file
- **CRITICAL: every task MUST include new/updated tests**
- **CRITICAL: all tests must pass before starting next task**

## Implementation Steps

### Task 1: Record type, path and store

**Files:**
- Create: `pkg/session/session.go`
- Create: `pkg/session/session_test.go`

- [x] add the package godoc, `const Version = 1` and the `Record` struct with these JSON fields: `version`, `phase` (`status.Phase`), `step`, `executor`, `command`, `session_id`, `started` (`time.Time`), `plan_file`, `plan_hash`, `branch`, `head`, `timed_out`
- [x] add `Path(progressPath string) string`: `progress-<stem>.txt` gives `session-<stem>.json`, `progress.txt` gives `session.json`, in the same directory
- [x] add the UUID-form check for ids (8-4-4-4-12 hex digits, either case, nothing before or after), with a regexp compiled at package level
- [x] add `Store` with `NewStore(progressPath string) *Store` and `Path() string`
- [x] add `Store.Write(rec Record) error`: reject a malformed id, set `Version`, write a temp file in the same directory with mode 0600, sync, close and rename; remove the temp file on any failure
- [x] add `Store.Read() (rec Record, ok bool, err error)`: a missing file gives `ok=false` and no error; a corrupt file, an unknown version or a malformed id deletes the file and returns an error that wraps `ErrDiscarded` with the cause (without the id); another read error keeps the file
- [x] if the delete of an invalid record fails, return `ok=false` and an error that wraps the delete error and names the cause (without the id); do not wrap `ErrDiscarded` unless the file is gone (a not-exist delete error counts as gone); use a package-level remove function as a test seam
- [x] add `Store.Clear() error`: a missing file is not an error
- [x] write tests for `Path` (plan stem, mode suffixes, `progress.txt`, a stem that contains `progress`)
- [x] write tests for write then read (all fields, mode 0600 except on Windows, overwrite, no temp file left)
- [x] write tests for `Write` failures: a malformed id keeps the old record; a missing directory; a rename failure leaves no temp file
- [x] write tests for `Read`: a missing file; corrupt JSON, an empty file, `null`, an unknown version and a malformed id (for example `--help`) give no record and delete the file; a read error does not report `ErrDiscarded`
- [x] write a test: a delete failure on an invalid record (through the remove seam) gives `ok=false`, an error that matches the delete error with `errors.Is`, no `ErrDiscarded`, and the file stays
- [x] write tests for `Clear` with and without a file
- [x] run `go test ./pkg/session/...` - must pass before task 2

### Task 2: Match function and command identity

**Files:**
- Modify: `pkg/execx/execx.go`
- Modify: `pkg/execx/execx_test.go`
- Modify: `pkg/session/session.go`
- Modify: `pkg/session/session_test.go`

- [x] add `execx.BaseName(command string) string`: split on `/` and `\`, make the last part lowercase, strip `.exe`, `.cmd` and `.bat`
- [x] add `TestBaseName` to `pkg/execx/execx_test.go` with these cases (input gives result): empty gives empty; `claude` gives `claude`; `Claude.EXE` gives `claude`; `/usr/bin/claude` gives `claude`; `C:\bin\claude.cmd` gives `claude`; `run.bat` gives `run`; `codex-as-claude.sh` gives `codex-as-claude.sh`; copy all cases of the existing `commandBaseName` test too
- [x] add `CommandName(command, executorName string) string` to `pkg/session`: `execx.BaseName(command)`, or `executorName` when the command is empty
- [x] add the `State` struct with `Phase`, `Step`, `Executor`, `Command`, `PlanHash`, `Branch`, `Head`
- [x] add `Record.Mismatch(s State) string`: check version, session id, phase, step, executor, command, plan hash, branch and HEAD in that order; return `""` for a match, otherwise the first reason (for example `plan changed`, `HEAD changed`, `HEAD unknown`)
- [x] write table-driven tests for `Mismatch` with one case for each match field, the full match, an empty plan hash and an empty branch on both sides, an empty HEAD on each side, and a change in the fields that are not matched
- [x] write tests for `CommandName` (empty command, full path, Windows path, `.cmd`, wrapper script, `agrouter`)
- [x] run `go test ./pkg/...` - must pass before task 3

### Task 3: Delete the record when a completed log is archived

**Files:**
- Modify: `pkg/progress/progress.go`
- Modify: `pkg/progress/progress_test.go`

- [x] in `archiveAndTruncateCompleted`, call `session.NewStore(f.Name()).Clear()` after a successful archive and before `truncateProgressFile`, while the progress flock is held
- [x] on a delete failure, do not truncate: remove the new archive with `rollbackProgressArchive` and return the error, so `NewLogger` fails and the `Completed:` footer stays
- [x] write a test: a `Completed:` log plus a record, then `NewLogger`, deletes the record
- [x] write tests: a `Failed:` log and a log without a footer keep the record
- [x] write a test: an archive failure keeps the record and the log
- [x] write a test: a truncate failure (through `truncateProgressFile`) finds the record already deleted and keeps the completed log, so a crash at that point cannot cause a resume
- [x] write a test: a delete failure (a non-empty directory at the record path) gives a `NewLogger` error, keeps the log with its `Completed:` footer and leaves no new archive
- [x] run `go test ./pkg/...` - must pass before task 4

### Task 4: Dashboard ignore rule tests

**Files:**
- Modify: `pkg/web/watcher_test.go`
- Modify: `pkg/web/session_manager_test.go`

- [x] add `isProgressFile` cases that expect `false` for `session-test.json`, `session.json` and a full `.ralphex/progress/session-test.json` path
- [x] add a test: a directory with a progress file and a record written by `session.Store` gives exactly one session from `Discover` and from `DiscoverRecursive`
- [x] add a test: pass `Create` and `Write` events for the record file through `Watcher.handleEvent`, with an empty session manager and a progress file in the same directory; verify that no dashboard session is added
- [x] run `go test ./pkg/...` - must pass before task 5

### Task 5: Verify acceptance criteria

- [x] confirm that tests show the store writes, reads, matches and clears a record, and rejects a malformed id
- [x] confirm that tests show the web watcher does not list a `session-*.json` file
- [x] confirm that `git diff --name-only` against the `windows` branch lists no file under `pkg/executor/`
- [x] run the full test suite with `make test`
- [x] run `make lint` and `make fmt`, and fix all issues
- [x] run `GOOS=windows GOARCH=amd64 go build ./...` and `GOOS=windows GOARCH=amd64 go vet ./pkg/session/... ./pkg/progress/... ./pkg/execx/...`
- [x] verify that `pkg/session` test coverage is 80% or more

### Task 6: Update documentation

**Files:**
- Modify: `CLAUDE.md`

- [ ] add `pkg/session/` to the Project Structure list, and mention the command base name helper in the `pkg/execx/` line
- [ ] add a short Key Patterns bullet for the session record store: file name, mode 0600, id check, match rule, delete on archive, and that no phase uses it yet
- [ ] state in that bullet that `pkg/executor` keeps its own `commandBaseName` copy until Story 3 switches to `execx.BaseName`
- [ ] leave `README.md`, `llms.txt` and the "Review-round session resume" pattern unchanged (Story 6 owns them)

## Post-Completion

- Ask the user before a toy-project end-to-end run (it uses claude and codex credits). This story changes no phase behavior.
