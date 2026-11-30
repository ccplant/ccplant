# SlackBot connection state machine

`SlackBotConnection.tla` models the persisted `active`/`paused` configuration,
the implicit socket lifecycle, worker ownership, update generations, deletion,
and terminal manager shutdown.

Implementation mapping:

- `StartWorker`, `StopInactive`, and `Update`: `SlackSocketManager.reconcile`,
  `requiredWorkers`, `startLeaderElection`, and `stopWorker`.
- `StopManager`: `SlackSocketManager.Stop`, `stopAll`, and the stopped fence.
- `Connected`, `ConnectionLost`, and `Retry`: `SlackSocketWorker.Run` and
  `runOnce`.
- `Pause`, `Resume`, and `Delete`: SlackBot status persistence and reconciliation
  through `SlackBotController` and `SlackBotRepository`.

Run `./verification/slackbot_connection/verify.sh`. It checks the normal model,
then proves the checker rejects duplicate worker start, reconnect while
paused/deleted/stopped, and overlapping old/new workers during an update.
