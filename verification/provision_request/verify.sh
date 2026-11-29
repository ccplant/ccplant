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
scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/provision_request/ProvisionRequest.tla" "$scratch/"
cd "$scratch"

check() {
  local mode=$1 mutation=$2 expected=${3:-}
  cat > model.cfg <<CFG
CONSTANTS Mode = "$mode" Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS ExclusiveClaim OwnerOnly TerminalOnce TerminalMatches ConditionalRequeue
PROPERTY TerminalDelivered
CFG
  local result=0
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -config model.cfg ProvisionRequest.tla > result.log 2>&1 || result=$?
  if [[ -n "$expected" ]]; then
    if [[ "$result" == 0 ]] || ! grep -Fq "Invariant $expected is violated" result.log; then
      cat result.log
      return 1
    fi
    printf '%s rejects %s at %s\n' "$mode" "$mutation" "$expected"
  else
    cat result.log
    [[ "$result" == 0 ]]
  fi
}
check kubernetes none
check native none
check kubernetes claim ExclusiveClaim
check kubernetes cas ExclusiveClaim
check kubernetes owner OwnerOnly
check kubernetes effect TerminalOnce
check kubernetes projection TerminalOnce
check kubernetes requeue ConditionalRequeue
check native claim ExclusiveClaim
check native owner OwnerOnly
check native effect TerminalOnce

cd "$root/backend"
mise x go@1.26.11 -- go test ./internal/infrastructure/services -run 'ProvisionRequest|ConnectProvisioner|TestRefreshRunnerSessionStatus' -count=1
