------------------- MODULE StorageTombstoneConsistency -------------------
EXTENDS Integers

CONSTANT Mutation
VARIABLES storageState, generation, resourceVersion, attachedGeneration,
          fileState, fileRevision, tombstoneSeen, writerOpen, writerVersion,
          staleCommitted, localState, knownRevision, retryNeeded

vars == <<storageState, generation, resourceVersion, attachedGeneration,
          fileState, fileRevision, tombstoneSeen, writerOpen, writerVersion,
          staleCommitted, localState, knownRevision, retryNeeded>>

None == "none"

Init == /\ storageState = "pending"
        /\ generation = 1
        /\ resourceVersion = 1
        /\ attachedGeneration = 0
        /\ fileState = "present"
        /\ fileRevision = 1
        /\ tombstoneSeen = FALSE
        /\ writerOpen = FALSE
        /\ writerVersion = 0
        /\ staleCommitted = FALSE
        /\ localState = "present"
        /\ knownRevision = 1
        /\ retryNeeded = FALSE

Ready == /\ storageState = "pending"
         /\ storageState' = "ready"
         /\ resourceVersion' = resourceVersion + 1
         /\ UNCHANGED <<generation, attachedGeneration, fileState, fileRevision,
                         tombstoneSeen, writerOpen, writerVersion, staleCommitted,
                         localState, knownRevision, retryNeeded>>

Attach == /\ storageState = "ready" \/ Mutation = "attach-nonready"
          /\ attachedGeneration' = generation
          /\ UNCHANGED <<storageState, generation, resourceVersion, fileState,
                         fileRevision, tombstoneSeen, writerOpen, writerVersion,
                         staleCommitted, localState, knownRevision, retryNeeded>>

BeginWrite == /\ ~writerOpen
              /\ storageState = "ready"
              /\ writerOpen' = TRUE
              /\ writerVersion' = resourceVersion
              /\ UNCHANGED <<storageState, generation, resourceVersion,
                              attachedGeneration, fileState, fileRevision,
                              tombstoneSeen, staleCommitted, localState,
                              knownRevision, retryNeeded>>

BumpMetadata == /\ storageState = "ready"
                /\ resourceVersion' = resourceVersion + 1
                /\ UNCHANGED <<storageState, generation, attachedGeneration,
                                fileState, fileRevision, tombstoneSeen,
                                writerOpen, writerVersion, staleCommitted,
                                localState, knownRevision, retryNeeded>>

CommitWrite ==
  /\ writerOpen
  /\ (writerVersion = resourceVersion \/ Mutation \in {"ignore-resource-version", "write-after-delete"})
  /\ (storageState = "ready" \/ Mutation = "write-after-delete")
  /\ (fileState # "deleted" \/ Mutation = "resurrect-file")
  /\ fileState' = "present"
  /\ fileRevision' = fileRevision + 1
  /\ resourceVersion' = resourceVersion + 1
  /\ staleCommitted' = (staleCommitted \/ (writerVersion # resourceVersion))
  /\ writerOpen' = FALSE
  /\ writerVersion' = 0
  /\ UNCHANGED <<storageState, generation, attachedGeneration, tombstoneSeen,
                  localState, knownRevision, retryNeeded>>

DeleteFile == /\ storageState = "ready"
              /\ fileState' = "deleted"
              /\ fileRevision' = fileRevision + 1
              /\ resourceVersion' = resourceVersion + 1
              /\ tombstoneSeen' = TRUE
              /\ UNCHANGED <<storageState, generation, attachedGeneration,
                              writerOpen, writerVersion, staleCommitted,
                              localState, knownRevision, retryNeeded>>

BeginStorageDelete == /\ storageState \in {"pending", "ready", "error"}
                      /\ storageState' = "deleting"
                      /\ resourceVersion' = resourceVersion + 1
                      /\ attachedGeneration' = 0
                      /\ UNCHANGED <<generation, fileState, fileRevision,
                                      tombstoneSeen, writerOpen, writerVersion,
                                      staleCommitted, localState, knownRevision,
                                      retryNeeded>>

RemoveStorage == /\ storageState = "deleting"
                 /\ storageState' = "absent"
                 /\ UNCHANGED <<generation, resourceVersion,
                                 attachedGeneration, fileState, fileRevision,
                                 tombstoneSeen, writerOpen, writerVersion,
                                 staleCommitted, localState, knownRevision,
                                 retryNeeded>>

ReplaceABA == /\ storageState = "absent"
              /\ Mutation = "replacement-aba"
              /\ storageState' = "ready"
              /\ generation' = 2
              /\ resourceVersion' = resourceVersion + 1
              /\ UNCHANGED <<fileState, fileRevision>>
              /\ UNCHANGED <<attachedGeneration, tombstoneSeen, writerOpen,
                              writerVersion, staleCommitted, localState,
                              knownRevision, retryNeeded>>

FailPull == /\ tombstoneSeen /\ localState = "present"
            /\ retryNeeded' = TRUE
            /\ knownRevision' = IF Mutation = "advance-on-failure"
                                  THEN fileRevision ELSE knownRevision
            /\ UNCHANGED <<storageState, generation, resourceVersion,
                            attachedGeneration, fileState, fileRevision,
                            tombstoneSeen, writerOpen, writerVersion,
                            staleCommitted, localState>>

ApplyTombstone == /\ tombstoneSeen /\ localState = "present"
                  /\ localState' = IF Mutation = "skip-dirty-tombstone"
                                    THEN localState ELSE "deleted"
                  /\ knownRevision' = fileRevision
                  /\ retryNeeded' = FALSE
                  /\ UNCHANGED <<storageState, generation, resourceVersion,
                                  attachedGeneration, fileState, fileRevision,
                                  tombstoneSeen, writerOpen, writerVersion,
                                  staleCommitted>>

Next == Ready \/ Attach \/ BeginWrite \/ BumpMetadata \/ CommitWrite \/ DeleteFile \/
        BeginStorageDelete \/ RemoveStorage \/ ReplaceABA \/ FailPull \/
        ApplyTombstone

Spec == Init /\ [][Next]_vars

TypeOK == /\ storageState \in {"pending", "ready", "error", "deleting", "absent"}
          /\ generation \in 1..2
          /\ resourceVersion \in 1..8
          /\ fileRevision \in 1..8
          /\ attachedGeneration \in 0..2
          /\ localState \in {"present", "deleted"}

AttachOnlyReady == attachedGeneration # 0 =>
                     storageState = "ready" /\ attachedGeneration = generation
OwnershipAndDeleteFence == ~staleCommitted
TombstoneTerminal == tombstoneSeen => fileState = "deleted"
TombstoneAckMeansApplied == tombstoneSeen /\ knownRevision >= fileRevision =>
                              localState = "deleted"
FailedPullRemainsRetryable == retryNeeded => knownRevision < fileRevision
NoReplacementABA == storageState = "absent" => generation = 1

StateBound == resourceVersion <= 7 /\ fileRevision <= 7
=============================================================================
