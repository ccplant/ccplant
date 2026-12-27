------------------------- MODULE DeliveryAuthorization -------------------------
EXTENDS Naturals
CONSTANT Broken
VARIABLES state, config, active, current, generation, consumed, unsafe
vars == <<state,config,active,current,generation,consumed,unsafe>>
Check(which,ok) == ok \/ Broken = which
Init == /\ state = "empty" /\ config = 0 /\ active = TRUE /\ current = 0
        /\ generation = 0 /\ consumed = FALSE /\ unsafe = FALSE
Enqueue == /\ state = "empty" /\ active /\ state' = "pending" /\ current' = config
           /\ UNCHANGED <<config,active,generation,consumed,unsafe>>
Change == /\ config = 0 /\ config' = 1
          /\ UNCHANGED <<state,active,current,generation,consumed,unsafe>>
Disable == /\ active /\ active' = FALSE
           /\ UNCHANGED <<state,config,current,generation,consumed,unsafe>>
Live == active /\ config = current
Claim == /\ state = "pending" /\ generation < 2 /\ Live
         /\ state' = "leased" /\ generation' = generation+1 /\ consumed' = FALSE
         /\ UNCHANGED <<config,active,current,unsafe>>
Expire == /\ state = "leased" /\ state' = "pending"
          /\ UNCHANGED <<config,active,current,generation,consumed,unsafe>>
Use ==
 /\ state = "leased"
 /\ Check("active",active) /\ Check("revision",config = current)
 /\ UNCHANGED <<config,active,current,generation>>
 /\ \E op \in {"dispatch","retry","complete","fail","read"},
       service,correct,scope,request,destination,proof,event \in BOOLEAN, lease \in 0..2 :
      /\ Check("service",service) /\ Check("operation",correct)
      /\ Check("scope",scope) /\ Check("request",request)
      /\ Check("destination",destination) /\ Check("event",event)
      /\ Check("proof",proof) /\ Check("lease",lease = generation)
      /\ op = "dispatch" => Check("replay",~consumed)
      /\ op = "complete" => consumed
      /\ state' = CASE op = "retry" -> "pending"
                    [] op \in {"complete","fail"} -> "terminal"
                    [] OTHER -> state
      /\ consumed' = (consumed \/ op = "dispatch")
      /\ unsafe' = (unsafe \/ ~(service /\ correct /\ scope /\ request /\ destination /\ proof /\ event
                      /\ lease = generation /\ Live /\ (op # "dispatch" \/ ~consumed)))
Next == Enqueue \/ Change \/ Disable \/ Claim \/ Expire \/ Use
Safe == ~unsafe
===============================================================================
