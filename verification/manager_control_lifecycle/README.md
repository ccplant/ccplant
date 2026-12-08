# Manager control lifecycle

This model separates the two outbound-only channels that share the tunnel implementation:

- Session data is admitted only through the connection keyed by the public session ID and targets `session.local`.
- Lifecycle commands are claimed by the registered manager and target its `esm.local` control API.

The model explores manager disconnect/reconnect, command claim, terminal result, and application to the public route. It checks that ordinary data never falls back through the manager, only the registered manager owns a command, an offline manager cannot finalize it, delete is applied only after a successful result, a deleted route cannot reappear, and a command has at most one terminal result.

## Composition with existing models

- `session_runner_allocation` supplies the fenced runner and generation that opens the direct runtime connection.
- `session_runner_lifecycle` prevents a retired runner from reclaiming work.
- `session_route` owns public status ordering and deletion fencing after the control result is applied.
- `native_session` proves durable local process teardown beneath a native manager command.
- `session_restart` owns checkpoint/restart/resume ordering inside the abstract `restart` operation.

Those models remain authoritative for their internal transitions. This model verifies the boundary between direct runtime traffic, durable manager work, and the public route; it does not duplicate Kubernetes or native process internals.

Run `verification/manager_control_lifecycle/verify.sh`. The script checks the valid model, rejects five realistic mutations, and runs the linked race-enabled Go regressions.
