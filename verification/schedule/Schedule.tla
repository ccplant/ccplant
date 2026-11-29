----------------------------- MODULE Schedule -----------------------------
EXTENDS Naturals, Sequences

CONSTANTS OneShot, Broken
VARIABLES status, due, pending, lease, expired, ready, allocated,
          runs, history, snapshot, blocked, stale

vars == <<status, due, pending, lease, expired, ready, allocated,
          runs, history, snapshot, blocked, stale>>

Init ==
    /\ status = "active" /\ due = FALSE
    /\ pending = 0 /\ lease = 0 /\ expired = FALSE /\ ready = FALSE
    /\ allocated = 0 /\ runs = <<>> /\ history = <<>>
    /\ snapshot = FALSE /\ blocked = FALSE /\ stale = FALSE

(* A new occurrence becomes due. Retries of a live claim use its stored lease. *)
Due ==
    /\ ~due /\ pending = 0 /\ status # "completed"
    /\ due' = TRUE
    /\ UNCHANGED <<status, pending, lease, expired, ready, allocated,
                   runs, history, snapshot, blocked, stale>>

(* Read an active schedule for a PUT whose write arrives after completion. *)
ReadEdit ==
    /\ status = "active" /\ ~snapshot
    /\ snapshot' = TRUE
    /\ UNCHANGED <<status, due, pending, lease, expired, ready, allocated,
                   runs, history, blocked, stale>>

Edit(target) ==
    /\ status # "completed" /\ target # status
    /\ status' = target
    /\ UNCHANGED <<due, pending, lease, expired, ready, allocated,
                   runs, history, snapshot, blocked, stale>>

StaleEdit ==
    /\ Broken = "stale-edit" /\ status = "completed" /\ snapshot
    /\ status' = "active" /\ due' = TRUE /\ stale' = TRUE
    /\ UNCHANGED <<pending, lease, expired, ready, allocated,
                   runs, history, snapshot, blocked>>

Claim(manual) ==
    /\ pending = 0 /\ allocated < 2
    /\ status = "active" \/ Broken = "inactive"
    /\ manual \/ due
    /\ allocated' = allocated + 1 /\ pending' = allocated'
    /\ lease' = 1 /\ expired' = FALSE /\ ready' = ~manual
    /\ runs' = IF manual THEN Append(runs, pending') ELSE runs
    /\ blocked' = (blocked \/ status # "active")
    /\ UNCHANGED <<status, due, history, snapshot, stale>>

Expire ==
    /\ pending # 0 /\ ~expired
    /\ expired' = TRUE
    /\ UNCHANGED <<status, due, pending, lease, ready, allocated,
                   runs, history, snapshot, blocked, stale>>

Reclaim ==
    /\ status = "active" /\ expired /\ lease = 1
    /\ lease' = 2 /\ expired' = FALSE
    /\ ready' = (ready \/ Broken = "reset-admission")
    /\ UNCHANGED <<status, due, pending, allocated, runs, history,
                   snapshot, blocked, stale>>

Begin(holder) ==
    /\ pending # 0 /\ ~expired
    /\ status = "active" \/ Broken = "inactive"
    /\ ready \/ Broken = "replay"
    /\ holder = lease \/ Broken = "unfenced"
    /\ ready' = FALSE /\ runs' = Append(runs, pending)
    /\ blocked' = (blocked \/ status # "active")
    /\ stale' = (stale \/ holder # lease)
    /\ UNCHANGED <<status, due, pending, lease, expired, allocated,
                   history, snapshot>>

Finalize(holder, success) ==
    /\ pending # 0 /\ (holder = lease \/ Broken = "unfenced-finalize")
    /\ ~ready \/ (~success /\ status = "active")
    /\ history' = Append(history, pending)
    /\ status' = IF OneShot /\ ~ready /\ (success \/ Broken # "retry-unknown")
                 THEN "completed" ELSE status
    /\ due' = FALSE /\ pending' = 0 /\ lease' = 0
    /\ expired' = FALSE /\ ready' = FALSE
    /\ stale' = (stale \/ holder # lease)
    /\ UNCHANGED <<allocated, runs, snapshot, blocked>>

Next ==
    \/ Due \/ ReadEdit \/ StaleEdit \/ Expire \/ Reclaim
    \/ \E target \in {"active", "paused", "completed"}: Edit(target)
    \/ \E manual \in BOOLEAN: Claim(manual)
    \/ \E holder \in 1..2: Begin(holder)
    \/ \E holder \in 1..2, success \in BOOLEAN: Finalize(holder, success)

Spec == Init /\ [][Next]_vars

UniqueExecution ==
    /\ \A i, j \in DOMAIN runs: i # j => runs[i] # runs[j]
    /\ \A i, j \in DOMAIN history: i # j => history[i] # history[j]
ActiveOnly == ~blocked
OneShotOnce == OneShot => Len(runs) <= 1
Fenced == ~stale
=============================================================================
