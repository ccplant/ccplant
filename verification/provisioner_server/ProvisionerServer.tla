--------------------------- MODULE ProvisionerServer ---------------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES status, id, runs, live, probed, exitPending, phase, published, locked
vars == <<status, id, runs, live, probed, exitPending, phase, published, locked>>

Init == /\ status = "pending"
        /\ id = 0 /\ runs = 0 /\ live = FALSE /\ probed = FALSE /\ exitPending = 0
        /\ phase = "idle" /\ published = 0 /\ locked = FALSE

(* claimProvisioning arbitrates mounted settings and pull. The restart handler
   holds lifecycleMu across pause and runProvision, and installs its ID in mu. *)
Begin ==
    /\ id < 3 /\ (~locked \/ Broken = "unlock")
    /\ (status \in {"pending", "paused", "error"}
       \/ (Broken = "unlock" /\ status = "provisioning" /\ locked))
    /\ (exitPending = 0 \/ Broken = "drain")
    /\ id' = IF locked THEN id ELSE id + 1
    /\ runs' = runs + 1 /\ locked' = TRUE
    /\ status' = "provisioning" /\ phase' = "setup"
    /\ live' = FALSE /\ probed' = FALSE /\ published' = id'
    /\ UNCHANGED exitPending

Start ==
    /\ status = "provisioning" /\ phase = "setup"
    /\ live' = TRUE /\ phase' = "wait-agentapi"
    /\ UNCHANGED <<status, id, runs, probed, exitPending, published, locked>>

Probe ==
    /\ live /\ status = "provisioning" /\ ~probed
    /\ probed' = TRUE
    /\ UNCHANGED <<status, id, runs, live, exitPending, phase, published, locked>>

Ready ==
    /\ status = "provisioning"
    /\ probed /\ (live \/ Broken = "early-ready")
    /\ status' = "ready" /\ phase' = "ready" /\ locked' = FALSE
    /\ UNCHANGED <<id, runs, live, probed, exitPending, published>>

(* Process exit is observed at recordAgentExit. Its status publication
   precedes the agentExited close, which pauseAgent must drain. *)
Exit ==
    /\ live /\ exitPending = 0
    /\ live' = FALSE /\ exitPending' = id
    /\ status' = IF status = "ready" THEN "error" ELSE status
    /\ UNCHANGED <<id, runs, probed, phase, published, locked>>

Report ==
    /\ exitPending # 0
    /\ published' = exitPending /\ exitPending' = 0
    /\ UNCHANGED <<status, id, runs, live, probed, phase, locked>>

Fail ==
    /\ status = "provisioning" /\ ~live
    /\ status' = "error" /\ locked' = FALSE
    /\ UNCHANGED <<id, runs, live, probed, exitPending, phase, published>>

Stop ==
    /\ status \in {"error", "ready"} /\ ~locked
    /\ status' = "stopping"
    /\ UNCHANGED <<id, runs, live, probed, exitPending, phase, published, locked>>

Stopped ==
    /\ status = "stopping" /\ ~live
    /\ (exitPending = 0 \/ Broken = "drain")
    /\ status' = "paused"
    /\ UNCHANGED <<id, runs, live, probed, exitPending, phase, published, locked>>

Next == Begin \/ Start \/ Probe \/ Ready \/ Exit \/ Report \/ Fail \/ Stop \/ Stopped
Spec == Init /\ [][Next]_vars
Exclusive == runs = id
CurrentGeneration == published = id
ReadyProcess == status = "ready" => live /\ probed /\ phase = "ready"
=============================================================================
