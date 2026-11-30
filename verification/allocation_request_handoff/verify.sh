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
cp "$root/verification/allocation_request_handoff/AllocationRequestHandoff.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > model.cfg <<CFG
CONSTANT Mutation = "$mutation"
SPECIFICATION Spec
CONSTRAINT GenerationBound
INVARIANTS TypeOK ExclusiveClaim AssignedHasAllocation TargetOwnedByClaimer GenerationAligned AtMostOneTarget ClaimedSurvivesRollback
CFG
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -config model.cfg AllocationRequestHandoff.tla > result.log 2>&1 || result=$?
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
check owner-fence TargetOwnedByClaimer
check early-terminal AssignedHasAllocation
check duplicate-create AtMostOneTarget
check retry-before-rollback GenerationAligned
check delete-claimed ClaimedSurvivesRollback

cd "$root/backend"
mise x go@1.26.11 -- go test -race ./internal/app ./internal/infrastructure/sessionrunner \
  -run 'PoolSessionRouteFailure|Enqueue|ClaimNext' -count=1
