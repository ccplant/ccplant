# Webhook configuration state machine

This model covers the ordering between `active`/`paused` updates and webhook
deliveries. `webhookOperationGate` maps to `RequestPause`/`CommitPause` and
`BeginDelivery`/`FinishDelivery`; the receiver status guards map to
`BeginDelivery` and `IgnorePausedDelivery`.

The checked safety contract is that a completed pause drains deliveries admitted
under the old active configuration, a paused webhook cannot create a session,
and a waiting exclusive update prevents a later delivery from overtaking it.
