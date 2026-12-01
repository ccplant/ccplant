---------------------- MODULE SessionRouteConvergence ----------------------
EXTENDS Naturals, FiniteSets

CONSTANT Broken
Replicas == {"replica-a", "replica-b"}
Statuses == {"active", "suspending", "suspended", "resuming", "terminating", "terminated"}
Terminal == "terminated"
Max2(a, b) == IF a > b THEN a ELSE b

StatusAt(t) == CASE t = 1 -> "active"
                    [] t = 2 -> "suspending"
                    [] t = 3 -> "suspended"
                    [] t = 4 -> "resuming"
                    [] t = 5 -> "active"
                    [] t = 6 -> "terminating"
                    [] OTHER -> "terminated"
Event(t) == [status |-> StatusAt(t), stamp |-> t]

VARIABLES sourceStamp, sourceStatus, history,
          redisStamp, redisStatus, redisMax,
          replicaStamp, replicaStatus, replicaMax,
          routeExists, routeStamp, routeStatus, routeMax,
          sseStamp, sseStatus, sseMax, runtimeReady, prematureReady, deleted,
          workload, resumeCreated, allocationExists

vars == <<sourceStamp, sourceStatus, history,
          redisStamp, redisStatus, redisMax,
          replicaStamp, replicaStatus, replicaMax,
          routeExists, routeStamp, routeStatus, routeMax,
          sseStamp, sseStatus, sseMax, runtimeReady, prematureReady, deleted,
          workload, resumeCreated, allocationExists>>

Init ==
    /\ sourceStamp = 1 /\ sourceStatus = "active" /\ history = {Event(1)}
    /\ redisStamp = 0 /\ redisStatus = "active" /\ redisMax = 0
    /\ replicaStamp = [r \in Replicas |-> 0]
    /\ replicaStatus = [r \in Replicas |-> "active"]
    /\ replicaMax = [r \in Replicas |-> 0]
    /\ routeExists = TRUE /\ routeStamp = 1 /\ routeStatus = "active" /\ routeMax = 1
    /\ sseStamp = 1 /\ sseStatus = "active" /\ sseMax = 1
    /\ runtimeReady = TRUE /\ prematureReady = FALSE /\ deleted = FALSE
    /\ workload = "present" /\ resumeCreated = TRUE /\ allocationExists = TRUE

AdvanceSource ==
    /\ sourceStamp < 7
    /\ (sourceStamp # 3 \/ resumeCreated \/ Broken = "resume_race")
    /\ (sourceStamp # 4 \/ resumeCreated)
    /\ sourceStamp' = sourceStamp + 1
    /\ sourceStatus' = StatusAt(sourceStamp')
    /\ history' = history \cup {Event(sourceStamp')}
    /\ runtimeReady' = IF sourceStamp' = 4 THEN FALSE
                       ELSE IF sourceStamp' = 5 THEN TRUE ELSE runtimeReady
    /\ workload' = IF sourceStamp' = 3 THEN "deleting" ELSE workload
    /\ resumeCreated' = IF sourceStamp' = 3 THEN FALSE ELSE resumeCreated
    /\ UNCHANGED <<redisStamp, redisStatus, redisMax, replicaStamp, replicaStatus,
                     replicaMax, routeExists, routeStamp, routeStatus, routeMax,
                     sseStamp, sseStatus, sseMax, prematureReady, deleted, allocationExists>>

DeleteSuspendedWorkload ==
    /\ sourceStatus = "suspended" /\ workload = "deleting"
    /\ workload' = "missing"
    /\ UNCHANGED <<sourceStamp, sourceStatus, history, redisStamp, redisStatus, redisMax,
                     replicaStamp, replicaStatus, replicaMax, routeExists, routeStamp,
                     routeStatus, routeMax, sseStamp, sseStatus, sseMax, runtimeReady,
                     prematureReady, deleted, resumeCreated, allocationExists>>

RecreateSuspendedWorkload ==
    /\ sourceStatus = "suspended" /\ workload = "missing"
    /\ workload' = "present" /\ resumeCreated' = TRUE
    /\ UNCHANGED <<sourceStamp, sourceStatus, history, redisStamp, redisStatus, redisMax,
                     replicaStamp, replicaStatus, replicaMax, routeExists, routeStamp,
                     routeStatus, routeMax, sseStamp, sseStatus, sseMax, runtimeReady,
                     prematureReady, deleted, allocationExists>>

DeliverRedis(e) ==
    LET accepted == e.stamp > redisStamp \/ Broken = "stale_session"
    IN /\ redisStamp' = IF accepted THEN e.stamp ELSE redisStamp
       /\ redisStatus' = IF accepted THEN e.status ELSE redisStatus
       /\ redisMax' = Max2(redisMax, e.stamp)
       /\ UNCHANGED <<sourceStamp, sourceStatus, history, replicaStamp, replicaStatus,
                        replicaMax, routeExists, routeStamp, routeStatus, routeMax,
                        sseStamp, sseStatus, sseMax, runtimeReady, prematureReady, deleted,
                        workload, resumeCreated, allocationExists>>

DeliverReplica(r, e) ==
    LET accepted == e.stamp > replicaStamp[r] \/ Broken = "stale_session"
    IN /\ replicaStamp' = [replicaStamp EXCEPT ![r] = IF accepted THEN e.stamp ELSE @]
       /\ replicaStatus' = [replicaStatus EXCEPT ![r] = IF accepted THEN e.status ELSE @]
       /\ replicaMax' = [replicaMax EXCEPT ![r] = Max2(@, e.stamp)]
       /\ UNCHANGED <<sourceStamp, sourceStatus, history, redisStamp, redisStatus,
                        redisMax, routeExists, routeStamp, routeStatus, routeMax,
                        sseStamp, sseStatus, sseMax, runtimeReady, prematureReady, deleted,
                        workload, resumeCreated, allocationExists>>

RouteAccepts(e) ==
    /\ routeExists = TRUE
    /\ (e.stamp > routeStamp \/ Broken = "stale_route")
    /\ (routeStatus # Terminal \/ Broken = "resurrect")
    /\ (e.status # "active" \/ runtimeReady \/ Broken = "early_ready")

DeliverRoute(e) ==
    /\ RouteAccepts(e)
    /\ routeStamp' = e.stamp /\ routeStatus' = e.status
    /\ routeMax' = Max2(routeMax, e.stamp)
    /\ prematureReady' = prematureReady \/ (e.status = "active" /\ ~runtimeReady)
    /\ UNCHANGED <<sourceStamp, sourceStatus, history, redisStamp, redisStatus,
                     redisMax, replicaStamp, replicaStatus, replicaMax, routeExists,
                     sseStamp, sseStatus, sseMax, runtimeReady, deleted,
                     workload, resumeCreated, allocationExists>>

EarlyReady ==
    /\ Broken = "early_ready" /\ sourceStamp = 4 /\ routeExists = TRUE
    /\ routeStamp' = 5 /\ routeStatus' = "active" /\ routeMax' = 5
    /\ prematureReady' = TRUE
    /\ UNCHANGED <<sourceStamp, sourceStatus, history, redisStamp, redisStatus,
                     redisMax, replicaStamp, replicaStatus, replicaMax, routeExists,
                     sseStamp, sseStatus, sseMax, runtimeReady, deleted,
                     workload, resumeCreated, allocationExists>>

DeliverSSE(e) ==
    LET accepted == (e.stamp > sseStamp /\ sseStatus # Terminal) \/ Broken = "stale_sse"
    IN /\ sseStamp' = IF accepted THEN e.stamp ELSE sseStamp
       /\ sseStatus' = IF accepted THEN e.status ELSE sseStatus
       /\ sseMax' = Max2(sseMax, e.stamp)
       /\ UNCHANGED <<sourceStamp, sourceStatus, history, redisStamp, redisStatus,
                        redisMax, replicaStamp, replicaStatus, replicaMax, routeExists,
                        routeStamp, routeStatus, routeMax, runtimeReady, prematureReady, deleted,
                        workload, resumeCreated, allocationExists>>

DeleteRoute ==
    /\ routeExists = TRUE /\ sourceStatus = Terminal /\ routeStatus = Terminal
    /\ routeExists' = FALSE /\ deleted' = TRUE
    /\ UNCHANGED <<sourceStamp, sourceStatus, history, redisStamp, redisStatus,
                     redisMax, replicaStamp, replicaStatus, replicaMax, routeStamp,
                     routeStatus, routeMax, sseStamp, sseStatus, sseMax, runtimeReady,
                     prematureReady, workload, resumeCreated, allocationExists>>

ResurrectRoute ==
    /\ Broken = "resurrect" /\ deleted = TRUE
    /\ routeExists' = TRUE /\ routeStatus' = "active" /\ routeStamp' = 8
    /\ routeMax' = 8
    /\ UNCHANGED <<sourceStamp, sourceStatus, history, redisStamp, redisStatus,
                     redisMax, replicaStamp, replicaStatus, replicaMax, sseStamp,
                     sseStatus, sseMax, runtimeReady, prematureReady, deleted,
                     workload, resumeCreated, allocationExists>>

Settle ==
    /\ sourceStatus = Terminal /\ Broken # "drop_final"
    /\ redisStamp' = sourceStamp /\ redisStatus' = Terminal /\ redisMax' = sourceStamp
    /\ replicaStamp' = [r \in Replicas |-> sourceStamp]
    /\ replicaStatus' = [r \in Replicas |-> Terminal]
    /\ replicaMax' = [r \in Replicas |-> sourceStamp]
    /\ routeExists' = FALSE /\ routeStamp' = sourceStamp /\ routeStatus' = Terminal
    /\ routeMax' = sourceStamp /\ deleted' = TRUE
    /\ sseStamp' = sourceStamp /\ sseStatus' = Terminal /\ sseMax' = sourceStamp
    /\ allocationExists' = IF Broken = "leak_allocation" THEN allocationExists ELSE FALSE
    /\ UNCHANGED <<sourceStamp, sourceStatus, history, runtimeReady, prematureReady,
                     workload, resumeCreated>>

Next ==
    \/ AdvanceSource
    \/ DeleteSuspendedWorkload \/ RecreateSuspendedWorkload
    \/ \E e \in history: DeliverRedis(e)
    \/ \E r \in Replicas, e \in history: DeliverReplica(r, e)
    \/ \E e \in history: DeliverRoute(e)
    \/ \E e \in history: DeliverSSE(e) \/ EarlyReady
    \/ DeleteRoute \/ ResurrectRoute \/ Settle

Spec == Init /\ [][Next]_vars /\ WF_vars(Settle)

SessionTimestampOrdered ==
    /\ redisStamp = redisMax
    /\ \A r \in Replicas: replicaStamp[r] = replicaMax[r]
RouteTimestampOrdered == routeStamp = routeMax
SSETimestampOrdered == sseStamp = sseMax
RuntimeConfirmsReadiness == ~prematureReady
ResumeHasWorkload == sourceStatus # "resuming" \/ (resumeCreated /\ workload = "present")
NoTerminalResurrection == deleted => ~routeExists
OnlyCanonicalStatuses ==
    /\ sourceStatus \in Statuses /\ redisStatus \in Statuses
    /\ routeStatus \in Statuses /\ sseStatus \in Statuses
    /\ \A r \in Replicas: replicaStatus[r] \in Statuses
EventuallyConverges == sourceStatus = Terminal ~>
    (redisStatus = Terminal /\ (\A r \in Replicas: replicaStatus[r] = Terminal)
     /\ ~routeExists /\ sseStatus = Terminal /\ ~allocationExists)
=============================================================================
