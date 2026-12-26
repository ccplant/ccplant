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
cp "$root/verification/profile_write_grant/ProfileWriteGrant.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 status=0
  cat > ProfileWriteGrant.cfg <<CFG
CONSTANT Broken = "$mutation"
SPECIFICATION Spec
INVARIANT CommitRequiresCurrentGrant
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 ProfileWriteGrant > result.log 2>&1 || status=$?
  if [[ "$mutation" == none ]]; then
    cat result.log
    [[ "$status" == 0 ]]
  elif [[ "$status" != 0 ]] && rg -Fq 'Invariant CommitRequiresCurrentGrant is violated' result.log; then
    printf '%s rejected by CommitRequiresCurrentGrant\n' "$mutation"
  else
    cat result.log
    return 1
  fi
}

check none
check unauthenticated
check other-request
check stale-target
check missing-operation-permission
check other-operation

cd "$root/backend"
mise x go@1.26.11 -- go test ./pkg/auth ./internal/infrastructure/repositories -run 'Profile.*Grant|SessionProfileVersion|LibSQLSessionProfile|APITokenProfilePermissionVersion' -count=1
