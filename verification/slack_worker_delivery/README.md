# Slack worker delivery state machine

`DeliveryOutbox.tla` formalizes the implemented durable queue shared by both delivery
directions. `SlackWorkerDelivery.tla` retains the least-privilege reply relay model,
and `SlackSessionAttachment.tla` formalizes attaching an existing
session and sending Slack messages into it. `SlackMemberIdentity.tla` formalizes
resolving a Slack member to a CCPlant principal from that principal's settings.
`SlackCustomIdentityTrust.tla` formalizes the smaller custom-token path that
trusts a self-registered member without a challenge. These models correspond to
`backend/docs/slack-worker-rpc-forwarding-design.md` and act as implementation
contracts for the outbox worker, identity, and session authorization paths.

## Durable delivery outbox

One idempotent row moves through `pending -> leased -> delivered`; retry returns it to
`pending`. A claim records one worker, increments the generation, and has an expiring
lease. Only the current owner/generation may complete or retry. An expired delivery can
be reclaimed, while a stale worker's later completion is rejected. The implementation
also terminates at `failed` after eight unsuccessful claims so poison rows do not loop
forever; repository and worker tests cover that bounded-retry policy.

The bounded model explores two workers, lease expiry/takeover, retry, and up to three
generations. It verifies that an idempotency key creates one row, a live lease has a
current owner, an external effect requires a current lease, completion follows an
effect, completion uses the current generation, every persisted state has its matching
append-only journal event, and the dedicated event-table projection is complete. The
mutation suite breaks those rules with duplicate enqueue, ownerless lease, pre-claim
effect, pre-effect ack, stale completion, a state update without a journal append, and
a journal append without its event-table projection.

## Relay handoff and top-level DM recovery

`SlackDMRelayRecovery.tla` models the boundary added after a production relay
stalled behind one failed Slack delivery. The relay cursor advances only after
the corresponding payload is durably present in the outbox; it does not wait
for the delivery worker to finish its external Slack call. A failed poison row
therefore cannot prevent a later ACP chunk from receiving its own durable row.

The same model covers Slack DM ingress without `thread_ts`. A top-level message
may recover the persisted thread only when it is a DM and the exact
workspace/member/channel has one live attachment. Zero or multiple matches
remain fail-closed, and the routed send retains the attachment's stored thread
rather than the incoming message timestamp.

The bounded model completes 578 generated / 70 distinct states at depth 9. It
checks the durable cursor prefix, poison-row isolation, persisted-thread use,
ambiguous-match rejection, and the DM-only boundary. Five mutations respectively
advance before enqueue, block after a failed row, use the incoming timestamp,
route an ambiguous match, and route a non-DM top-level message; all are rejected.

## State and transitions

- A delivery binding moves from `pending` to `active` and finally `terminal`.
- `Activate` selects exactly one immutable transport, `worker`.
- `Claim` assigns one worker, advances the lease generation, and creates a
  capability bound to the Slack session and generation.
- `Renew` rotates the capability version while retaining the same lease owner.
- `Read` authorizes one ACP event read. The gate checks active binding,
  transport, live lease, sole owner, session, generation, action, and current
  capability version.
- `Post` records Slack accepting the selected event. Duplicate posts are
  deliberately allowed, representing a crash after Slack accepted a post but
  before the cursor acknowledgement committed.
- `Ack` advances the cursor only for the next event, after a successful post,
  using the current capability.
- `Expire` removes the owner but retains old capabilities and in-flight state so
  stale operations are explored after another worker claims the next
  generation.
- `Terminalize` is allowed only after both bounded events are acknowledged.

The bounded model uses two workers, one Slack session, one ordinary session,
two ordered events, two lease generations, and multiple capability versions.
That is enough to explore takeover, stale-token, wrong-session, retry, and
cursor-order interleavings without assuming a favorable scheduler.

## Checked safety properties

- a delivery has at most one live owner;
- ownership exists only for an active binding and lease;
- legacy and worker transports are never enabled together;
- an event read is limited to the assigned Slack session, allowed action,
  current owner, generation, lease, and rotated capability;
- posting after lease loss is rejected;
- acknowledgement requires the current capability and a successful Slack post;
- the cursor neither skips nor moves backward;
- every acknowledged prefix event was posted;
- a delivery cannot become terminal while an event remains unacknowledged.

The model promises **at-least-once**, not exactly-once, Slack delivery. A
post-success/ack-crash execution may post the same event twice. It must never
advance the cursor past an event that Slack has not accepted.

## Mutation checks

`verify.sh` first checks the normal model and then requires TLC to reject these
thirteen realistic broken variants:

1. enable legacy and worker transport together;
2. claim before the API activates a binding;
3. give two workers live ownership;
4. read an ordinary, unassigned session;
5. use a read capability for a forbidden action;
6. accept a capability from an old lease generation;
7. accept the pre-rotation capability;
8. post after lease loss or takeover;
9. acknowledge before Slack accepts the post;
10. skip an event while advancing the cursor;
11. move the cursor backward;
12. let a stale owner acknowledge after takeover;
13. terminalize before all events are acknowledged.

The normal model completes an exhaustive breadth-first search of 10,102
generated states / 3,458 distinct states at depth 18. All thirteen mutations
produce the expected invariant counterexample.

## Existing-session attachment and send model

An active `SlackAttachment` is a one-to-one binding between one Slack thread
and one live, authorized session. Attaching does not mutate the session runtime
or grant the Slack worker general session access.

`SlackSessionAttachment.tla` models:

- an allowed and denied Slack actor;
- a newly created session, an authorized existing session, a foreign session,
  and a stopped session;
- attach, detach, reattach, and attachment generations;
- two Slack threads and two Slack event IDs;
- a one-time send capability bound to session, thread, attachment generation,
  and Slack event ID;
- session termination after capability issue but before send;
- two workers racing or retrying the same Slack event.

The checked properties require that attach is allowed only for a mapped actor
with session access and a live target, that an active binding cannot be silently
overwritten, and that send targets exactly the current session/thread/generation.
Each Slack event causes at most one agent-side send, even when Slack or the
worker retries it.

The normal attachment model completes an exhaustive search of 33,253 generated
states / 13,400 distinct states at depth 12. Eleven mutations are rejected:

1. attach by an unauthorized Slack actor;
2. attach a foreign session;
3. attach a stopped session;
4. overwrite an active attachment without detach;
5. issue send authority for an unauthorized actor;
6. issue two sends for one Slack event ID;
7. send to a different session;
8. send from a different thread;
9. use a capability from an old attachment generation;
10. send after the session stopped;
11. replay a one-time send capability.

Reply delivery remains at-least-once, because Slack posting and cursor ack are
separate operations. Inbound Slack-to-agent send is idempotent by Slack event ID
and is modeled as at-most-once to prevent duplicate prompts.

## Settings-backed Slack member identity

For a managed/default Slack connection, the event identity key is the exact
`(workspace/team ID, member ID)` pair.
The browser creates a challenge for the current CCPlant principal without claiming a
Slack member ID. The managed Slack worker takes the exact workspace/member pair from
the authenticated DM event carrying that single-use code and only then binds it to the
challenge owner. Challenge TTL, attempt limiting, code hashing, Slack event
deduplication, and atomic persistence are implementation requirements; the bounded
model abstracts their successful evidence as `CompleteSlackChallenge`. Resolution
fails closed unless there is exactly one verified owner. `SlackBot.allowed_user_ids` is checked
separately and never substitutes the Bot owner for the resolved user.

`SlackMemberIdentity.tla` checks that challenges cannot be written for another user,
verification requires both that self-owned challenge and Slack DM proof, the browser
never chooses the external member, one workspace/member pair
has at most one verified owner, workspace and allowlist boundaries survive
resolution, and the resulting send retains that owner's session authorization.
Its mutation suite deliberately attempts foreign settings writes, proof bypass,
duplicate mappings, unverified or ambiguous resolution, workspace omission,
allowlist bypass, and session-authorization bypass.

`SlackIdentityPolicy.tla` covers the per-Bot personal feature opt-in. Basic bots
do not require identity evidence but still preserve the member allowlist and bot
owner session boundary. A personal Bot can only be enabled after verification
and every operation then requires that proof. Mutations exercise basic allowlist
bypass, personal proof bypass, cross-owner session grant, and enabling personal
features without proof; each must produce an invariant counterexample.
The normal policy model completes 15 generated / 8 distinct states at depth 5;
all four mutations produce the expected invariant counterexample.

The normal identity model completes an exhaustive search of 43,013 generated
states / 8,463 distinct states at depth 16. All eight mutations produce the
expected invariant counterexample.

## Initial custom-token manual trust

DM challenge handling is outside the initial custom-token scope. A user may register a
member in their own settings with assurance `manual_custom`. That registration is
accepted only for the exact custom Slack connection, workspace, and member and is still
subject to `allowed_user_ids` and the registering principal's session authorization.
It cannot be reused by a managed/default connection or another custom connection.

`SlackCustomIdentityTrust.tla` checks self-owned writes, no silent owner overwrite,
connection/workspace confinement, rejection by managed connections, and preservation
of session authorization. This explicitly models the reduced assurance rather than
calling the manual registration verified.

The normal custom identity model completes 541 generated / 189 distinct states at
depth 6. Six mutations cover foreign settings writes, owner overwrite,
cross-connection, cross-workspace, managed-connection reuse, and session-authorization
bypass; all produce the expected invariant counterexample.

Run:

```bash
./verification/slack_worker_delivery/verify.sh
```

Product tests and `api.integration.slack-session-attach` provide the corresponding
implementation and preview coverage; the formal model complements rather than replaces
those executable checks.
