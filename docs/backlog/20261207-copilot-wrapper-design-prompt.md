---
worth: maybe
added: 2026-12-07
where: scripts/copilot-as-claude/copilot-as-claude.sh:100
finding_key: copilot-wrapper-design-prompt-not-detected
priority: P2
---
# The Copilot wrapper does not detect a design prompt

## Evidence

Found in the plan review of story 3 (`docs/plans/20261207-design-mode.md`) of the epic `docs/designs/20261207-native-design-step.md`. The plan does not include a fix.

`copilot-as-claude.sh` treats a prompt as a plan prompt only when it holds the QUESTION, PLAN_DRAFT and PLAN_READY markers. `make_design.txt` has no ready signal, so the wrapper handles a design session as a task or review session:

- Copilot runs with `--autopilot --no-ask-user` and without the plan adapter rules.
- The wrapper does not stop the output at the first QUESTION or PLAN_DRAFT block. Copilot can continue after the block in the same message.

No real Copilot design run was made, so the effect on the user is not measured.

## Acceptance criteria

- [ ] The wrapper treats a design prompt as an interactive creation prompt and stops at the first QUESTION or PLAN_DRAFT block
- [ ] The adapter text of a design session does not tell Copilot to write a file or to send PLAN_READY
- [ ] The wrapper tests cover a design prompt

## Related work

- [Native design step for epics](no-native-design-step-for-epics.md)
