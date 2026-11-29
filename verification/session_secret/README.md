# Session secret state machine

This model covers the one-time values implemented by
`SessionSecretController.Create`, `Consume`, `ConsumeNext`, and `Reauthorize`.
Kubernetes Secret existence and annotations encode `authorized`, `consumed`,
`expired`, and `deleted`; a successful resource-version update is the consume
linearization point.

`AtMostOncePerAuthorization` requires disclosures not to exceed human grants,
`NoExpiredDisclosure` rejects expiry paths that return a value, and
`DeleteIsTerminal` prevents reauthorization from resurrecting a deleted Secret.
The verifier proves the normal model and requires counterexamples for removing
the consume CAS, disclosing on expiry, and reauthorizing after deletion. It also
runs the focused controller race tests.

Run `verification/session_secret/verify.sh` from the repository root.
