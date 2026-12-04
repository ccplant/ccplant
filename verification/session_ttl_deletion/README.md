# SM-27 session TTL deletion

`SessionTTLDeletion.tla` models the durable two-phase TTL queue. A reservation
first waits for `active`, then arms a deletion deadline. If that deadline finds
the session `running`, it returns to `awaiting_active`; the next `active`
observation arms a full new grace period.

Run `./verification/session_ttl_deletion/verify.sh`. The script checks the
normal model, rejects premature scheduling, deletion while running, and reuse
of an expired deadline after running, then runs the matching race-enabled Go
regressions.
