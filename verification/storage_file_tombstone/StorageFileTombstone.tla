------------------------ MODULE StorageFileTombstone ------------------------
EXTENDS Integers

CONSTANT Mutation
VARIABLES state, value, revision, maxRevision, tombstoneSeen,
          op1, base1, op2, base2, staleCommitted

vars == <<state, value, revision, maxRevision, tombstoneSeen,
          op1, base1, op2, base2, staleCommitted>>

None == "none"

Init == /\ state = "present"
        /\ value = "initial"
        /\ revision = 1
        /\ maxRevision = 1
        /\ tombstoneSeen = FALSE
        /\ op1 = None /\ base1 = 0
        /\ op2 = None /\ base2 = 0
        /\ staleCommitted = FALSE

CanBegin(op) == op = "delete" \/ state # "deleted" \/ Mutation = "resurrect"

Begin1(op) == /\ op1 = None /\ CanBegin(op)
              /\ op1' = op /\ base1' = revision
              /\ UNCHANGED <<state, value, revision, maxRevision, tombstoneSeen,
                              op2, base2, staleCommitted>>

Begin2(op) == /\ op2 = None /\ CanBegin(op)
              /\ op2' = op /\ base2' = revision
              /\ UNCHANGED <<state, value, revision, maxRevision, tombstoneSeen,
                              op1, base1, staleCommitted>>

MutationAllowsStale(op) ==
    (Mutation = "stale-value" /\ op = "put") \/
    (Mutation = "stale-tombstone" /\ op = "delete")

Commit1 ==
  /\ op1 # None
  /\ (base1 = revision \/ MutationAllowsStale(op1))
  /\ state' = IF op1 = "delete" THEN "deleted" ELSE "present"
  /\ value' = IF op1 = "delete"
                 THEN IF Mutation = "keep-payload" THEN value ELSE None
                 ELSE "writer1"
  /\ revision' = IF Mutation = "reuse-revision" THEN revision ELSE revision + 1
  /\ maxRevision' = maxRevision + 1
  /\ tombstoneSeen' = (tombstoneSeen \/ (op1 = "delete"))
  /\ staleCommitted' = (staleCommitted \/ (base1 # revision))
  /\ op1' = None /\ base1' = 0
  /\ UNCHANGED <<op2, base2>>

Commit2 ==
  /\ op2 # None
  /\ (base2 = revision \/ MutationAllowsStale(op2))
  /\ state' = IF op2 = "delete" THEN "deleted" ELSE "present"
  /\ value' = IF op2 = "delete"
                 THEN IF Mutation = "keep-payload" THEN value ELSE None
                 ELSE "writer2"
  /\ revision' = IF Mutation = "reuse-revision" THEN revision ELSE revision + 1
  /\ maxRevision' = maxRevision + 1
  /\ tombstoneSeen' = (tombstoneSeen \/ (op2 = "delete"))
  /\ staleCommitted' = (staleCommitted \/ (base2 # revision))
  /\ op2' = None /\ base2' = 0
  /\ UNCHANGED <<op1, base1>>

Next == Begin1("put") \/ Begin1("delete") \/
        Begin2("put") \/ Begin2("delete") \/ Commit1 \/ Commit2

Spec == Init /\ [][Next]_vars

TypeOK == /\ state \in {"present", "deleted"}
          /\ revision \in 1..5
          /\ op1 \in {None, "put", "delete"}
          /\ op2 \in {None, "put", "delete"}
RevisionMonotonic == revision = maxRevision
StaleRevisionRejected == ~staleCommitted
TombstoneTerminal == tombstoneSeen => state = "deleted"
TombstoneHasNoValue == state = "deleted" => value = None
RevisionBound == revision <= 4
=============================================================================
