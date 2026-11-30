------------------------------- MODULE Storage -------------------------------
EXTENDS Integers
CONSTANT Mutation
VARIABLES state, resourceExists, revision, isAttached, writeOpen, deleteRevision
vars == <<state, resourceExists, revision, isAttached, writeOpen, deleteRevision>>

Init == /\ state = "pending" /\ resourceExists = TRUE /\ revision = 0
        /\ isAttached = FALSE /\ writeOpen = FALSE /\ deleteRevision = -1

Ready == /\ resourceExists /\ state = "pending"
         /\ state' = "ready" /\ revision' = revision + 1
         /\ UNCHANGED <<resourceExists, isAttached, writeOpen, deleteRevision>>
Fail == /\ resourceExists /\ state = "pending"
        /\ state' = "error" /\ revision' = revision + 1
        /\ UNCHANGED <<resourceExists, isAttached, writeOpen, deleteRevision>>
Attach == /\ resourceExists /\ (~(state = "ready") => Mutation = "attach-nonready")
          /\ isAttached' = TRUE
          /\ UNCHANGED <<state, resourceExists, revision, writeOpen, deleteRevision>>
BeginWrite == /\ resourceExists /\ (~(state = "ready") => Mutation = "write-after-delete")
              /\ writeOpen' = TRUE
              /\ UNCHANGED <<state, resourceExists, revision, isAttached, deleteRevision>>
CommitWrite == /\ writeOpen /\ revision < 3
               /\ (state = "ready" \/ Mutation = "stale-write")
               /\ revision' = revision + 1 /\ writeOpen' = FALSE
               /\ UNCHANGED <<state, resourceExists, isAttached, deleteRevision>>
BeginDelete == /\ resourceExists /\ state # "deleting"
               /\ state' = IF Mutation = "unversioned-delete" THEN state ELSE "deleting"
               /\ revision' = IF Mutation = "unversioned-delete" THEN revision ELSE revision + 1
               /\ deleteRevision' = revision'
               /\ writeOpen' = IF Mutation = "stale-write" THEN writeOpen ELSE FALSE
               /\ isAttached' = FALSE
               /\ UNCHANGED resourceExists
Remove == /\ resourceExists /\ state = "deleting"
          /\ resourceExists' = FALSE /\ isAttached' = FALSE /\ writeOpen' = FALSE
          /\ UNCHANGED <<state, revision, deleteRevision>>
LateUpdate == /\ ~resourceExists /\ Mutation = "resurrect"
              /\ resourceExists' = TRUE /\ state' = "ready" /\ revision' = revision + 1
              /\ UNCHANGED <<isAttached, writeOpen, deleteRevision>>

Next == Ready \/ Fail \/ Attach \/ BeginWrite \/ CommitWrite \/ BeginDelete \/ Remove \/ LateUpdate
Spec == Init /\ [][Next]_vars
AttachOnlyReady == isAttached => resourceExists /\ state = "ready"
WriteOnlyReady == writeOpen => resourceExists /\ state = "ready"
DeleteFencesUpdates == deleteRevision >= 0 => ~resourceExists \/ state = "deleting"
NoResurrection == ~resourceExists => state = "deleting"
=============================================================================
