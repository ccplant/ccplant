---------------------------- MODULE RunnerAccess ----------------------------
EXTENDS Naturals, FiniteSets
CONSTANT Broken
VARIABLES phase, invalid, accepted
vars == <<phase,invalid,accepted>>
Guards == {"actor","operation","request","scope","manager","pool","runner",
           "registration","session","lease","generation","state","revision"}
Init == /\ phase = "ready" /\ invalid = {} /\ accepted = FALSE
Issue == /\ phase = "ready" /\ phase' = "issued"
         /\ UNCHANGED <<invalid,accepted>>
Change == /\ phase = "issued" /\ invalid = {}
          /\ \E guard \in Guards : invalid' = {guard}
          /\ UNCHANGED <<phase,accepted>>
Commit == /\ phase = "issued" /\ phase' = "done"
          /\ accepted' = (invalid \subseteq {Broken})
          /\ UNCHANGED invalid
Next == Issue \/ Change \/ Commit
Spec == Init /\ [][Next]_vars
Bound == accepted => (phase = "done" /\ invalid = {})
PermitCurrent == (phase = "done" /\ invalid = {}) => accepted
=============================================================================
