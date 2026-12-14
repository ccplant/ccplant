#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tool_dir="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$tool_dir/tla2tools-1.8.0.jar"
mkdir -p "$tool_dir"

if [[ ! -f "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar \
    --output "$jar"
fi

cd "$repo_root/verification/session_profile_versioning"
cleanup_traces() {
  rm -f "$repo_root"/verification/session_profile_versioning/SessionProfileVersioning_TTrace_*.tla \
    "$repo_root"/verification/session_profile_versioning/SessionProfileVersioning_TTrace_*.bin
}
trap cleanup_traces EXIT
cleanup_traces
for broken in broken-retention.cfg broken-rollback.cfg; do
  output="$(mktemp)"
  if mise exec java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC \
    -cleanup -deadlock -config "$broken" SessionProfileVersioning.tla >"$output" 2>&1; then
    echo "broken model unexpectedly passed: $broken" >&2
    rm -f "$output"
    exit 1
  fi
  grep -q 'Invariant .* is violated' "$output"
  rm -f "$output"
done

mise exec java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC \
  -cleanup -deadlock -config good.cfg SessionProfileVersioning.tla

cd "$repo_root/backend"
mise exec -- go test ./internal/infrastructure/repositories \
  -run 'TestSessionProfileVersions|TestSessionProfileOwnershipTransferDropsRestorableHistory' -count=1
