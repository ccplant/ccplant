---------------- MODULE ProvisioningLifecycleCoordination ----------------
EXTENDS Naturals

CONSTANT Broken
Pods == {1, 2}
RequestStates == {"pending", "claimed", "provisioning", "ready", "error"}
ProvisionerStates == {"idle", "starting", "ready", "exited", "reported", "paused"}
SessionStates == {"starting", "active", "suspending", "suspended", "resuming", "terminating", "terminated", "error"}

VARIABLES requestState, requestGeneration, requestOwner,
          provisionerState, provisionerGeneration, processLive, probed,
          exitGeneration, sessionState, appliedGeneration,
          staleApplied, earlyReady, undrainedStart, terminalRevived

vars == <<requestState, requestGeneration, requestOwner,
          provisionerState, provisionerGeneration, processLive, probed,
          exitGeneration, sessionState, appliedGeneration,
          staleApplied, earlyReady, undrainedStart, terminalRevived>>

Init ==
    /\ requestState = "pending" /\ requestGeneration = 1 /\ requestOwner = 0
    /\ provisionerState = "idle" /\ provisionerGeneration = 0
    /\ processLive = FALSE /\ probed = FALSE /\ exitGeneration = 0
    /\ sessionState = "starting" /\ appliedGeneration = 0
    /\ staleApplied = FALSE /\ earlyReady = FALSE /\ undrainedStart = FALSE
    /\ terminalRevived = FALSE

Claim(p) ==
    /\ requestState = "pending"
    /\ requestState' = "claimed" /\ requestOwner' = p
    /\ UNCHANGED <<requestGeneration, provisionerState, provisionerGeneration,
                    processLive, probed, exitGeneration, sessionState,
                    appliedGeneration, staleApplied, earlyReady,
                    undrainedStart, terminalRevived>>

BeginProvision(p, g) ==
    /\ requestOwner = p /\ (requestGeneration = g \/ Broken = "generation-install")
    /\ requestState \in {"claimed", "provisioning"}
    /\ (exitGeneration = 0 \/ Broken = "undrained-restart")
    /\ (provisionerState \in {"idle", "reported", "paused"} \/ Broken = "undrained-restart")
    /\ requestState' = "provisioning"
    /\ provisionerState' = "starting" /\ provisionerGeneration' = g
    /\ processLive' = TRUE /\ probed' = FALSE
    /\ undrainedStart' = (undrainedStart \/ exitGeneration # 0)
    /\ UNCHANGED <<requestGeneration, requestOwner, exitGeneration,
                    sessionState, appliedGeneration, staleApplied, earlyReady,
                    terminalRevived>>

Probe(g) ==
    /\ provisionerState = "starting" /\ provisionerGeneration = g /\ processLive
    /\ probed' = TRUE
    /\ UNCHANGED <<requestState, requestGeneration, requestOwner,
                    provisionerState, provisionerGeneration, processLive,
                    exitGeneration, sessionState, appliedGeneration,
                    staleApplied, earlyReady, undrainedStart, terminalRevived>>

PublishReady(p, g) ==
    /\ requestOwner = p /\ requestGeneration = g
    /\ provisionerGeneration = g /\ provisionerState = "starting"
    /\ ((processLive /\ probed) \/ Broken = "early-ready")
    /\ requestState' = "ready" /\ provisionerState' = "ready"
    /\ earlyReady' = (earlyReady \/ ~(processLive /\ probed))
    /\ UNCHANGED <<requestGeneration, requestOwner, provisionerGeneration,
                    processLive, probed, exitGeneration, sessionState,
                    appliedGeneration, staleApplied, undrainedStart,
                    terminalRevived>>

ProjectReady(g) ==
    /\ requestState = "ready"
    /\ (g = requestGeneration \/ Broken = "stale-completion")
    /\ (sessionState # "terminated" \/ Broken = "terminal-revival")
    /\ sessionState' = "active" /\ appliedGeneration' = g
    /\ staleApplied' = (staleApplied \/ g # requestGeneration)
    /\ terminalRevived' = (terminalRevived \/ sessionState = "terminated")
    /\ UNCHANGED <<requestState, requestGeneration, requestOwner,
                    provisionerState, provisionerGeneration, processLive,
                    probed, exitGeneration, earlyReady, undrainedStart>>

ProcessExit(g) ==
    /\ processLive /\ provisionerGeneration = g
    /\ processLive' = FALSE /\ provisionerState' = "exited"
    /\ exitGeneration' = g
    /\ UNCHANGED <<requestState, requestGeneration, requestOwner,
                    provisionerGeneration, probed, sessionState,
                    appliedGeneration, staleApplied, earlyReady,
                    undrainedStart, terminalRevived>>

ReportExit(g) ==
    /\ provisionerState = "exited" /\ exitGeneration = g
    /\ provisionerState' = "reported" /\ exitGeneration' = 0
    /\ UNCHANGED <<requestState, requestGeneration, requestOwner,
                    provisionerGeneration, processLive, probed, sessionState,
                    appliedGeneration, staleApplied, earlyReady,
                    undrainedStart, terminalRevived>>

Suspend ==
    /\ sessionState = "active"
    /\ sessionState' = "suspending"
    /\ UNCHANGED <<requestState, requestGeneration, requestOwner,
                    provisionerState, provisionerGeneration, processLive,
                    probed, exitGeneration, appliedGeneration, staleApplied,
                    earlyReady, undrainedStart, terminalRevived>>

FinishSuspend ==
    /\ sessionState = "suspending" /\ ~processLive /\ exitGeneration = 0
    /\ sessionState' = "suspended" /\ provisionerState' = "paused"
    /\ UNCHANGED <<requestState, requestGeneration, requestOwner,
                    provisionerGeneration, processLive, probed, exitGeneration,
                    appliedGeneration, staleApplied, earlyReady,
                    undrainedStart, terminalRevived>>

Replace(p) ==
    /\ requestState = "ready" /\ requestOwner # p /\ requestGeneration < 2
    /\ requestState' = "pending" /\ requestGeneration' = requestGeneration + 1
    /\ requestOwner' = 0 /\ sessionState' = "resuming"
    /\ UNCHANGED <<provisionerState, provisionerGeneration, processLive,
                    probed, exitGeneration, appliedGeneration, staleApplied,
                    earlyReady, undrainedStart, terminalRevived>>

Terminate ==
    /\ sessionState # "terminated"
    /\ sessionState' = "terminated"
    /\ UNCHANGED <<requestState, requestGeneration, requestOwner,
                    provisionerState, provisionerGeneration, processLive,
                    probed, exitGeneration, appliedGeneration, staleApplied,
                    earlyReady, undrainedStart, terminalRevived>>

Next ==
    \/ \E p \in Pods: Claim(p) \/ Replace(p)
    \/ \E p \in Pods, g \in 1..2: BeginProvision(p, g) \/ PublishReady(p, g)
    \/ \E g \in 1..2: Probe(g) \/ ProjectReady(g) \/ ProcessExit(g) \/ ReportExit(g)
    \/ Suspend \/ FinishSuspend \/ Terminate

Spec == Init /\ [][Next]_vars

OwnerGenerationAligned == requestState \in {"provisioning", "ready"} =>
    requestOwner \in Pods /\ provisionerGeneration = requestGeneration
ReadyRequiresLiveProbe == ~earlyReady
StaleCompletionRejected == ~staleApplied
ExitDrainedBeforeRestart == ~undrainedStart
TerminalSessionIsFinal == ~terminalRevived
SingleGenerationWorker == provisionerGeneration <= requestGeneration
=============================================================================
