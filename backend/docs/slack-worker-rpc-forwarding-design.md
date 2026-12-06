# Slack reply forwarding from the worker

> The direct in-memory relay described here is retained as historical context. The
> implemented delivery path now uses the API-owned durable outbox documented in
> [delivery-outbox-design.md](delivery-outbox-design.md) for both agent and Slack
> destinations.

## Status

Implemented initial production slice. This document covers SlackBot-triggered session replies, existing
session attachment, inbound sends, and Slack-member identity verification. It preserves
the ordinary session runtime and the existing SlackBot message filters, but adds
control-plane state and a DM-only verification path to Socket Mode admission.

The Slack integration runs in the shared `worker` process with a distinct
`AGENTAPI_SLACK_WORKER_TOKEN` and exact server-validated
`(bot, workspace, member, channel, thread, session)` assignments for list/create/send,
stop, and ACP SSE. The generic and Slack clients retain separate tokens and API surfaces
inside that process. Relay cursors advance only after the corresponding durable Slack
delivery reaches `delivered`, so reconnect remains at-least-once without losing queued
content across worker restarts.

When the Slack worker runs separately from the API, its managed/default connection
discovers the workspace through Slack `auth.test` and registers that evidence through
the `AGENTAPI_SLACK_WORKER_TOKEN`-protected control API. The API persists the first
workspace registration and accepts idempotent reconnects, but rejects a different
workspace instead of silently moving existing identities. `AGENTAPI_SLACK_MANAGED_WORKSPACE_ID`
remains an authoritative migration fallback. An in-process `SLACK_BOT_TOKEN` connection
may also discover the workspace directly through Slack `auth.test` for backward
compatibility.

The generation-fenced delivery repository is implemented as a shared outbox. Bot-scoped
leader election still owns Socket Mode admission, while delivery claims use their own
owner, generation, and expiry fence.

## Goal

Remove Slack-specific reply delivery from the session runtime. A SlackBot-triggered
session must be provisioned and run exactly like every other session. The worker owns
both sides of the Slack integration:

1. receive a Slack event and start or reuse an ordinary session;
2. subscribe to that session's ACP JSON-RPC output through the control API;
3. post agent messages to the originating Slack thread.

No Slack token, channel, thread, Slack helper binary, or Slack delivery process may be
placed in the session settings, session Pod, native runtime, or provisioner.

## Decision summary

- Every session uses the same ACP JSON-RPC event stream. Slack-specific delivery is
  removed from the agent/session runtime and performed by a separately credentialed
  Slack worker.
- The API, not the worker, selects a delivery. The worker receives short-lived,
  single-session, generation-fenced capabilities and cannot list or open arbitrary
  sessions.
- A Slack thread may be explicitly attached one-to-one to an authorized live existing
  session. Subsequent Slack events use one-time, event-bound send capabilities.
- A Slack actor is resolved from the exact `(Slack workspace ID, member ID)` registered
  in that CCPlant user's own settings. `SlackBot.allowed_user_ids` remains a separate
  Bot admission filter and never grants the Bot owner's session authority.
- A managed/default Slack connection requires DM verification and records
  `dm_verified`. For a custom-token connection, a user-owned settings registration is
  trusted immediately but confined to that exact connection and marked `manual_custom`.
- Agent-to-Slack delivery is at-least-once. Slack-to-agent send is idempotent and
  at-most-once per Slack event ID.

## Current architecture

The worker already owns Slack Socket Mode and starts SlackBot sessions through the
normal `/start` API. Reply delivery takes a separate path:

```text
Slack event
  -> worker SlackSocketManager / SlackBotEventHandler
  -> POST /start with params.slack
  -> session settings contain channel, thread and decrypted bot token
  -> provisioner starts /usr/local/bin/acp-posts inside the session runtime
  -> ACP bridge writes a second acp-posts JSONL history file
  -> acp-posts tails the file and calls Slack chat.postMessage
```

The relevant implementation is currently spread across:

- `internal/modules/slackbot/event_handler.go`, which builds `SlackParams`;
- `internal/domain/entities/session.go` and `pkg/sessionsettings/types.go`, which carry
  Slack-only session data;
- `internal/infrastructure/services/kubernetes_session_manager.go`, which resolves and
  embeds the bot token;
- `pkg/acp/bridge/bridge.go`, which writes the acp-posts-specific JSONL file;
- `pkg/provisioner/provision.go`, which starts `acp-posts`;
- `Dockerfile.agent` and Helm `kubernetesSession.slackIntegration`, which install and
  inject the runtime dependency and credential.

This makes Slack reply behavior depend on the runtime type and distributes a Slack
credential into the execution plane.

## Protocol clarification

ACP `POST /rpc` is the client-to-agent request path. Agent output is delivered as
JSON-RPC messages over `GET /sse`, primarily:

```json
{
  "jsonrpc": "2.0",
  "method": "session/update",
  "params": {
    "sessionId": "...",
    "update": {
      "sessionUpdate": "agent_message_chunk",
      "content": {"type": "text", "text": "..."}
    }
  }
}
```

Therefore "hook RPC" means subscribing to the JSON-RPC event stream, not intercepting
or proxying `POST /rpc`. The API's `ACPController` already resolves and reconnects the
stream for local Kubernetes sessions, direct runtimes, and remote External Session
Managers. The worker-facing stream must reuse that routing component.

## Proposed architecture

```text
                         control plane
 Slack event    +-----------------------------------------+
 -------------> | worker                                  |
                |  SlackSocketManager                     |
                |      -> ordinary POST /start            |
                |  SlackReplyRelay                        |
                |      -> claim delivery ownership        |
                |      -> subscribe to ACP JSON-RPC SSE   |
                |      -> Slack chat.postMessage          |
                +------------------|----------------------+
                                   |
                                   | per-session delivery capability
                                   v
                +-----------------------------------------+
                | API                                     |
                |  Slack delivery lease/cursor repository |
                |  RuntimeACPEventSource                  |
                +------------------|----------------------+
                                   |
                       same routing for every session
                    +--------------+---------------+
                    |              |               |
                 local K8s     direct runtime   remote ESM
                    |              |               |
                    +------ ACP JSON-RPC SSE -------+
```

The runtime receives only the normal session request. The association with Slack stays
in control-plane metadata:

- `slackbot_id` identifies the SlackBot and therefore its current credential;
- `slack_channel` identifies the destination channel;
- `slack_thread_ts` identifies the destination thread;
- `slack_delivery_transport=worker-rpc-v1` opts the session into the new relay and is
  also the mixed-version rollout fence.

These tags already exist except for the transport marker. Tokens must never be stored
in tags or delivery state.

## Components

### RuntimeACPEventSource

Extract the runtime lookup and SSE dial/reconnect logic from `ACPController` into a
service that can be shared by:

- the user-authorized `GET /acp` handler;
- a worker-authorized internal stream handler.

The source accepts a public session ID and an opaque cursor, resolves aliases and
routes, and returns ordered ACP envelopes plus their cursor. It must retain the current
support for local, direct-runtime, and remote-ESM sessions. Controllers must not call
one another.

Add this capability-authenticated endpoint:

```text
GET /internal/slack-relay/deliveries/:sessionId/events
Authorization: Bearer <single-session delivery capability>
Last-Event-ID: <opaque acknowledged cursor>
Accept: text/event-stream
```

The ordinary worker control token is explicitly rejected. The endpoint verifies that
the capability is current, unexpired, and bound to all of the following before it opens
the runtime stream:

- the requested public session ID;
- one persisted Slack delivery ID;
- the current lease owner and lease generation;
- the `events:read` action;
- the `slack-relay` audience.

It also verifies server-side that the session has
`slack_delivery_transport=worker-rpc-v1` and that the persisted delivery binding still
matches the session route. It emits the runtime cursor as the SSE event ID and raw ACP
JSON-RPC as data. The stream is cancelled when the capability or delivery lease expires.
Possession of a capability for session A cannot list, discover, or open session B.

### SlackReplyRelay

Add a Slack worker component next to `SlackSocketManager`. It asks the API for the next
server-selected delivery assignment and runs a bounded number of stream pumps. It does
not list sessions and cannot request a claim for an arbitrary session ID.
For every event it:

1. accepts only `session/update` with `agent_message_chunk` and text content;
2. resolves the SlackBot and its credential through the Slack-specific credential role;
3. posts the text to `slack_channel` / `slack_thread_ts`;
4. acknowledges the event cursor only after Slack accepted the post.

Thought, tool, plan, user-message, permission, and JSON-RPC result envelopes are not
posted. This matches the existing acp-posts input, which is written only for flushed
agent message chunks.

The relay uses a global concurrency limit and one in-order pump per claimed session.
Slack `429` responses honor `Retry-After`; transient network and `5xx` errors use
bounded exponential backoff with jitter. Authentication and invalid-destination errors
are recorded as non-retryable until the SlackBot configuration changes.

### Delivery ownership and cursor

More than one worker replica may run, and an SSE reconnect replays unacknowledged
events. Delivery therefore needs persisted, generation-fenced state, not an in-memory
map or only Kubernetes leader election.

Persist a `SlackDeliveryState` keyed by public session ID in the application KV store:

```text
session_id
cursor                    last successfully delivered opaque event cursor
owner_id
lease_generation
lease_expires_at
capability_hash           hash of the current random bearer capability
capability_expires_at
last_event_hash           diagnostics and replay consistency check
last_error / next_retry_at
created_at / updated_at
```

The destination remains sourced from immutable session routing tags; the token remains
sourced from the SlackBot credential resolver. The API creates a pending delivery record
during authenticated Slack `/start` admission, before launching or reusing the session,
and activates it only after the session association is committed. A reconciliation job
repairs pending records after an API crash. The relay never creates state by scanning
arbitrary sessions.

Add a narrow Slack-relay API, separate from `/internal/worker`:

```text
POST /internal/slack-relay/claims/next
POST /internal/slack-relay/deliveries/:sessionId/renew
POST /internal/slack-relay/deliveries/:sessionId/ack
POST /internal/slack-relay/deliveries/:sessionId/fail
```

`claims/next` is authenticated with a role-specific Slack relay identity and takes only
worker identity and capacity; it has no session ID parameter. The API chooses an eligible
delivery and returns its destination metadata, cursor, generation, expiry, and a random
single-session capability. Only the capability hash is persisted. Renew rotates the
capability. Events, renew, ack, and fail require that capability rather than the broad
worker token.

Every renew, ack, and fail is checked against the capability's owner and
`lease_generation`. A stale owner, token, or generation receives `409 Conflict` or
`401 Unauthorized`. Cursor advancement is monotonic and an ack for an event other than
the next observed event is rejected. On lease loss the worker cancels the stream before
another post.

The delivery guarantee is at-least-once. If Slack accepts a post and the worker dies
before the cursor ack commits, the event may be posted twice. The design must not claim
exactly-once behavior because Slack posting and cursor persistence are not one atomic
transaction. The event cursor and hash must be logged so duplicates can be diagnosed.

### Binding and configuration behavior

The session keeps the `slackbot_id`, channel, and thread that were selected when the
Slack event was admitted. Credential values are resolved when sending, so token
rotation takes effect without restarting a session. Pausing a SlackBot stops new event
admission but does not silently discard replies already produced by its running
sessions. Deleting the SlackBot makes future sends fail closed because its credential
can no longer be authorized; the delivery state records the reason.

A reused session retains its original Slack thread tags, as it does today. The event
handler must reject reuse if the requested Slack routing tags do not match the selected
session.

### Existing-session attachment and inbound send

SlackBot may attach a Slack thread to an already-running session and send subsequent
thread messages to that session. This must use the same reply relay as a Slack-created
session without adding Slack fields or credentials to the runtime.

Represent the association as a control-plane `SlackAttachment`, not by mutating the
session request or trusting caller-supplied tags:

```text
attachment_id
slackbot_id
channel
thread_ts
session_id
session_owner / scope / team snapshot
attachment_generation
status                  active | detached
reply_start_cursor      stream head captured at attach time
created_by_principal
created_at / detached_at
```

The active relation is one-to-one: one Slack thread has at most one session and one
session has at most one Slack thread. Switching either side requires an explicit detach
followed by attach, which advances `attachment_generation`. This avoids ambiguous prompt
routing and duplicate reply fan-out. A future many-to-one feature must use a separate
model and explicit product semantics.

Attach admission requires all of the following:

- the exact `(Slack workspace/team ID, Slack member ID)` maps to a canonical
  CCPlant principal through that principal's own user settings;
- that principal can read and send to the target session under its user/team scope;
- the SlackBot is active and accepts that user/channel/event;
- the target session is live and supports the canonical ACP event stream;
- neither the thread nor the session already has another active attachment.

For the initial custom-token implementation, the settings entry is trusted when its
authenticated CCPlant user writes it. It is not proof of Slack-account ownership. The
entry is therefore bound to the exact custom `slack_connection_id` as well as the
workspace/member pair, and cannot authorize events received by a managed/default or
another custom connection. A duplicate active owner for the same connection/workspace/
member key is rejected. Removing or changing the setting revokes future attach/send
admission and any unconsumed capability.

`SlackBot.allowed_user_ids` remains a separate exact-match admission filter. It answers
whether a member may speak to this Bot; it does not identify the CCPlant principal and
must not confer the Bot owner's session authority. SlackBot ownership alone likewise
does not authorize access to a session. Attaching starts reply forwarding from the
current stream head and must not replay the existing conversation into Slack.

#### Slack identity settings and assurance modes

The user-owned settings record contains durable identity state, but never a challenge
code:

```text
owner_user_id
slack_connection_id
slack_workspace_id
slack_member_id
assurance                 manual_custom | dm_verified
identity_generation
verified_at
verified_via_slackbot_id  audit only
```

`slack_workspace_id` is Slack's workspace/team identifier. It is not the existing
SlackBot `team_id`, which denotes a CCPlant authorization team. A registered SlackBot
installation therefore needs separate immutable `slack_workspace_id` metadata,
resolved from the authenticated Slack installation and checked on every event.

The initial implementation supports only `manual_custom` for custom-token connections:

```text
authenticated user settings write
  -> verify the user can access the selected custom SlackBot resource
  -> resolve immutable connection/workspace identity from the registered credential
  -> reject an existing owner of the same connection/workspace/member key
  -> persist manual_custom and increment identity_generation
```

This deliberately trusts the member ID entered by the user. It can cause messages from
that Slack member to run with the registering user's CCPlant session authority, so the
UI and audit log must label it as unverified/manual. It does not let the registering
user act as that Slack member, and it never grants access to another CCPlant user's
session. `SlackBot.allowed_user_ids` and normal session authorization still apply.

The manual mapping is never looked up by workspace/member alone. Resolution requires
all of `slack_connection_id`, `slack_workspace_id`, and `slack_member_id`; this prevents
a manually trusted identity from weakening a managed/default Bot or a different custom
installation.

DM challenge is opt-in per user-scoped SlackBot through
`personal_features_enabled`. Existing bots default to `false` and continue to use
the SlackBot owner/scope and `allowed_user_ids` boundaries without an identity
migration. Enabling personal features is limited to user-scoped bots and requires
the owner to complete this managed-connection DM flow before the bot can be saved:

```text
CCPlant settings UI
  -> create pending identity and short-lived challenge
  -> display: "DM verify <code> to <SlackBot>"

Slack DM from the claimed member
  -> Slack worker receives the authenticated Socket Mode event
  -> worker forwards challenge ID/code plus Slack event evidence
  -> control-plane API atomically consumes challenge
  -> pending identity becomes verified
```

The managed/default user interaction is `verify A7K2-M9QP-4H2D` in a direct-message channel
with the selected Bot. The code is random, copyable, single-use, valid for five minutes,
and limited to a small number of attempts. Persist only an HMAC/SHA-256 digest (with a
server-side key), never the plaintext code. Store challenge state separately from user
settings:

```text
challenge_id
owner_user_id
slackbot_id
slack_workspace_id
slack_member_id
code_digest
status                    pending | consumed | expired | cancelled
expires_at
attempt_count / max_attempts
consumed_slack_event_id
created_at / consumed_at
```

The Slack worker recognizes verification commands before normal session message
admission, but only for an active Bot, a genuine DM, and a human message. It receives no
settings-write authority. It calls a narrow challenge-completion endpoint with the
SlackBot/installation ID, workspace ID, event member ID, Slack event ID, and submitted
code. The API verifies all bindings, expiry, attempt limit, event deduplication, and
exactly one pending settings owner before one atomic transaction:

1. reserves/consumes the Slack event ID;
2. changes the challenge from `pending` to `consumed`;
3. changes that owner's exact identity mapping from `pending` to `verified`;
4. rejects another verified owner for the same workspace/member pair.

The Bot may reply in the DM with a generic success or failure message, but failure must
not reveal another user's account or mapping. Channel messages, mentions, reactions,
forwarded messages, bot messages, and a code received through another Slack workspace
cannot complete verification. Deleting or replacing the settings mapping increments
`identity_generation`; attach/send capabilities bind that generation so revocation also
invalidates unconsumed authority.

The endpoint surface keeps manual registration and challenge handling separate:

```text
POST   /user/settings/slack-identities
POST   /user/settings/slack-identities/challenges
GET    /user/settings/slack-identities
DELETE /user/settings/slack-identities/:identityId
POST   /internal/slack-identity/challenges/complete
```

The user endpoints use the ordinary authenticated user and can affect only that user's
settings. Challenge creation rejects custom-token connections; direct manual
registration rejects managed/default connections. The completion endpoint accepts only
the narrow Slack identity-verifier role and only a managed/default connection. The
general worker credential, reply capability, and send capability are rejected.

For each subsequent Slack message, the API creates or reuses an inbound-delivery record
keyed by Slack event ID and issues a one-time send capability bound to:

- attachment ID and current attachment generation;
- exact session ID, channel, and thread;
- canonical triggering principal;
- Slack event ID;
- the single `session:send` action and a short expiry.

The Slack worker uses that capability only on the attachment-scoped send endpoint. The
API rechecks the active attachment, generation, session status, actor authorization, and
event dedup record before enqueueing the prompt. A Slack retry returns the persisted
result and never sends the same event twice. Detach, reattach, session stop, principal
access loss, or capability expiry invalidates an unconsumed send.

The reply-relay capability remains read/ack-only. It never gains `session:send`; keeping
the two capabilities separate prevents compromise of a passive relay pump from becoming
prompt-injection authority.

### Authorization boundary

The Slack relay must not run with the existing general worker control token. That token
can list, stop, message, and delete sessions for schedule and TTL duties, so putting it
in the same process or Pod would make endpoint-level capability checks an ineffective
security boundary.

Split the deployment and credentials as follows:

```text
general worker
  schedule / TTL / stock duties
  existing worker-control credential

Slack worker
  Socket Mode admission + SlackReplyRelay
  SlackBot configuration/credential reader role
  narrow Slack-trigger admission role
  narrow Slack-relay claim identity
  no general worker-control credential
```

The Slack-trigger admission role may only start, reuse, send to, or stop a session whose
persisted association matches the authorized SlackBot/channel/thread. The API performs
that tag check; a caller-supplied session ID is not sufficient. If execution tokens
remain client-signed, Slack uses a separate signing key and audience that cannot mint a
schedule or webhook execution token.

The per-session delivery capability permits only `events:read`, `lease:renew`,
`cursor:ack`, and `delivery:fail` for one delivery generation. It does not permit session
listing, message history reads, prompts, stop, delete, restart, secret reads, or access
to the public `/acp` API. A capability is never written to logs or persistent plaintext
storage.

## Runtime and schema removals

After cutover, remove:

- `entities.SlackParams` and `SessionParams.Slack`;
- `RunServerRequest.SlackParams` and `sessionsettings.SlackParams`;
- Slack token resolution and embedding in session settings;
- ACP bridge `outputFile`, acp-posts envelope types, and JSONL writes;
- `runAcpPosts`, `acpHistoryPath`, and the provisioner worker;
- the `acp-posts` download from `Dockerfile.agent`;
- session ServiceAccount access used only to read the Slack bot token;
- `kubernetesSession.slackIntegration` Helm values, templates, migration code, and docs.

Slack credentials remain only in the API/Slack-worker control plane. SlackBot credential
access also uses a Slack-specific role; the general worker and a delivery capability
cannot read it. The existing external API remains write-only for secret values.

## Rollout and rollback

Use an explicit transport marker so old and new paths can coexist without double
posting.

1. Deploy the API first with the shared event source, capability stream endpoint,
   delivery repository, guarded claim/ack API, and no behavior change.
2. Deploy the separately credentialed Slack worker with
   `worker.slack.replyRelay.enabled=false`; run the relay in a
   non-posting observation mode to verify stream routing and event selection.
3. Enable `worker-rpc-v1` for newly created SlackBot sessions. For these sessions the
   event handler adds the transport marker and does not send `SlackParams`.
4. Existing unmarked sessions continue using acp-posts until they terminate. The worker
   must never relay an unmarked session.
5. After the legacy sessions drain, remove the runtime path and deprecated Helm values.

Rollback before step 5 switches new session creation back to the legacy transport.
Changing the marker or transport of an already-running session is forbidden because it
could cause a replay and duplicate posts.

## Observability

Add counters and gauges for claimed sessions, active streams, selected events, Slack
post successes/failures/retries, lease conflicts, cursor lag, reconnects, and duplicate
risk windows. Logs include session ID, SlackBot ID, channel, thread, event cursor,
delivery generation, and error class, but never message text or tokens.

The Slack worker readiness check should fail only when its narrow admission/claim APIs
are unavailable; an individual Slack delivery failure degrades that delivery and must
not restart Socket Mode admission. It cannot affect the schedule or TTL worker loops.

## Verification plan for implementation

### Unit and integration tests

- ACP envelope selection and malformed/unsupported envelope handling;
- strict in-order cursor advancement;
- claim exclusivity, expiry takeover, stale-owner and stale-generation fencing;
- ordinary worker tokens and capabilities for another session cannot open a stream;
- claim selection is server-side and cannot be directed to an arbitrary session;
- capability expiry, rotation, hash comparison, and action/audience restrictions;
- reconnect from the last acknowledged cursor;
- Slack success, `429`, transient error, permanent error, and cancellation behavior;
- local Kubernetes, direct-runtime, and remote-ESM routing through the shared event
  source;
- SlackBot token rotation without session restart;
- custom identity registration is self-owned, unique, and bound to the exact custom
  connection/workspace/member; a managed or different custom connection cannot use it;
- managed/default identity challenge is created without a member claim; the restricted
  Slack worker obtains workspace/member from the authenticated DM event carrying the
  single-use code, with expiry, attempt limits, event deduplication, and atomic unique
  verification;
- settings ownership and identity-generation revocation of unconsumed send authority;
- no Slack fields or token in provision settings, Pod environment, logs, or API DTOs;
- mixed-version marker prevents both missing delivery and dual delivery;
- worker restart and lease takeover do not skip an event.

### Formal verification

Model delivery as `Unclaimed -> Claimed(generation) -> Posted -> Acked`, with lease
expiry/takeover and worker crash transitions. Check at least these invariants:

- at most one unexpired owner exists for a session and generation;
- only the current owner/generation can renew, ack, or fail;
- a capability authorizes exactly one session, delivery generation, and action set;
- the acknowledged cursor never moves backward or skips an observed event;
- no cursor is acknowledged before the corresponding Slack post succeeds;
- retry and takeover preserve every unacknowledged event;
- transport selection is immutable and never enables legacy and worker delivery
  simultaneously.

Duplicate posts in the post-success/ack-crash window are an explicitly allowed model
outcome; message loss is not.

The design model is implemented in
`verification/slack_worker_delivery/SlackWorkerDelivery.tla`. TLC exhaustively checks
two workers, a Slack session and an unauthorized ordinary session, two ordered events,
two lease generations, capability rotation, expiry, takeover, post, ack, and terminal
ordering. The normal model covers 10,102 generated / 3,458 distinct states at depth 18.
Its mutation suite rejects thirteen broken variants covering transport overlap, binding
and ownership guards, session/action/generation/version authorization, stale post/ack,
cursor skip/rollback, post-before-ack, and early terminalization.

Settings-backed Slack identity resolution is modeled independently in
`verification/slack_worker_delivery/SlackMemberIdentity.tla`. It separates Bot member
admission from principal resolution and checks self-owned challenge creation, member
selection by Slack-side proof rather than browser input, uniqueness of a verified
workspace/member mapping, exact workspace matching, and preservation of the resolved
principal's session authorization. The normal model covers 43,013 generated / 8,463
distinct states at depth 16. Eight mutations prove
that foreign settings writes, proof bypass, duplicate identity ownership, unverified or
ambiguous resolution, workspace omission, allowlist bypass, and session-authorization
bypass are rejected.

The initial no-challenge custom-token path is modeled in
`verification/slack_worker_delivery/SlackCustomIdentityTrust.tla`. It treats the user
settings entry as `manual_custom` while proving that the trust cannot cross a custom
connection, workspace, managed connection, settings owner, or session-authorization
boundary. The normal model covers 541 generated / 189 distinct states at depth 6. Six
mutations cover foreign settings writes, owner overwrite, cross-connection,
cross-workspace, managed-connection reuse, and session-authorization bypass.

Existing-session attachment and inbound send are modeled separately in
`verification/slack_worker_delivery/SlackSessionAttachment.tla`. It checks allowed and
denied actors, authorized/foreign/stopped sessions, two threads, detach/reattach
generations, two workers, event deduplication, and one-time send capability use. The
normal model covers 33,253 generated / 13,400 distinct states at depth 12. Eleven
mutations prove that unauthorized/inactive/overwriting attach, unauthorized or duplicate
event issue, wrong session/thread, stale generation, stopped-session send, and capability
replay are rejected.

### Preview QA and E2E

Add an E2E scenario under `/e2e` that starts a real ACP session from a synthetic Slack
event, observes its response at a controllable Slack API stub, restarts or replaces the
worker between post and ack in a fault-injection variant, and verifies cursor recovery.
The Slack API base URL must be configurable for worker tests and default to the real
Slack endpoint in production.

Run the repository's `preview` and `qa` skills after implementation, including the new
scenario in the preview environment. Also run the existing SlackBot state-machine,
shared-routing, session lifecycle, and secret-confidentiality coverage.

## Acceptance criteria

- A SlackBot-created session has the same runtime settings and processes as a session
  created from the UI/API, apart from ordinary non-secret tags.
- No Slack credential is delivered to a session runtime.
- Replies from local, stock/pool, native/direct, and remote-ESM sessions use the same
  worker relay path.
- A worker restart or transient API/Slack failure does not lose an acknowledged-order
  agent message.
- Multiple worker replicas do not concurrently own one session delivery generation.
- A Slack worker compromise does not grant access to non-Slack sessions or to a Slack
  session that the API has not assigned to that worker with a live capability.
- An authorized Slack user can explicitly attach one live session to one Slack thread;
  subsequent messages reach that session exactly once per Slack event ID, while another
  user, thread, session, or attachment generation cannot reuse the authority.
- A manually registered custom-token identity remains isolated to its exact custom
  connection/workspace/member and cannot satisfy the DM verification required by
  `personal_features_enabled`.
- A user-scoped Bot with `personal_features_enabled=true`, and the managed Bot's
  personal home channel, cannot attach, create, or send until a single-use code has
  been consumed by an authenticated DM event from the exact workspace/member pair.
  The browser never supplies that member ID. Bots with the flag disabled retain the owner/scope and
  `allowed_user_ids` checks without requiring a challenge.
- During migration, exactly one of legacy acp-posts and worker relay is selected for a
  session.
