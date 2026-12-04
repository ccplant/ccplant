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
cp "$root/verification/session_ttl_deletion/SessionTTLDeletion.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > SessionTTLDeletion.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TypeOK NeverDeleteBusy DeleteRequiresObservedActive BusyDeadlineRequiresNewGrace
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m \
    -cp "$jar" tlc2.TLC -workers 1 -deadlock SessionTTLDeletion > result.log 2>&1 || result=$?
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
check schedule-before-active DeleteRequiresObservedActive
check delete-while-running NeverDeleteBusy
check retain-expired-deadline BusyDeadlineRequiresNewGrace

cd "$root/backend"
CGO_ENABLED=1 mise exec -- go test -race \
  ./internal/modules/sessionttl ./internal/interfaces/controllers \
  -run 'TestKVRepository|TestStartSchedulesSessionTTLDeletionAfterActive|TestExecuteSessionTTLDeletions' \
  -count=1 -timeout 3m
