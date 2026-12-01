---
name: verify-herdr-notification-bridge
description: Verify ccplant-session-agent fallback completion detection, explicit-report suppression, turn deduplication, and ACP delivery whenever changing the Herdr notification bridge or its hc parent setup.
---

# Verify the Herdr notification bridge

Run this skill whenever changing `backend/pkg/provisioner/herdr_notifications.go`,
the `ccplant-session-agent` parent terminal setup in `provision.go`, or the hc
child wait and completion-message semantics.

From the repository root, run:

```bash
verification/herdr_notification_bridge/verify.sh
```

The runner pins TLC 1.8.0, checks the bounded two-turn TLA+ model, requires five
deliberately broken variants to produce counterexamples, and runs the linked Go
regressions. Read TLC results with `/statechart` when that skill is available.

The model corresponds to these implementation steps:

- `RunHerdrNotificationBridge` serializes stdin parent notes and fallback
  completion messages into ACP prompts.
- `watchHerdrChildCompletions` repeatedly asks Herdr Core for unseen child news.
- `herdrCompletionMessages` accepts only ended `done`/`idle` task turns greater
  than zero and records the greatest notified turn for each terminal.
- Herdr Core suppresses completion news after an explicit `hc send`; the bridge
  deliberately relies on that upstream `hc wait --children any` contract.

The verified properties are: no startup-idle notification, no notification
without observed work and settlement, no fallback for blocked/error, no
fallback after an explicit report, and at most one fallback per terminal turn.
The model bounds each terminal to two turns and does not verify the ACP server or
Herdr Core internals. The Go tests cover the JSON and message boundary.

The five mutations remove the startup-turn guard, admit blocked/error, skip the
working phase, ignore explicit reports, or remove turn deduplication. Every
mutation must fail its named invariant. For a real-code mutation check,
temporarily change `child.Turn <= notified[child.Terminal]` to `<` in
`herdrCompletionMessages`; the focused Go suite must fail before restoring the
guard.

Last synchronized against implementation commit `43fdac2c45ec2a997748210bf8202bd5e4389b18`.
Move this marker only after comparing the model transitions with the covered
functions and rerunning the complete verifier.
