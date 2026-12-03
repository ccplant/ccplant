#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tool_dir="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$tool_dir/tla2tools-1.8.0.jar"
mkdir -p "$tool_dir"
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar --output "$jar"
fi
scratch="$(mktemp -d)"
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/scheduled_session_admission/ScheduledSessionAdmission.tla" "$scratch/"
cd "$scratch"

check() {
  local one_shot=$1 mutation=$2 expected=${3:-} result=0
  cat > model.cfg <<CFG
CONSTANTS OneShot = $one_shot Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS AdmissionRequired ActiveOnly UniqueDispatch UniqueHistory OneShotRetrySafe Fenced TerminalSession SuccessRequiresRuntimeReady
CFG
  mise exec java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock -config model.cfg ScheduledSessionAdmission.tla \
    > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" == 0 ]] || ! rg -Fq "Invariant $expected is violated" result.log; then
    cat result.log
    return 1
  else
    printf 'Detected %s mutation (%s)\n' "$mutation" "$expected"
  fi
}

check TRUE none
check FALSE none
check TRUE inactive ActiveOnly
check TRUE delete-admit ActiveOnly
check TRUE create-before-admit AdmissionRequired
check TRUE replay UniqueDispatch
check TRUE reset-admission AdmissionRequired
check TRUE retry-one-shot OneShotRetrySafe
check TRUE unfenced-finalize Fenced
check TRUE revive-session Fenced
check TRUE early-success SuccessRequiresRuntimeReady

cd "$root/backend"
mise exec go@1.26.11 -- go test -race ./internal/modules/schedule \
  -run 'TestScheduleAcceptance_(ScheduledSessionAdmission|ConcurrentClaim|ConsumedOneShotSurvivesLeaderChange|PauseAndExpiredUnstartedClaim)' -count=1
mise exec go@1.26.11 -- go test ./internal/interfaces/controllers \
  -run 'Test(WorkerClaimsAndFinalizesScheduleJob|ScheduledStartRejectsReplayBeforeCreatingAnotherSession|StartAppliesDefaultSessionTTL|TriggerStartBindsSignedIdentity)' -count=1
