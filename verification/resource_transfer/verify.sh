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
cp "$root/verification/resource_transfer/ResourceTransfer.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > ResourceTransfer.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS KnownOwner SingleCopy NoLossOnCommit AuthorizationRequired DryRunIsReadOnly ReplacementIsFenced SecretPreserved BothOwnersAuthorized OwnershipChangeIsExplicit ProfileCopyPreservesSource ProfileCopyPreservesSecret ProfileCopyDetachesPersonalRefs ProfileCopyIsAuthorized
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock ResourceTransfer > result.log 2>&1 || result=$?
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
check stale-owner-guard ReplacementIsFenced
check authorization-guard AuthorizationRequired
check target-authorization-guard BothOwnersAuthorized
check ownership-marker OwnershipChangeIsExplicit
check dry-run-write DryRunIsReadOnly
check loss-on-commit NoLossOnCommit
check duplicate-on-commit SingleCopy
check secret-loss SecretPreserved
check profile-copy-source-loss ProfileCopyPreservesSource
check profile-copy-secret-loss ProfileCopyPreservesSecret
check profile-copy-reference-leak ProfileCopyDetachesPersonalRefs
check profile-copy-authorization ProfileCopyIsAuthorized

cd "$root/backend"
mise x go@1.26.11 clang@23.1.6 -- env CGO_ENABLED=1 CC=clang go test -race \
  ./internal/usecases/resource_transfer ./internal/infrastructure/repositories \
  -run 'Transfer|Ownership|DeleteCreate' -count=1 -timeout 3m
