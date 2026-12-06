---
worth: yes
added: 2026-12-06
---
# ralphex has no design step, so an epic needs autopilot to split it into plans

ralphex goes from a task to one plan (`--plan`), then runs that plan. A change too large for one plan
has no native path. Today the autopilot plugin fills the gap with its `autopilot-design` skill: it
writes an epic (`docs/designs/<YYYYMMDD>-<slug>.md`) with the overall design and one story per future
plan, each with its scope, dependencies and "Done when". The orchestrator then plans, runs, publishes
and merges each story in its own worktree into an `epic/<slug>` integration branch, and opens one final
pull request.

Wanted: a ralphex design step that works like plan creation, one level up:

- `ralphex --design "<task>"` reads the code, asks clarifying questions (QUESTION signal), shows a draft
  (a draft signal like PLAN_DRAFT) with accept, revise, interactive review and reject, and writes the
  epic file to `docs/designs/`.
- A design review step like `--plan-review` (External reviewer, Same agent, Skip review).
- A way to start a story from the epic: `ralphex --plan` with the story as its task and the epic as
  context, so each story becomes one plan, one run and one pull request.
- Session resume and phase skipping for the design step, as the persistent-session-resume epic adds
  for the other phases.

Open questions for the design:

- Story sequencing. Does ralphex only write the epic and plan one story at a time, or does it also run
  independent stories in parallel worktrees and merge them into `epic/<slug>`? The second needs
  dependency order, merge-conflict handling and one final pull request, which autopilot does today.
- Epic format. Reuse the autopilot `design-format.md` template so both tools read the same files.
- Prompt file. A new `make_design.txt` beside `make_plan.txt`, overridable with the same local, global
  and embedded fallback.

Requested by the user on 2026-12-06, during the persistent-session-resume autopilot epic.
