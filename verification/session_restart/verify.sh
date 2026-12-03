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
cp "$root/verification/session_restart/SessionRestart.tla" "$scratch/"
cd "$scratch"
check() {
  local mutation=$1 expected=${2:-} result=0
  cat > model.cfg <<CFG
CONSTANT Mutation = "$mutation"
SPECIFICATION Spec
INVARIANTS SingleGeneration SettingsAfterCheckpoint ReadyRestored FailureKeepsHold OwnerStable RetryOnlyInFlight ForceStopsProcess
CFG
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -config model.cfg SessionRestart.tla > result.log 2>&1 || result=$?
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
check duplicate-owner SingleGeneration
check apply-before-checkpoint SettingsAfterCheckpoint
check early-ready ReadyRestored
check rollback-unholds FailureKeepsHold
check steal-owner OwnerStable
check join-completed RetryOnlyInFlight
check force-is-cancel ForceStopsProcess
cd "$root/backend"
mise x go@1.26.11 zig@0.15.2 -- env CC='zig cc' CGO_ENABLED=1 go test -race \
  ./internal/interfaces/controllers ./internal/infrastructure/services \
  ./internal/modules/sessionmanager ./internal/infrastructure/sessionmanagerapi -count=1
