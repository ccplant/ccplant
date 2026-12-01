#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
tools_dir=${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools
jar=$tools_dir/tla2tools-1.8.0.jar
mkdir -p "$tools_dir"
if [[ ! -s "$jar" ]]; then
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$jar"
fi
scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/session_restart_coordination/SessionRestartCoordination.tla" "$scratch/"
cd "$scratch"
check() {
  local mutation=$1 expected=${2:-} result=0
  cat > model.cfg <<CFG
CONSTANT Mutation = "$mutation"
SPECIFICATION Spec
INVARIANTS NoDualOwnership SettingsAfterCheckpoint ReadyMatchesGeneration ProvisionMatchesRestart SingleRuntimeGeneration FailureKeepsHold DeletedNeverRevives OwnerStable
CFG
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -config model.cfg SessionRestartCoordination.tla > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ $result == 0 ]]
  elif [[ $result != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf '%s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}
check none
check dual-ownership NoDualOwnership
check apply-before-checkpoint SettingsAfterCheckpoint
check stale-ready ReadyMatchesGeneration
check stale-provision ProvisionMatchesRestart
check duplicate-runtime SingleRuntimeGeneration
check failure-unholds FailureKeepsHold
check delete-revive DeletedNeverRevives
check owner-theft OwnerStable
cd "$root/backend"
mise x go@1.26.11 -- go test -race ./internal/infrastructure/services \
  -run 'Restart|SuspendOwnership' -count=1
mise x go@1.26.11 -- go test -race ./internal/interfaces/controllers \
  -run 'Restart' -count=1
mise x go@1.26.11 -- go test -race ./internal/modules/sessionmanager \
  -run 'Restart|ParentPause' -count=1
mise x go@1.26.11 -- go test -race ./pkg/provisioner \
  -run 'PauseAgent|PausedSettings|ExitedAgent|PauseRevokesReady|RestartAutoProvision|WaitForRestartAutoProvision' -count=1
