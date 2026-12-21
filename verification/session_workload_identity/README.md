# Session workload identity verification

Run `python3 verification/session_workload_identity/verify.py` with Python 3.10 or newer.

The finite model explores two policy revisions, one stock Pod, two competing users, a team, inherited resource-team grants, and mismatched profile names and owner scopes. It checks the authorization and revision guards at claim and publication, plus exclusive ownership and the prohibition on recycling a used runner. The normal model reaches 36 states. Each of the six independent mutations is required to produce a counterexample.

| Model transition | Production boundary |
| --- | --- |
| Claim | `runnerMatchesAllocation` and `ClaimNextAuthorized` in the runner store check the profile, Manager and revision, obtain current authorization from the Manager, and then perform the existing runner and allocation CAS operations. |
| Publish | `prepareClaimRoute` checks the route owner, runner identity and current Manager decision before saving routing metadata and returning settings to the runner. Heartbeat route repair skips WIF allocations. |
| Policy update | A new Manager configuration returns a different profile revision. Idle stock with old revisions is retired during reconciliation. The model treats each policy decision as a single observation of the Manager configuration. |
| Stop | Failed WIF claims move the runner to draining. Completed and expired claims follow existing runner retirement and recovery. |

This is a bounded state model. It abstracts HTTP, Manager rolling deployment and Kubernetes resource writes. The store regression test exercises the production claim guard and retirement using the versioned test store. The chart E2E exercises rendered account isolation, and the live E2E exercises the allocation path and inspects the selected Pod.
