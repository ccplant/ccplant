#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
cache="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$cache/tla2tools-1.8.0.jar"
mkdir -p "$cache"
scratch=$(mktemp -d)
trap 'find "$scratch" -depth -delete' EXIT
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar -o "$scratch/tla2tools.jar"
  mv "$scratch/tla2tools.jar" "$jar"
fi
cp "$root/verification/scope_authorization/ScopeAuthorization.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} status=0
  cat > ScopeAuthorization.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANTS TeamOwnershipPrecedesCreator TypedTokenIsolation ScopeEvidenceRequired MissingTeamOwnerDenied
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 ScopeAuthorization > result.log 2>&1 || status=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$status" == 0 ]]
  elif [[ "$status" != 0 ]] && rg -Fq "Invariant $expected is violated" result.log; then
    printf '%s rejected by %s\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check none
check creator-precedes-team TeamOwnershipPrecedesCreator
check missing-team-owner MissingTeamOwnerDenied
check cross-domain TypedTokenIsolation
check missing-target ScopeEvidenceRequired
check bypass TypedTokenIsolation

cd "$root/backend"
mise x go@1.26.11 -- go test ./pkg/authzscope ./pkg/auth ./internal/infrastructure/kvstore -run 'ScopeAuthorization|TestEncryptedStore|TestTeamConfigStorage|TestAuthorizationContext' -count=1
