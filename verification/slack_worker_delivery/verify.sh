#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cache="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$cache/tla2tools-1.8.0.jar"
mkdir -p "$cache"
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar --output "$jar"
fi

scratch="$(mktemp -d)"
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/slack_worker_delivery/SlackWorkerDelivery.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > SlackWorkerDelivery.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK ExclusiveOwner OwnerRequiresActiveBinding ExclusiveTransport AuthorizedReadsOnly PostsRequireCurrentLease AcksRequireCurrentCapability AcksRequireSuccessfulPost CursorNeverRegresses CursorIsContiguous AcknowledgedPrefixWasPosted TerminalAfterAllEvents
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx768m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock SlackWorkerDelivery > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf '%s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check none
check dual-transport ExclusiveTransport
check claim-before-active OwnerRequiresActiveBinding
check nonexclusive-claim ExclusiveOwner
check arbitrary-session AuthorizedReadsOnly
check action-confusion AuthorizedReadsOnly
check stale-generation AuthorizedReadsOnly
check rotated-capability AuthorizedReadsOnly
check stale-post PostsRequireCurrentLease
check ack-before-post AcksRequireSuccessfulPost
check skip-cursor CursorIsContiguous
check rewind-cursor CursorNeverRegresses
check stale-ack AcksRequireCurrentCapability
check terminal-early TerminalAfterAllEvents

cp "$root/verification/slack_worker_delivery/DeliveryOutbox.tla" "$scratch/"

check_outbox() {
  local mutation=$1 expected=${2:-} result=0
  cat > DeliveryOutbox.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK OneRecordPerIdempotencyKey LeaseHasCurrentOwner EffectsRequireCurrentLease DeliveredAfterEffect CompletionUsesCurrentGeneration EventJournalMatchesState EventProjectionIsComplete
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx768m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock DeliveryOutbox > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf 'outbox %s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check_outbox none
check_outbox duplicate-enqueue OneRecordPerIdempotencyKey
check_outbox lease-without-owner LeaseHasCurrentOwner
check_outbox effect-before-claim EffectsRequireCurrentLease
check_outbox ack-before-effect DeliveredAfterEffect
check_outbox stale-complete CompletionUsesCurrentGeneration
check_outbox state-without-journal EventJournalMatchesState
check_outbox journal-without-event-row EventProjectionIsComplete

cp "$root/verification/slack_worker_delivery/SlackSessionAttachment.tla" "$scratch/"

check_attachment() {
  local mutation=$1 expected=${2:-} result=0
  cat > SlackSessionAttachment.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK AttachmentShape AttachedSessionIsAuthorized AttachedSessionIsLiveAtAttach AttachmentCannotBeOverwritten SendCapabilityIssuedByAuthorizedEvent SendTargetsCurrentAttachment SendCapabilityIsOneTime SlackEventHasAtMostOneSend
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx768m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock SlackSessionAttachment > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf 'attachment %s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check_attachment none
check_attachment unauthorized-user-attach AttachedSessionIsAuthorized
check_attachment unauthorized-session-attach AttachedSessionIsAuthorized
check_attachment inactive-session-attach AttachedSessionIsLiveAtAttach
check_attachment overwrite-attachment AttachmentCannotBeOverwritten
check_attachment unauthorized-user-send SendCapabilityIssuedByAuthorizedEvent
check_attachment duplicate-event-issue SlackEventHasAtMostOneSend
check_attachment wrong-session-send SendTargetsCurrentAttachment
check_attachment wrong-thread-send SendTargetsCurrentAttachment
check_attachment stale-attachment-send SendTargetsCurrentAttachment
check_attachment stopped-session-send SendTargetsCurrentAttachment
check_attachment replay-send SendCapabilityIsOneTime

cp "$root/verification/slack_worker_delivery/SlackDMRelayRecovery.tla" "$scratch/"

check_dm_relay_recovery() {
  local mutation=$1 expected=${2:-} result=0
  cat > SlackDMRelayRecovery.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK DurablePrefix FailureDoesNotBlockLaterHandoff DMUsesPersistedThread AmbiguousDMFailsClosed OnlyDMTopLevelRoutes
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx768m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock SlackDMRelayRecovery > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf 'dm relay recovery %s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check_dm_relay_recovery none
check_dm_relay_recovery cursor-before-enqueue DurablePrefix
check_dm_relay_recovery failed-blocks-handoff FailureDoesNotBlockLaterHandoff
check_dm_relay_recovery top-level-current-ts DMUsesPersistedThread
check_dm_relay_recovery ambiguous-dm-route AmbiguousDMFailsClosed
check_dm_relay_recovery non-dm-top-level-route OnlyDMTopLevelRoutes

cp "$root/verification/slack_worker_delivery/SlackMemberIdentity.tla" "$scratch/"

check_identity() {
  local mutation=$1 expected=${2:-} result=0
  cat > SlackMemberIdentity.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK SettingsAreSelfOwned VerificationRequiresChallengeAndSlackProof VerifiedMemberIsUnique ResolutionRequiresVerifiedAllowedWorkspaceMember ResolutionPreservesSessionAuthorization
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx768m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock SlackMemberIdentity > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf 'identity %s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check_identity none
check_identity foreign-settings-write SettingsAreSelfOwned
check_identity verify-without-proof VerificationRequiresChallengeAndSlackProof
check_identity duplicate-verified-member VerifiedMemberIsUnique
check_identity unverified-member-resolution ResolutionRequiresVerifiedAllowedWorkspaceMember
check_identity ambiguous-member-resolution ResolutionRequiresVerifiedAllowedWorkspaceMember
check_identity workspace-omission ResolutionRequiresVerifiedAllowedWorkspaceMember
check_identity allowlist-bypass ResolutionRequiresVerifiedAllowedWorkspaceMember
check_identity session-authorization-bypass ResolutionPreservesSessionAuthorization

cp "$root/verification/slack_worker_delivery/SlackIdentityPolicy.tla" "$scratch/"

check_identity_policy() {
  local mutation=$1 expected=${2:-} result=0
  cat > SlackIdentityPolicy.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK ConfiguredIdentityPolicyIsPreserved PersonalOptInRequiresVerifiedIdentity
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx768m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock SlackIdentityPolicy > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf 'identity policy %s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check_identity_policy none
check_identity_policy basic-allowlist-bypass ConfiguredIdentityPolicyIsPreserved
check_identity_policy personal-proof-bypass ConfiguredIdentityPolicyIsPreserved
check_identity_policy owner-session-bypass ConfiguredIdentityPolicyIsPreserved
check_identity_policy enable-without-proof PersonalOptInRequiresVerifiedIdentity

cp "$root/verification/slack_worker_delivery/SlackCustomIdentityTrust.tla" "$scratch/"

check_custom_identity() {
  local mutation=$1 expected=${2:-} result=0
  cat > SlackCustomIdentityTrust.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK SettingsAreSelfOwned RegistrationCannotBeOverwritten ManualTrustIsConnectionAndWorkspaceBound ResolutionPreservesSessionAuthorization
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx768m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock SlackCustomIdentityTrust > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf 'custom identity %s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check_custom_identity none
check_custom_identity foreign-settings-write SettingsAreSelfOwned
check_custom_identity overwrite-registration RegistrationCannotBeOverwritten
check_custom_identity cross-connection-resolution ManualTrustIsConnectionAndWorkspaceBound
check_custom_identity cross-workspace-resolution ManualTrustIsConnectionAndWorkspaceBound
check_custom_identity managed-connection-resolution ManualTrustIsConnectionAndWorkspaceBound
check_custom_identity session-authorization-bypass ResolutionPreservesSessionAuthorization
