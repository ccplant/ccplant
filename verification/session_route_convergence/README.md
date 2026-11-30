# Session route convergence

This model composes SM-04 session propagation with SM-05 route persistence and delivery. One lifecycle produces timestamped `active -> suspending -> suspended -> resuming -> active -> terminating -> terminated` events. Redis, two session replicas, the durable route, and an SSE consumer may observe those events in any order.

Implementation boundaries represented by the model:

- `KubernetesSession.SetStatus` and `SetStatusSilentAt` create and apply ordered session events; `RedisStatusRepository.SetStatus` is the shared compare-and-set.
- `KubernetesSessionManager.consumeStatusEvents` applies a Redis event before relaying it to local SSE subscribers.
- `KubernetesSessionRouteRepository.Save` combines timestamp comparison with the Kubernetes Secret resource-version precondition and cannot update a deleted key.
- `reconcileManagerSessionStatusesInner` and runtime probes only publish `active` after the direct runtime responds.
- `SessionController.deliverRemoteStatusEventLocal` fences reordered, duplicate, and post-`terminated` route events before SSE delivery.
- route reconciliation eventually observes an idle runtime or missing workload and finalizes the durable route.

Run `./verification/session_route_convergence/verify.sh --mutations`. The normal model checks 49,112 distinct states. Six realistic mutations remove session, route, or SSE timestamp ordering, publish readiness early, resurrect a deleted route, or omit final delivery; each must produce its named counterexample. The runner then executes the existing session propagation and route models and their linked Go regressions.

The model assumes timestamps produced by an owner are strictly increasing, eventual successful delivery/probing after the lifecycle becomes quiescent, and one public route lifetime. It does not prove clock synchronization between independent owners, Redis Pub/Sub durability, or unbounded replicas/events.
