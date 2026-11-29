---- MODULE SessionRunnerAllocation_TTrace_1795912294 ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, SessionRunnerAllocation, SessionRunnerAllocation_TEConstants

_expression ==
    LET SessionRunnerAllocation_TEExpression == INSTANCE SessionRunnerAllocation_TEExpression
    IN SessionRunnerAllocation_TEExpression!expression
----

_trace ==
    LET SessionRunnerAllocation_TETrace == INSTANCE SessionRunnerAllocation_TETrace
    IN SessionRunnerAllocation_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        owner = (r1)
        /\
        generation = (2)
        /\
        recoveryRunner = (r1)
        /\
        leaseID = (l1)
        /\
        recoveryCaptured = (TRUE)
        /\
        startedGeneration = (0)
        /\
        recoveryAppliedGeneration = (1)
        /\
        recoveryGeneration = (2)
        /\
        status = ("leased")
    )
----

_init ==
    /\ leaseID = _TETrace[1].leaseID
    /\ owner = _TETrace[1].owner
    /\ generation = _TETrace[1].generation
    /\ recoveryRunner = _TETrace[1].recoveryRunner
    /\ recoveryGeneration = _TETrace[1].recoveryGeneration
    /\ startedGeneration = _TETrace[1].startedGeneration
    /\ recoveryAppliedGeneration = _TETrace[1].recoveryAppliedGeneration
    /\ status = _TETrace[1].status
    /\ recoveryCaptured = _TETrace[1].recoveryCaptured
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ leaseID  = _TETrace[i].leaseID
        /\ leaseID' = _TETrace[j].leaseID
        /\ owner  = _TETrace[i].owner
        /\ owner' = _TETrace[j].owner
        /\ generation  = _TETrace[i].generation
        /\ generation' = _TETrace[j].generation
        /\ recoveryRunner  = _TETrace[i].recoveryRunner
        /\ recoveryRunner' = _TETrace[j].recoveryRunner
        /\ recoveryGeneration  = _TETrace[i].recoveryGeneration
        /\ recoveryGeneration' = _TETrace[j].recoveryGeneration
        /\ startedGeneration  = _TETrace[i].startedGeneration
        /\ startedGeneration' = _TETrace[j].startedGeneration
        /\ recoveryAppliedGeneration  = _TETrace[i].recoveryAppliedGeneration
        /\ recoveryAppliedGeneration' = _TETrace[j].recoveryAppliedGeneration
        /\ status  = _TETrace[i].status
        /\ status' = _TETrace[j].status
        /\ recoveryCaptured  = _TETrace[i].recoveryCaptured
        /\ recoveryCaptured' = _TETrace[j].recoveryCaptured

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("SessionRunnerAllocation_TTrace_1795912294.json", _TETrace)

=============================================================================

 Note that you can extract this module `SessionRunnerAllocation_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `SessionRunnerAllocation_TEExpression.tla` file takes precedence 
  over the module `SessionRunnerAllocation_TEExpression` below).

---- MODULE SessionRunnerAllocation_TEExpression ----
EXTENDS Sequences, TLCExt, Toolbox, Naturals, TLC, SessionRunnerAllocation, SessionRunnerAllocation_TEConstants

expression == 
    [
        \* To hide variables of the `SessionRunnerAllocation` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        leaseID |-> leaseID
        ,owner |-> owner
        ,generation |-> generation
        ,recoveryRunner |-> recoveryRunner
        ,recoveryGeneration |-> recoveryGeneration
        ,startedGeneration |-> startedGeneration
        ,recoveryAppliedGeneration |-> recoveryAppliedGeneration
        ,status |-> status
        ,recoveryCaptured |-> recoveryCaptured
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_leaseIDUnchanged |-> leaseID = leaseID'
        
        \* Format the `leaseID` variable as Json value.
        \* ,_leaseIDJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(leaseID)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_leaseIDModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].leaseID # _TETrace[s-1].leaseID
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE SessionRunnerAllocation_TETrace ----
\*EXTENDS IOUtils, TLC, SessionRunnerAllocation, SessionRunnerAllocation_TEConstants
\*
\*trace == IODeserialize("SessionRunnerAllocation_TTrace_1795912294.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE SessionRunnerAllocation_TETrace ----
EXTENDS TLC, SessionRunnerAllocation, SessionRunnerAllocation_TEConstants

trace == 
    <<
    ([owner |-> None,generation |-> 1,recoveryRunner |-> None,leaseID |-> None,recoveryCaptured |-> FALSE,startedGeneration |-> 0,recoveryAppliedGeneration |-> 0,recoveryGeneration |-> 0,status |-> "pending"]),
    ([owner |-> r1,generation |-> 1,recoveryRunner |-> None,leaseID |-> l1,recoveryCaptured |-> FALSE,startedGeneration |-> 0,recoveryAppliedGeneration |-> 0,recoveryGeneration |-> 0,status |-> "leased"]),
    ([owner |-> r1,generation |-> 1,recoveryRunner |-> r1,leaseID |-> l1,recoveryCaptured |-> TRUE,startedGeneration |-> 0,recoveryAppliedGeneration |-> 0,recoveryGeneration |-> 1,status |-> "leased"]),
    ([owner |-> None,generation |-> 2,recoveryRunner |-> r1,leaseID |-> None,recoveryCaptured |-> TRUE,startedGeneration |-> 0,recoveryAppliedGeneration |-> 1,recoveryGeneration |-> 1,status |-> "pending"]),
    ([owner |-> r1,generation |-> 2,recoveryRunner |-> r1,leaseID |-> l1,recoveryCaptured |-> TRUE,startedGeneration |-> 0,recoveryAppliedGeneration |-> 1,recoveryGeneration |-> 1,status |-> "leased"]),
    ([owner |-> r1,generation |-> 2,recoveryRunner |-> r1,leaseID |-> l1,recoveryCaptured |-> TRUE,startedGeneration |-> 0,recoveryAppliedGeneration |-> 1,recoveryGeneration |-> 2,status |-> "leased"])
    >>
----


=============================================================================

---- MODULE SessionRunnerAllocation_TEConstants ----
EXTENDS SessionRunnerAllocation

CONSTANTS r1, r2, l1, l2

=============================================================================

---- CONFIG SessionRunnerAllocation_TTrace_1795912294 ----
CONSTANTS
    Runners = { r1 , r2 }
    LeaseIDs = { l1 , l2 }
    None = None
    MaxGeneration = 3
    r2 = r2
    None = None
    l2 = l2
    l1 = l1
    r1 = r1

INVARIANT
    _inv

CHECK_DEADLOCK
    \* CHECK_DEADLOCK off because of PROPERTY or INVARIANT above.
    FALSE

INIT
    _init

NEXT
    _next

CONSTANT
    _TETrace <- _trace

ALIAS
    _expression
=============================================================================
\* Generated on Sun Nov 29 00:31:35 UTC 2026