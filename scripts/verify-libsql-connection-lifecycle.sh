#!/usr/bin/env bash
set -euo pipefail

repo_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
model_dir="$repo_dir/formal/libsql_connection_lifecycle"
cache_dir="${XDG_CACHE_HOME:-/tmp}/ccplant-tla/v1.7.4"
jar="$cache_dir/tla2tools.jar"
jar_sha256="936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88"

pool_source="$repo_dir/backend/internal/infrastructure/libsqlpool/pool.go"
max_open=$(awk '/RemoteMaxOpenConnections =/ {print $3}' "$pool_source")
if [[ "$max_open" != "16" ]]; then
  echo "model drift: RemoteMaxOpenConnections=$max_open, but TLA+ MaxOpenPerPool=16" >&2
  exit 1
fi
if ! grep -q '76977fa761de' "$repo_dir/backend/go.mod"; then
  echo "model drift: backend/go.mod no longer pins verified driver commit 76977fa761de" >&2
  exit 1
fi

mkdir -p "$cache_dir"
if [[ ! -f "$jar" ]] || [[ "$(sha256sum "$jar" | awk '{print $1}')" != "$jar_sha256" ]]; then
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar -o "$jar.tmp"
  echo "$jar_sha256  $jar.tmp" | sha256sum -c -
  mv "$jar.tmp" "$jar"
fi

run_tlc() {
  local config=$1
  mise x java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC \
    -cleanup -deadlock -workers auto -config "$config" LibSQLConnectionLifecycle.tla
}

cd "$model_dir"
run_tlc LibSQLConnectionLifecycle.cfg

broken_output=$(mktemp)
trap 'rm -f "$broken_output"' EXIT
if run_tlc LibSQLConnectionLifecycleBroken.cfg >"$broken_output" 2>&1; then
  echo "broken asynchronous-close model unexpectedly passed" >&2
  exit 1
fi
if ! grep -q 'Invariant StreamsOwnedByPhysical is violated' "$broken_output"; then
  echo "broken model failed without the expected stream-ownership counterexample" >&2
  cat "$broken_output" >&2
  exit 1
fi

echo "Verified: synchronous close respects the 80/128 connection budget."
echo "Mutation check: asynchronous close violates stream ownership as expected."
