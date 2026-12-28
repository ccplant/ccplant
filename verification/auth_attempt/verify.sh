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
cp "$root/verification/auth_attempt/AuthAttempt.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 invariants=$2 expected=${3:-} provider=${4:-antigravity} result=0
  cat > AuthAttempt.cfg <<CFG
CONSTANTS Broken = "$mutation"
          Provider = "$provider"
SPECIFICATION Spec
INVARIANTS $invariants
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock AuthAttempt > result.log 2>&1 || result=$?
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

check none 'TerminalStable TokenBinding LiveAuthorization ExclusiveSave'
check none 'TerminalStable TokenBinding LiveAuthorization ExclusiveSave' "" codex
check terminal TerminalStable TerminalStable
check token TokenBinding TokenBinding
check ttl LiveAuthorization LiveAuthorization
check cas TerminalStable TerminalStable
check reservation ExclusiveSave ExclusiveSave
check release-on-error ExclusiveSave ExclusiveSave
# The independent boundary model checks substitution at issuance and retry.
cp "$root/verification/auth_attempt/CodexGrant.tla" .
for field in none request owner scope attempt manager provider payload operation; do
  cat > CodexGrant.cfg <<CFG
CONSTANT Broken = "$field"
INIT Init
NEXT Use
INVARIANT Bound
CFG
  result=0
  mise x java@temurin-21 -- java -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock CodexGrant > grant.log 2>&1 || result=$?
  if [[ "$field" == none && "$result" == 0 ]]; then
    echo "CodexGrant Bound passed"
  elif [[ "$field" != none && "$result" != 0 ]] && rg -Fq 'Invariant Bound is violated' grant.log; then
    echo "$field rejected by Bound"
  else
    cat grant.log
    exit 1
  fi
done

cd "$root/backend"
mise x go@1.26.11 -- go test ./pkg/auth ./internal/interfaces/controllers ./internal/infrastructure/repositories -run '^Test(CodexDeviceAuth|DeviceAuth|Antigravity|AuthAttempt|CodexAuthAttempt)' -count=1 -timeout 1m
