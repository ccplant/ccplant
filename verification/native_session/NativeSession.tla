--------------------------- MODULE NativeSession ---------------------------
CONSTANT Mutation
VARIABLES phase, saved, proc, agent, request, claimed, fence, deleting, lateStart
vars == <<phase, saved, proc, agent, request, claimed, fence, deleting, lateStart>>

Init ==
  /\ phase = "absent" /\ saved = "absent"
  /\ proc = FALSE /\ agent = FALSE /\ request = FALSE
  /\ claimed = FALSE /\ fence = FALSE /\ deleting = FALSE /\ lateStart = FALSE

\* CreateSessionDirect publishes only after Start and its initial save.
Create ==
  /\ phase = "absent" /\ (~fence \/ Mutation = "late-create")
  /\ phase' = "creating"
  /\ saved' = IF Mutation = "early-publish" THEN "absent" ELSE "creating"
  /\ proc' = (Mutation # "early-publish") /\ request' = TRUE
  /\ lateStart' = fence
  /\ UNCHANGED <<agent, claimed, fence, deleting>>

StartPublishedProvisioner ==
  /\ Mutation = "early-publish" /\ phase \in {"creating", "terminating"} /\ ~proc
  /\ proc' = TRUE /\ lateStart' = deleting
  /\ UNCHANGED <<phase, saved, agent, request, claimed, fence, deleting>>

Claim ==
  /\ request /\ ~claimed /\ claimed' = TRUE
  /\ UNCHANGED <<phase, saved, proc, agent, request, fence, deleting, lateStart>>

\* The provisioner can hold a claim before deletion starts. Its later
\* agent exec acquires the same file lock used for the termination write.
StartAgent ==
  /\ proc /\ claimed /\ ~agent
  /\ request \/ (Mutation = "unfenced-exec" /\ deleting)
  /\ agent' = TRUE /\ lateStart' = (deleting \/ fence)
  /\ UNCHANGED <<phase, saved, proc, request, claimed, fence, deleting>>

Ready ==
  /\ request /\ agent /\ phase = "creating"
  /\ phase' = "running" /\ saved' = "running"
  /\ UNCHANGED <<proc, agent, request, claimed, fence, deleting, lateStart>>

\* BeginDelete also covers a DELETE delivered before a delayed create.
BeginDelete ==
  /\ ~fence /\ ~deleting
  /\ phase' = IF phase = "absent" THEN phase ELSE "terminating"
  /\ saved' = IF phase = "absent" \/ Mutation = "volatile-delete"
                 THEN saved ELSE "terminating"
  /\ request' = FALSE /\ deleting' = TRUE
  /\ fence' = (Mutation # "volatile-delete")
  /\ UNCHANGED <<proc, agent, claimed, lateStart>>

\* Process termination and filesystem removal are ordered.
Reap ==
  /\ deleting /\ (proc \/ agent)
  /\ proc' = FALSE /\ agent' = (agent /\ Mutation = "split-group")
  /\ UNCHANGED <<phase, saved, request, claimed, fence, deleting, lateStart>>

Finalize ==
  /\ deleting /\ ~proc /\ (~agent \/ Mutation = "split-group")
  /\ phase' = "absent" /\ saved' = "absent" /\ deleting' = FALSE
  /\ UNCHANGED <<proc, agent, request, fence, lateStart>>
  /\ claimed' = FALSE

Exit ==
  /\ proc /\ ~deleting
  /\ phase' = "error" /\ saved' = "absent"
  /\ proc' = FALSE /\ agent' = FALSE /\ request' = FALSE
  /\ UNCHANGED <<fence, deleting, lateStart>>
  /\ claimed' = FALSE

\* restoreSessions reattaches only a healthy running group. Cleanup on
\* restart is abstracted to its outcome, with process reaping assumed.
Restart ==
  /\ IF proc /\ agent /\ (saved = "running" \/
            (Mutation = "restore-terminal" /\ saved = "terminating"))
         /\ (~fence \/ Mutation = "restore-terminal")
     THEN /\ phase' = "running"
          /\ UNCHANGED <<saved, proc, agent>>
     ELSE /\ phase' = "absent" /\ saved' = "absent"
          /\ proc' = FALSE /\ agent' = FALSE
  /\ request' = FALSE /\ claimed' = FALSE /\ deleting' = FALSE
  /\ UNCHANGED <<fence, lateStart>>

Next == Create \/ StartPublishedProvisioner \/ Claim \/ StartAgent \/ Ready \/ BeginDelete \/ Reap \/ Finalize \/ Exit \/ Restart
Spec == Init /\ [][Next]_vars /\ WF_vars(Reap) /\ WF_vars(Finalize)

CanProxy == phase = "running" \/ (Mutation = "open-route" /\ phase = "terminating")
NoLateStart == ~lateStart
DurableDelete == deleting => fence /\ saved \in {"terminating", "absent"}
RouteFenced == CanProxy => ~fence /\ ~deleting /\ proc /\ agent /\ saved = "running"
Finalized == (phase = "absent" /\ ~deleting) => saved = "absent" /\ ~proc /\ ~agent /\ ~CanProxy
CleanupConverges == deleting ~> (phase = "absent" /\ saved = "absent" /\ ~proc /\ ~agent /\ ~CanProxy)
=============================================================================
