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
cp "$root/verification/network_sandbox_lifecycle/NetworkSandboxLifecycle.tla" "$scratch/"
cd "$scratch"

check() {
  local mutation=$1 expected=${2:-} result=0
  cat > model.cfg <<CFG
CONSTANT Mutation = "$mutation"
SPECIFICATION Spec
INVARIANTS UntrustedRequiresCurrentPolicy ReadyRequiresCurrentPolicy FailureNeverReady
CFG
  mise x java@temurin-21 -- java -XX:+UseParallelGC -XX:ActiveProcessorCount=2 -Xmx512m -cp "$jar" tlc2.TLC \
    -workers 1 -deadlock -config model.cfg NetworkSandboxLifecycle.tla > result.log 2>&1 || result=$?
  if [[ -z "$expected" ]]; then
    cat result.log
    [[ "$result" == 0 ]]
  elif [[ "$result" != 0 ]] && grep -Fq "Invariant $expected is violated" result.log; then
    printf '%s: %s violated\n' "$mutation" "$expected"
  else
    cat result.log
    return 1
  fi
}

check none
check deferred-start UntrustedRequiresCurrentPolicy
check stale-policy UntrustedRequiresCurrentPolicy
check ignore-failure UntrustedRequiresCurrentPolicy
check early-ready ReadyRequiresCurrentPolicy
check skip-fingerprint UntrustedRequiresCurrentPolicy
check skip-canary UntrustedRequiresCurrentPolicy
check ignore-canary-failure UntrustedRequiresCurrentPolicy
check accept-inverted-canary UntrustedRequiresCurrentPolicy

cd "$root/backend"
mise exec -- go test ./pkg/provisioner ./internal/infrastructure/services \
  -run 'Test(ConfigureNetworkFilter|SessionProcessEnvironment|BuildSandbox|BuildNFA|ResolveSandbox)' -count=1
