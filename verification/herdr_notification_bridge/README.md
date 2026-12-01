# Herdr notification bridge verification

This model covers the fallback completion notifications emitted by
`RunHerdrNotificationBridge`, `watchHerdrChildCompletions`, and
`herdrCompletionMessages` in `backend/pkg/provisioner/herdr_notifications.go`.

The model treats one `hc wait --children any` result and the bridge's update of
its per-terminal notified-turn map as one atomic step. It explores two task
turns, both settled states (`done` and `idle`), explicit child reports, and the
`blocked` and `error` paths that remain owned by Herdr Core parent notes.

## Properties

- Startup `idle` (turn zero) never produces a completion notification.
- A fallback notification follows a task that was observed working and settled.
- `blocked` and `error` never use the fallback completion path.
- An explicit child report suppresses the fallback for that turn.
- Each terminal turn produces at most one fallback notification.

`verify.sh` checks the valid model, requires five implementation-shaped
mutations to violate their corresponding property, and runs the focused Go
regressions.

Run it from the repository root:

```bash
verification/herdr_notification_bridge/verify.sh
```

The bounded model does not prove ACP transport delivery or Herdr Core's own
parent-note implementation. It assumes `hc wait --children any` exposes only
unseen child news, as specified by Herdr Core, and the Go tests verify the JSON
boundary consumed by this bridge.
