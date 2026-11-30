# SM-18 User state machine

`User.tla` models the three persisted states and the authentication,
suspension, deactivation, restore preparation, and restore commit events.
Implementation correspondence:

- `User.Suspend` and the admin status controller implement `Suspend`;
- `User.Deactivate` and `active|suspended -> inactive` implement `Deactivate`;
- `AdminLocalUserController.TransitionStatus` authorizes `PrepareRestore`;
- `KubernetesLocalUserRepository.TransitionStatus` implements the
  resourceVersion-fenced `CommitRestore`;
- `SimpleAuthService.ValidateAPIKey` and the authentication use cases implement
  `Authenticate`.

The model checks known status vocabulary, active-only authentication,
admin-only restoration, `suspended` as the only restore source, and terminal
`inactive` state. The verifier also requires counterexamples for four realistic
mutations: removing the authentication guard, removing restore authorization,
allowing a wrong restore source, and committing a stale restore after
deactivation.

Run `verification/user/verify.sh` from the repository root.
