---- MODULE ProvisionRequest ----
EXTENDS Naturals, FiniteSets

CONSTANT Mode, Broken
Pods == {1, 2}
Generations == 1..2
Reports == {"provisioning", "ready", "error"}
Terminal == {"ready", "error"}
Ops == {"claim", "connect"} \cup Reports
VARIABLES request, version, reads, claims, commits, effects, pending,
          outcomes, session, lastApplied, badOwner, badRequeue
vars == <<request, version, reads, claims, commits, effects, pending,
          outcomes, session, lastApplied, badOwner, badRequeue>>

Init ==
 /\ request = [status |-> "pending", owner |-> 0, generation |-> 1]
 /\ version = 0
 /\ reads = [p \in Pods |-> {}]
 /\ claims = [g \in Generations |-> 0]
 /\ commits = [g \in Generations |-> 0]
 /\ effects = [g \in Generations |-> 0]
 /\ pending = {}
 /\ outcomes = [g \in Generations |-> "none"]
 /\ session = "starting"
 /\ lastApplied = 0
 /\ badOwner = FALSE
 /\ badRequeue = FALSE

CanClaim(r, p) ==
 /\ r.status = "pending" \/ (Broken = "claim" /\ r.status = "claimed" /\ r.owner # p)
 /\ r.status = "claimed" \/ r.owner \in {0, p}

CanRequeue(r, p) ==
 /\ Mode = "kubernetes"
 /\ r.generation < 2
 /\ r.status = "ready"
 /\ r.owner # p \/ Broken = "requeue"

CanReport(r, p, g, op) ==
 /\ r.generation = g
 /\ r.owner = p \/ Broken = "owner"
 /\ ((r.status \in {"claimed", "provisioning"} /\ r.status # op)
    \/ (Broken = "effect" /\ r.status \in Terminal /\ r.status = op))

Eligible(r, p, g, op) ==
 CASE op = "claim" -> CanClaim(r, p)
   [] op = "connect" -> CanRequeue(r, p)
   [] OTHER -> CanReport(r, p, g, op)

Read(p, g, op) ==
 /\ Mode = "kubernetes"
 /\ reads[p] = {}
 /\ Eligible(request, p, g, op)
 /\ reads' = [reads EXCEPT ![p] = {<<request, version, g, op>>}]
 /\ UNCHANGED <<request, version, claims, commits, effects, pending,
                outcomes, session, lastApplied, badOwner, badRequeue>>

SessionStatus(op) ==
 CASE op = "ready" -> IF Mode = "native" THEN "running" ELSE "active"
   [] op = "error" -> "error"
   [] OTHER -> IF Mode = "native" THEN "provisioning" ELSE "starting"

Commit(r, p, g, op) ==
 LET generation == r.generation
     terminal == op \in Terminal
     report == op \in Reports
 IN
 /\ Eligible(r, p, g, op)
 /\ request' =
    CASE op = "claim" -> [r EXCEPT !.status = "claimed", !.owner = p]
      [] op = "connect" -> [status |-> "pending", owner |-> p, generation |-> generation + 1]
      [] OTHER -> [r EXCEPT !.status = op]
 /\ version' = version + 1
 /\ claims' = IF op = "claim" THEN [claims EXCEPT ![generation] = @ + 1] ELSE claims
 /\ commits' = IF terminal THEN [commits EXCEPT ![generation] = @ + 1] ELSE commits
 /\ badOwner' = (badOwner \/ (report /\ r.owner # p))
 /\ badRequeue' = (badRequeue \/ (op = "connect" /\ (r.status # "ready" \/ r.owner = p)))
 /\ pending' = IF Mode = "kubernetes" /\ report THEN pending \cup {<<generation, version + 1, op>>} ELSE pending
 /\ outcomes' = IF terminal THEN [outcomes EXCEPT ![generation] = op] ELSE outcomes
 /\ session' = IF Mode = "native" /\ report THEN SessionStatus(op) ELSE session
 /\ lastApplied' = IF Mode = "native" /\ report THEN version + 1 ELSE lastApplied
 /\ effects' = IF Mode = "native" /\ terminal THEN [effects EXCEPT ![generation] = @ + 1] ELSE effects

Finish(p) ==
 \E snap \in reads[p]:
  /\ reads' = [reads EXCEPT ![p] = {}]
  /\ IF snap[2] = version \/ (Broken = "cas" /\ snap[4] = "claim")
        THEN Commit(snap[1], p, snap[3], snap[4])
        ELSE UNCHANGED <<request, version, claims, commits, effects, pending,
                         outcomes, session, lastApplied, badOwner, badRequeue>>

Native(p, g, op) ==
 /\ Mode = "native"
 /\ UNCHANGED reads
 /\ Commit(request, p, g, op)

Project(entry) ==
 LET g == entry[1]
     accepted == entry[2] > lastApplied \/ Broken = "projection"
 IN
 /\ lastApplied' = IF accepted THEN entry[2] ELSE lastApplied
 /\ session' = IF accepted THEN SessionStatus(entry[3]) ELSE session
 /\ effects' = IF accepted /\ entry[3] \in Terminal
                   THEN [effects EXCEPT ![g] = @ + 1] ELSE effects

Apply ==
 \E entry \in pending:
  /\ pending' = pending \ {entry}
  /\ Project(entry)
  /\ UNCHANGED <<request, version, reads, claims, commits, outcomes, badOwner, badRequeue>>

Observe ==
 /\ Mode = "kubernetes"
 /\ request.status \in Terminal
 /\ Project(<<request.generation, version, request.status>>)
 /\ UNCHANGED <<request, version, reads, claims, commits, pending, outcomes, badOwner, badRequeue>>

Next ==
 \/ \E p \in Pods, g \in Generations, op \in Ops: Read(p, g, op) \/ Native(p, g, op)
 \/ \E p \in Pods: Finish(p)
 \/ Apply
 \/ Observe

ExclusiveClaim == \A g \in Generations: claims[g] <= 1
OwnerOnly == ~badOwner
TerminalOnce == \A g \in Generations: commits[g] <= 1 /\ effects[g] <= commits[g]
TerminalMatches ==
 /\ (lastApplied = version /\ request.status \in Terminal) => session = SessionStatus(request.status)
ConditionalRequeue == ~badRequeue
Spec == Init /\ [][Next]_vars /\ WF_vars(Apply)
TerminalDelivered == \A g \in Generations:
 (request.generation = g /\ request.status \in Terminal) ~>
 (request.generation > g \/ (effects[g] = 1 /\ session = SessionStatus(outcomes[g])))
====
