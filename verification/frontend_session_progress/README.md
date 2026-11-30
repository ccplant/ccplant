# SM-22 frontend session progress / SSE

The model follows one UI-owned session generation through creation, SSE connection,
and runtime status. `owner` and `generation` fence callbacks from a prior session or
connection. Creation success/failure and runtime error are terminal. Runtime events
must have a strictly newer timestamp, and a disconnected stream must pass through
`connecting` before it can become `connected` again.

`verify.sh` checks the valid model and proves that four realistic mutations are
detected: missing ownership fencing, mutable terminal creation, reconnect bypass,
and accepting an old timestamp.
