---- MODULE SandboxDomainPublication ----
EXTENDS Integers

CONSTANT EnforceFence
NoPending == [generation |-> -1, owner |-> -1, revision |-> -1]

VARIABLES live, generation, owner, revision, published, pending, committedWithFence

Vars == <<live, generation, owner, revision, published, pending, committedWithFence>>

Init ==
    /\ live = TRUE
    /\ generation = 0
    /\ owner = 0
    /\ revision = 0
    /\ published = -1
    /\ pending = NoPending
    /\ committedWithFence = TRUE

Stage ==
    /\ live
    /\ pending = NoPending
    /\ pending' = [generation |-> generation, owner |-> owner, revision |-> revision]
    /\ UNCHANGED <<live, generation, owner, revision, published, committedWithFence>>

Matches == /\ live
           /\ pending.generation = generation
           /\ pending.owner = owner
           /\ pending.revision = revision

Publish ==
    /\ pending # NoPending
    /\ live
    /\ revision < 3
    /\ ~EnforceFence \/ Matches
    /\ published' = pending.generation
    /\ revision' = revision + 1
    /\ pending' = NoPending
    /\ committedWithFence' = Matches
    /\ UNCHANGED <<live, generation, owner>>

Discard ==
    /\ pending # NoPending
    /\ pending' = NoPending
    /\ UNCHANGED <<live, generation, owner, revision, published, committedWithFence>>

Transfer ==
    /\ live
    /\ revision < 3
    /\ owner' = 1 - owner
    /\ revision' = revision + 1
    /\ UNCHANGED <<live, generation, published, pending, committedWithFence>>

Delete ==
    /\ live
    /\ live' = FALSE
    /\ published' = -1
    /\ UNCHANGED <<generation, owner, revision, pending, committedWithFence>>

Recreate ==
    /\ ~live
    /\ generation = 0
    /\ live' = TRUE
    /\ generation' = 1
    /\ revision' = 0
    /\ owner' = 0
    /\ UNCHANGED <<published, pending, committedWithFence>>

Spec == Init /\ [][Stage \/ Publish \/ Discard \/ Transfer \/ Delete \/ Recreate]_Vars

DeletedIsHidden == ~live => published = -1
PublishedBelongsToGeneration == published # -1 => live /\ published = generation
PublicationWasFenced == committedWithFence
====
