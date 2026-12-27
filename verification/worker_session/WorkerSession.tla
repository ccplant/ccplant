----------------------- MODULE WorkerSession -----------------------
EXTENDS FiniteSets
CONSTANT Broken
VARIABLES checks, phase
vars == <<checks, phase>>
All == {"credential","purpose","owner","route","lease","busy","failure"}
Init == /\ checks \in SUBSET All
        /\ phase = "request"
Step(a,b) == /\ phase = a
             /\ All \ {Broken} \subseteq checks
             /\ phase' = b /\ UNCHANGED checks
Revoke == /\ phase = "issued"
          /\ \E c \in checks : checks' = checks \ {c}
          /\ UNCHANGED phase
Next == Step("request","issued") \/ Revoke \/ Step("issued","commit")
Safe == phase = "commit" => checks = All
====================================================================
