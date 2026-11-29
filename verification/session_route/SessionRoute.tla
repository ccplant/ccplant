---------------------------- MODULE SessionRoute ----------------------------
EXTENDS Naturals, FiniteSets

CONSTANT Broken
Replicas == {1, 2}
Owners == {"manager-a/runtime-a", "manager-b/runtime-b"}
Statuses == {"starting", "running", "active", "suspended", "resuming", "terminating"}
Times == 1..4
VARIABLES owners, firstOwner, status, stamp, revision, snapshots, deleted, maxStamp, maxStampStatus,
          forwardedSuspended, settlement, runtimeObserved
vars == <<owners, firstOwner, status, stamp, revision, snapshots, deleted, maxStamp, maxStampStatus,
          forwardedSuspended, settlement, runtimeObserved>>

Init ==
    /\ owners = {}
    /\ firstOwner = ""
    /\ status = "starting"
    /\ stamp = 0
    /\ revision = 0
    /\ snapshots = [r \in Replicas |-> 0]
    /\ deleted = FALSE
    /\ maxStamp = 0
    /\ maxStampStatus = "starting"
    /\ forwardedSuspended = FALSE
    /\ settlement = "open"
    /\ runtimeObserved = FALSE

Create(owner) ==
    /\ ~deleted
    /\ settlement = "open"
    /\ owners = {} \/ Broken = "duplicate"
    /\ owners' = {owner}
    /\ firstOwner' = IF firstOwner = "" THEN owner ELSE firstOwner
    /\ revision' = 1
    /\ UNCHANGED <<status, stamp, snapshots, deleted, maxStamp, maxStampStatus,
                     forwardedSuspended, settlement, runtimeObserved>>

Read(r) ==
    /\ owners # {}
    /\ snapshots' = [snapshots EXCEPT ![r] = revision]
    /\ UNCHANGED <<owners, firstOwner, status, stamp, revision, deleted, maxStamp, maxStampStatus,
                     forwardedSuspended, settlement, runtimeObserved>>

Allowed(before, after) ==
    CASE before = "suspended" -> after \in {"resuming", "terminating"}
      [] before = "resuming" -> after \in {"suspended", "active", "running", "terminating"}
      [] before = "terminating" -> FALSE
      [] OTHER -> after \in {"running", "active", "suspended", "terminating"}

Write(r, nextStatus, nextStamp) ==
    /\ settlement = "open"
    /\ snapshots[r] # 0
    /\ revision < 5
    /\ IF Broken = "upsert" THEN TRUE ELSE owners # {} /\ snapshots[r] = revision
    /\ Allowed(status, nextStatus)
    /\ nextStamp > stamp \/ Broken = "clock"
    /\ owners' = IF owners = {} THEN {firstOwner} ELSE owners
    /\ status' = nextStatus
    /\ stamp' = nextStamp
    /\ maxStamp' = IF nextStamp > maxStamp THEN nextStamp ELSE maxStamp
    /\ maxStampStatus' = IF nextStamp > maxStamp THEN nextStatus ELSE maxStampStatus
    /\ revision' = revision + 1
    /\ runtimeObserved' = (nextStatus \in {"active", "running"})
    /\ UNCHANGED <<firstOwner, snapshots, deleted, forwardedSuspended, settlement>>

Delete ==
    /\ owners # {}
    /\ owners' = {}
    /\ deleted' = TRUE
    /\ UNCHANGED <<firstOwner, status, stamp, revision, snapshots, maxStamp, maxStampStatus,
                     forwardedSuspended, settlement, runtimeObserved>>

OrdinaryProxy ==
    /\ owners # {}
    /\ status # "resuming"
    /\ status # "suspended" \/ Broken = "forward"
    /\ forwardedSuspended' = (forwardedSuspended \/ status = "suspended")
    /\ UNCHANGED <<owners, firstOwner, status, stamp, revision, snapshots, deleted, maxStamp, maxStampStatus, settlement, runtimeObserved>>

\* A manager heartbeat can see the Pod before the agent can answer requests.
ManagerLiveSnapshot ==
    /\ settlement = "open"
    /\ owners # {}
    /\ status \in {"starting", "resuming"}
    /\ stamp < 4
    /\ IF Broken = "early" THEN
         /\ status' = "active"
         /\ stamp' = stamp + 1
         /\ maxStamp' = stamp'
         /\ maxStampStatus' = "active"
         /\ revision' = revision + 1
         /\ UNCHANGED <<owners, firstOwner, snapshots, deleted, forwardedSuspended, settlement, runtimeObserved>>
       ELSE UNCHANGED vars

\* After transitions stop, an orphan-grace-eligible probe can see either the
\* idle runtime or the manager's definitive workload-not-found response.
Settle(observation) ==
    /\ settlement = "open"
    /\ owners # {}
    /\ status \in {"starting", "running"}
    /\ stamp < 4
    /\ settlement' = observation
    /\ UNCHANGED <<owners, firstOwner, status, stamp, revision, snapshots, deleted,
                     maxStamp, maxStampStatus, forwardedSuspended, runtimeObserved>>

Observe ==
    /\ settlement # "open"
    /\ owners # {}
    /\ status \in {"starting", "running"}
    /\ Broken # "probe"
    /\ IF settlement = "gone" THEN Delete
       ELSE /\ status' = "active"
            /\ stamp' = stamp + 1
            /\ maxStamp' = stamp'
            /\ maxStampStatus' = "active"
            /\ runtimeObserved' = TRUE
            /\ revision' = revision + 1
            /\ UNCHANGED <<owners, firstOwner, snapshots, deleted, forwardedSuspended, settlement>>

Next ==
    \/ \E owner \in Owners: Create(owner)
    \/ \E r \in Replicas: Read(r)
    \/ \E r \in Replicas, s \in Statuses, t \in Times: Write(r, s, t)
    \/ Delete
    \/ OrdinaryProxy
    \/ ManagerLiveSnapshot
    \/ \E observation \in {"idle", "gone"}: Settle(observation)
    \/ Observe

Spec == Init /\ [][Next]_vars /\ WF_vars(Observe)
OneRoute == Cardinality(owners) <= 1 /\ (owners # {} => owners = {firstOwner})
NoResurrection == deleted => owners = {}
TimestampOrdered == stamp = maxStamp /\ status = maxStampStatus
NoSuspendedForward == ~forwardedSuspended
RuntimeConfirmsReadiness == (owners # {} /\ status \in {"active", "running"}) => runtimeObserved
Converges == /\ (settlement = "idle") ~> (status = "active" \/ owners = {})
             /\ (settlement = "gone") ~> (owners = {})
=============================================================================
