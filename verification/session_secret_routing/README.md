# XSM-06 Secret-authorized session routing

This composed model joins SM-04 session lifecycle, SM-05 public-route
ownership, and SM-11 settings-secret authorization at the persisted
`SessionRoute` capability. It models launch, profile edits, runtime readiness,
suspend, replacement/resume, deletion, list, and value retrieval.

The implementation linearization points are:

- route create/update/delete with Kubernetes `resourceVersion` in
  `KubernetesSessionRouteRepository.Save` and `Delete`;
- launch-time `SettingsName` / `AuthorizedSecretIDs` construction in the
  allocator, pooled server path, and provisioner completion;
- token hash, generation, direct-runtime transport, live route status, scope,
  and selected-ID gates in `SessionSecretController.authorizedSettingsSecrets`;
- response mapping in `ListAuthorized`, which emits ID/name/key metadata but
  never values, and `GetAuthorized`, which is the sole authorized value read.

## Invariants and mutations

`RouteHasSingleOwner`, `CapabilityIsLaunchSnapshot`, `NoInactiveDisclosure`,
`MetadataIsWriteOnly`, `NoResurrection`, and `AuthorizedDisclosure` cover the
composed boundary. `verify.sh` checks the good model and seven realistic broken
variants: omitted token fence, omitted generation fence, suspended/terminating
access, stale replacement capability, request-driven capability expansion,
value-bearing list responses, and post-delete resurrection. It then runs the
linked controller/repository/service tests with the race detector.

Run from the repository root:

```sh
verification/session_secret_routing/verify.sh
```

The finite model uses two generations, two runtime tokens, two settings
scopes, two Secrets, and launch/replacement owners. It does not prove
Kubernetes RBAC, encryption at rest, host isolation, or memory erasure.
