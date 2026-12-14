---- MODULE SessionProfileVersioning_TTrace_1797224214 ----
EXTENDS SessionProfileVersioning, Sequences, TLCExt, Toolbox, Naturals, TLC, SessionProfileVersioning_TEConstants

_expression ==
    LET SessionProfileVersioning_TEExpression == INSTANCE SessionProfileVersioning_TEExpression
    IN SessionProfileVersioning_TEExpression!expression
----

_trace ==
    LET SessionProfileVersioning_TETrace == INSTANCE SessionProfileVersioning_TETrace
    IN SessionProfileVersioning_TETrace!trace
----

_inv ==
    ~(
        TLCGet("level") = Len(_TETrace)
        /\
        currentContent = (ContentA)
        /\
        history = (<<[version |-> 4, content |-> ContentA], [version |-> 3, content |-> ContentA], [version |-> 2, content |-> ContentA], [version |-> 1, content |-> ContentA]>>)
        /\
        currentVersion = (5)
        /\
        expectedContent = (ContentA)
    )
----

_init ==
    /\ history = _TETrace[1].history
    /\ currentContent = _TETrace[1].currentContent
    /\ currentVersion = _TETrace[1].currentVersion
    /\ expectedContent = _TETrace[1].expectedContent
----

_next ==
    /\ \E i,j \in DOMAIN _TETrace:
        /\ \/ /\ j = i + 1
              /\ i = TLCGet("level")
        /\ history  = _TETrace[i].history
        /\ history' = _TETrace[j].history
        /\ currentContent  = _TETrace[i].currentContent
        /\ currentContent' = _TETrace[j].currentContent
        /\ currentVersion  = _TETrace[i].currentVersion
        /\ currentVersion' = _TETrace[j].currentVersion
        /\ expectedContent  = _TETrace[i].expectedContent
        /\ expectedContent' = _TETrace[j].expectedContent

\* Uncomment the ASSUME below to write the states of the error trace
\* to the given file in Json format. Note that you can pass any tuple
\* to `JsonSerialize`. For example, a sub-sequence of _TETrace.
    \* ASSUME
    \*     LET J == INSTANCE Json
    \*         IN J!JsonSerialize("SessionProfileVersioning_TTrace_1797224214.json", _TETrace)

=============================================================================

 Note that you can extract this module `SessionProfileVersioning_TEExpression`
  to a dedicated file to reuse `expression` (the module in the 
  dedicated `SessionProfileVersioning_TEExpression.tla` file takes precedence 
  over the module `SessionProfileVersioning_TEExpression` below).

---- MODULE SessionProfileVersioning_TEExpression ----
EXTENDS SessionProfileVersioning, Sequences, TLCExt, Toolbox, Naturals, TLC, SessionProfileVersioning_TEConstants

expression == 
    [
        \* To hide variables of the `SessionProfileVersioning` spec from the error trace,
        \* remove the variables below.  The trace will be written in the order
        \* of the fields of this record.
        history |-> history
        ,currentContent |-> currentContent
        ,currentVersion |-> currentVersion
        ,expectedContent |-> expectedContent
        
        \* Put additional constant-, state-, and action-level expressions here:
        \* ,_stateNumber |-> _TEPosition
        \* ,_historyUnchanged |-> history = history'
        
        \* Format the `history` variable as Json value.
        \* ,_historyJson |->
        \*     LET J == INSTANCE Json
        \*     IN J!ToJson(history)
        
        \* Lastly, you may build expressions over arbitrary sets of states by
        \* leveraging the _TETrace operator.  For example, this is how to
        \* count the number of times a spec variable changed up to the current
        \* state in the trace.
        \* ,_historyModCount |->
        \*     LET F[s \in DOMAIN _TETrace] ==
        \*         IF s = 1 THEN 0
        \*         ELSE IF _TETrace[s].history # _TETrace[s-1].history
        \*             THEN 1 + F[s-1] ELSE F[s-1]
        \*     IN F[_TEPosition - 1]
    ]

=============================================================================



Parsing and semantic processing can take forever if the trace below is long.
 In this case, it is advised to uncomment the module below to deserialize the
 trace from a generated binary file.

\*
\*---- MODULE SessionProfileVersioning_TETrace ----
\*EXTENDS SessionProfileVersioning, IOUtils, TLC, SessionProfileVersioning_TEConstants
\*
\*trace == IODeserialize("SessionProfileVersioning_TTrace_1797224214.bin", TRUE)
\*
\*=============================================================================
\*

---- MODULE SessionProfileVersioning_TETrace ----
EXTENDS SessionProfileVersioning, TLC, SessionProfileVersioning_TEConstants

trace == 
    <<
    ([currentContent |-> ContentA,history |-> <<>>,currentVersion |-> 1,expectedContent |-> ContentA]),
    ([currentContent |-> ContentA,history |-> <<[version |-> 1, content |-> ContentA]>>,currentVersion |-> 2,expectedContent |-> ContentA]),
    ([currentContent |-> ContentA,history |-> <<[version |-> 2, content |-> ContentA], [version |-> 1, content |-> ContentA]>>,currentVersion |-> 3,expectedContent |-> ContentA]),
    ([currentContent |-> ContentA,history |-> <<[version |-> 3, content |-> ContentA], [version |-> 2, content |-> ContentA], [version |-> 1, content |-> ContentA]>>,currentVersion |-> 4,expectedContent |-> ContentA]),
    ([currentContent |-> ContentA,history |-> <<[version |-> 4, content |-> ContentA], [version |-> 3, content |-> ContentA], [version |-> 2, content |-> ContentA], [version |-> 1, content |-> ContentA]>>,currentVersion |-> 5,expectedContent |-> ContentA])
    >>
----


=============================================================================

---- MODULE SessionProfileVersioning_TEConstants ----
EXTENDS SessionProfileVersioning

CONSTANTS ContentA, ContentB

=============================================================================

---- CONFIG SessionProfileVersioning_TTrace_1797224214 ----
CONSTANTS
    MaxRetained = 3
    ImplementationRetained = 4
    MaxVersion = 7
    RestoreTarget = TRUE
    Contents = { ContentA , ContentB }
    ContentA = ContentA
    ContentB = ContentB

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
\* Generated on Mon Dec 14 04:56:57 UTC 2026