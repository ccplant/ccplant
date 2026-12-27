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
scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
cp "$root/verification/session_context_template/"*.tla "$scratch/"
model=SessionContextTemplate
cd "$scratch"

check() {
  local mutation=$1 invariants=$2 expected=${3:-} result=0
  cat > "$model.cfg" <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS $invariants
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock "$model" > result.log 2>&1 || result=$?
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

check none 'SnapshotBeforeReady RouteBeforeReady ReadyOnlyStart FailedFinalizationRecoverable'
check early-ready SnapshotBeforeReady SnapshotBeforeReady
check route-order RouteBeforeReady RouteBeforeReady
check accept-preparing ReadyOnlyStart ReadyOnlyStart
check drop-recovery FailedFinalizationRecoverable FailedFinalizationRecoverable

model=WorkspaceGrant
check none GrantBinding
for field in request operation target status generation scope version destination; do
  check "$field" GrantBinding GrantBinding
done

cd "$root/backend"
mise x go@1.26.11 -- go test ./internal/interfaces/controllers -run '^TestRecoverPendingContextTemplate' -count=1 -timeout 1m

mise x go@1.26.11 -- go test ./pkg/auth -run '^TestWorkspaceLaunchGrant' -count=1 -timeout 1m
