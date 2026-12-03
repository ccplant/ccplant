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

go_bin=$(cd "$repo_dir/backend" && mise which go)
cli_deps=$(cd "$repo_dir/backend" && CGO_ENABLED=0 "$go_bin" list -deps ./cmd/ccplant)
if grep -qx 'github.com/tursodatabase/go-libsql' <<<"$cli_deps"; then
  echo "dependency drift: ccplant CLI imports go-libsql" >&2
  exit 1
fi
server_deps=$(cd "$repo_dir/backend" && CGO_ENABLED=1 "$go_bin" list -deps ./cmd/ccplant-server)
if ! grep -qx 'github.com/tursodatabase/go-libsql' <<<"$server_deps"; then
  echo "dependency drift: ccplant-server does not import go-libsql" >&2
  exit 1
fi

binary_dir=$(mktemp -d)
trap 'rm -rf "$binary_dir"' EXIT
(cd "$repo_dir/backend" && CGO_ENABLED=0 "$go_bin" build -o "$binary_dir/ccplant" ./cmd/ccplant)
(cd "$repo_dir/backend" && CGO_ENABLED=1 "$go_bin" build -o "$binary_dir/ccplant-server" ./cmd/ccplant-server)
cli_help=$($binary_dir/ccplant --help)
server_help=$($binary_dir/ccplant-server --help)
if grep -Eq '^[[:space:]]+(server|kv-store)[[:space:]]' <<<"$cli_help"; then
  echo "command drift: ccplant exposes a CGO-backed server or kv-store command" >&2
  exit 1
fi
if ! grep -Eq '^[[:space:]]+kv-store[[:space:]]' <<<"$server_help"; then
  echo "command drift: ccplant-server does not expose kv-store maintenance" >&2
  exit 1
fi
if ! "$binary_dir/ccplant-server" kv-store --help >/dev/null; then
  echo "command drift: ccplant-server kv-store is not executable" >&2
  exit 1
fi
if ! "$binary_dir/ccplant-server" server --help >/dev/null; then
  echo "command drift: ccplant-server no longer accepts the rollout compatibility alias" >&2
  exit 1
fi

driver_dir=$(cd "$repo_dir/backend" && "$go_bin" list -m -f '{{.Dir}}' github.com/tursodatabase/go-libsql)
if ! sed -n '/func (c \*conn) Close() error {/,/^}/p' "$driver_dir/libsql.go" | grep -q 'C.libsql_disconnect(c.nativePtr)'; then
  echo "driver drift: native connection close is no longer synchronous" >&2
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
trap 'rm -rf "$binary_dir"; rm -f "$broken_output"' EXIT
if run_tlc LibSQLConnectionLifecycleBroken.cfg >"$broken_output" 2>&1; then
  echo "broken asynchronous-close model unexpectedly passed" >&2
  exit 1
fi
if ! grep -q 'Invariant ConnectionsOwnedByPhysical is violated' "$broken_output"; then
  echo "broken model failed without the expected stream-ownership counterexample" >&2
  cat "$broken_output" >&2
  exit 1
fi

echo "Verified: synchronous native close respects the 80/128 connection budget."
echo "Verified: ccplant excludes go-libsql while ccplant-server includes it."
echo "Verified: remote kv-store maintenance is exposed only by ccplant-server."
echo "Mutation check: asynchronous native close violates connection ownership as expected."
