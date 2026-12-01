# Session route convergence

This model composes SM-04 session propagation with SM-05 route persistence and delivery. One lifecycle produces timestamped `active -> suspending -> suspended -> resuming -> active -> terminating -> terminated` events. Redis, two session replicas, the durable route, and an SSE consumer may observe those events in any order.

Implementation boundaries represented by the model:

- `KubernetesSession.SetStatus` and `SetStatusSilentAt` create and apply ordered session events; `RedisStatusRepository.SetStatus` is the shared compare-and-set.
- `KubernetesSessionManager.consumeStatusEvents` applies a Redis event before relaying it to local SSE subscribers.
- `KubernetesSessionRouteRepository.Save` combines timestamp comparison with the Kubernetes Secret resource-version precondition and cannot update a deleted key.
- `reconcileManagerSessionStatusesInner` and runtime probes only publish `active` after the direct runtime responds.
- `SessionController.deliverRemoteStatusEventLocal` fences reordered, duplicate, and post-`terminated` route events before SSE delivery.
- `KubernetesSessionManager.EnsureSessionWorkload` waits for the suspended workload UID to disappear before clearing `suspended-at` and creating one replacement workload.
- route reconciliation eventually observes an idle runtime or missing workload and finalizes the durable route.
- queued terminal deletion removes the route and its runner allocation together.

Run `./verification/session_route_convergence/verify.sh --mutations`. Realistic mutations remove session, route, or SSE timestamp ordering, publish readiness early, accept resume while the old workload is still deleting, resurrect a deleted route, omit final delivery, or leak the terminal allocation; each must produce its named counterexample. The runner then executes the existing session propagation and route models and their linked Go regressions.

The model assumes timestamps produced by an owner are strictly increasing, eventual successful delivery/probing after the lifecycle becomes quiescent, and one public route lifetime. It does not prove clock synchronization between independent owners, Redis Pub/Sub durability, or unbounded replicas/events.
