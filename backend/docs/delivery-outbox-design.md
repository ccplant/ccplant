# Durable delivery outbox

## Status

Implemented for Slack-to-agent prompts and agent-to-Slack replies.

## Boundary

The API owns durable delivery state. It validates the exact Slack assignment and
inserts destination-specific content into `agentapi_deliveries` before any external
side effect. The API does not run the retry loop.

The worker maintains a long-poll connection to the restricted Slack-worker API. It
claims one row, performs the destination adapter, and reports either completion or a
delayed retry. Slack credentials are resolved by the worker at delivery time and are
never stored in the row.

```text
Slack event -> API enqueue(agent) -> delivery table -> worker -> session route
ACP event   -> API enqueue(slack) -> delivery table -> worker -> Slack API
```

The agent adapter optionally stops the current turn before posting the prompt. The
Slack adapter resolves the configured bot token and posts to the exact persisted
channel/thread. Existing API session routing remains the transport gateway; delivery
ownership and retry policy belong to the worker.

## Record and state machine

Each row contains a deterministic ID derived from its idempotency key, destination,
JSON payload, attempts, availability time, lease owner/generation/expiry, last error,
and timestamps. The common state machine is:

```text
pending -> leased(owner, generation) -> delivered
   ^              |
   +---- retry ---+
                  +--------------------> failed (attempt limit)
```

An expired lease may be claimed by another worker and increments the generation.
Complete and retry are compare-and-set transitions requiring the current owner and
generation, so a stale worker cannot finish a newer claim. Enqueue is idempotent and
returns the existing row for the same key. After eight failed claims, the worker marks
the row `failed` instead of retrying forever.

Delivery is at-least-once. A worker can crash after the external service accepts a
request but before completion is persisted. Consumers therefore must tolerate a
duplicate; the design does not claim exactly-once delivery.

## API surface

All endpoints require the Slack-worker principal. Enqueue endpoints additionally
revalidate the full `(bot, workspace, member, channel, thread, session)` assignment.

- `POST /internal/slack-worker/sessions/:id/deliveries/agent`
- `POST /internal/slack-worker/sessions/:id/deliveries/slack`
- `POST /internal/slack-worker/deliveries/claim`
- `GET /internal/slack-worker/deliveries/:deliveryId`
- `POST /internal/slack-worker/deliveries/:deliveryId/complete`
- `POST /internal/slack-worker/deliveries/:deliveryId/retry`
- `POST /internal/slack-worker/deliveries/:deliveryId/fail`

## Verification

Repository tests cover idempotent insert, exclusive claim, retry delay, expired-lease
takeover, and stale completion rejection. Controller tests prove an inbound prompt is
persisted as `pending`; event-handler and relay tests prove neither direction bypasses
the outbox; worker tests prove both adapters run and complete a claimed row. The
`api.integration.slack-session-attach` E2E waits for a persisted agent delivery to
reach `delivered` through a real preview worker.

`verification/slack_worker_delivery/DeliveryOutbox.tla` checks one-record
idempotency, lease ownership, side-effect ordering, completion ordering, and
generation fencing across two workers, including lease expiry and takeover.
