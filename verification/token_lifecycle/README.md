# SM-19 token lifecycle

`TokenLifecycle.tla` models the shared validity contract for named API tokens,
session-share bearer tokens, and signed execution tokens. `expires_at` is the
first invalid instant. Named API token deletion is serialized with admitted
authentication and reconciliation, so completion of revoke is a linearization
barrier and a deleted credential cannot be reinstalled from a stale snapshot.

Run `./verification/token_lifecycle/verify.sh`. The script checks the normal
model, rejects three implementation-shaped mutations, and runs the matching Go
boundary/concurrency tests.
