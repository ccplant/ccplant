--------------------------- MODULE ACPLifecycle ---------------------------
EXTENDS Integers, Sequences, FiniteSets

CONSTANT Mutation
VARIABLES tool, plan, toolOwner, terminalSeen, planTerminalSeen, delivered,
          delayedTool, delayedPlan, foreignAccepted

vars == <<tool, plan, toolOwner, terminalSeen, planTerminalSeen, delivered,
          delayedTool, delayedPlan, foreignAccepted>>

ToolStates == {"absent", "running", "success", "error", "cancelled"}
PlanStates == {"pending", "in_progress", "completed", "cancelled"}
TerminalTool == {"success", "error", "cancelled"}
TerminalPlan == {"completed", "cancelled"}

Init == /\ tool = "absent"
        /\ plan = "pending"
        /\ toolOwner = "none"
        /\ terminalSeen = FALSE
        /\ planTerminalSeen = FALSE
        /\ delivered = <<>>
        /\ delayedTool = FALSE
        /\ delayedPlan = FALSE
        /\ foreignAccepted = FALSE

StartTool == /\ tool = "absent"
             /\ tool' = "running"
             /\ toolOwner' = "session-call"
             /\ delivered' = Append(delivered, "tool:running")
             /\ UNCHANGED <<plan, terminalSeen, planTerminalSeen, delayedTool, delayedPlan, foreignAccepted>>

FinishTool(status) ==
  /\ tool = "running" /\ status \in TerminalTool
  /\ tool' = status
  /\ terminalSeen' = TRUE
  /\ delivered' = Append(delivered, "tool:" \o status)
  /\ UNCHANGED <<plan, toolOwner, planTerminalSeen, delayedTool, delayedPlan, foreignAccepted>>

DelayRunning == /\ tool = "running" /\ ~delayedTool
                /\ delayedTool' = TRUE
                /\ UNCHANGED <<tool, plan, toolOwner, terminalSeen, planTerminalSeen, delivered,
                                delayedPlan, foreignAccepted>>

DeliverDelayedRunning ==
  /\ delayedTool
  /\ tool' = IF Mutation = "terminal-revival" THEN "running" ELSE tool
  /\ delivered' = IF Mutation = "duplicate-delivery"
                     THEN Append(delivered, "tool:running") ELSE delivered
  /\ delayedTool' = FALSE
  /\ UNCHANGED <<plan, toolOwner, terminalSeen, planTerminalSeen, delayedPlan, foreignAccepted>>

ForeignUpdate ==
  /\ toolOwner # "foreign-call"
  /\ foreignAccepted' = (Mutation = "foreign-owner")
  /\ UNCHANGED <<tool, plan, toolOwner, terminalSeen, planTerminalSeen, delivered,
                  delayedTool, delayedPlan>>

AdvancePlan(next) ==
  /\ ((plan = "pending" /\ next = "in_progress") \/
      (plan = "in_progress" /\ next \in TerminalPlan))
  /\ plan' = next
  /\ planTerminalSeen' = (planTerminalSeen \/ next \in TerminalPlan)
  /\ delivered' = Append(delivered, "plan:" \o next)
  /\ UNCHANGED <<tool, toolOwner, terminalSeen, delayedTool,
                  delayedPlan, foreignAccepted>>

DelayPlan == /\ plan = "in_progress" /\ ~delayedPlan
             /\ delayedPlan' = TRUE
             /\ UNCHANGED <<tool, plan, toolOwner, terminalSeen, planTerminalSeen, delivered,
                             delayedTool, foreignAccepted>>

DeliverDelayedPlan ==
  /\ delayedPlan
  /\ plan' = IF Mutation = "plan-revival" THEN "in_progress" ELSE plan
  /\ delayedPlan' = FALSE
  /\ UNCHANGED <<tool, toolOwner, terminalSeen, planTerminalSeen, delivered,
                  delayedTool, foreignAccepted>>

Next == StartTool \/ FinishTool("success") \/ FinishTool("error") \/
        FinishTool("cancelled") \/ DelayRunning \/ DeliverDelayedRunning \/
        ForeignUpdate \/ AdvancePlan("in_progress") \/
        AdvancePlan("completed") \/ AdvancePlan("cancelled") \/
        DelayPlan \/ DeliverDelayedPlan

Spec == Init /\ [][Next]_vars

TypeOK == /\ tool \in ToolStates /\ plan \in PlanStates
          /\ toolOwner \in {"none", "session-call"}
TerminalNeverRevives == terminalSeen => tool \in TerminalTool
PlanTerminalNeverRevives == planTerminalSeen => plan \in TerminalPlan
OwnerIsRequired == ~foreignAccepted
NoDuplicateDelivery == Cardinality({i \in 1..Len(delivered): delivered[i] = "tool:running"}) <= 1
StateBound == Len(delivered) <= 5
=============================================================================
