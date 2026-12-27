#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tool_dir="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$tool_dir/tla2tools-1.8.0.jar"
mkdir -p "$tool_dir"
if [[ ! -s "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar \
    --output "$jar"
fi
scratch="$(mktemp -d)"
trap 'rm -rf "$scratch"' EXIT
cp "$root/verification/session_grant/"SessionGrant.{tla,cfg} "$scratch"
cd "$scratch"

tlc() {
  mise exec java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC \
    -cleanup -deadlock -config "$1" SessionGrant
}

tlc SessionGrant.cfg
if [[ "${1:-}" == "--mutations" ]]; then
  for mutation in operation request target scope principal expired assignment generation manager registration pool runner status phase queue share lifecycle forwardedScope; do
    sed "s/\"none\"/\"$mutation\"/" SessionGrant.cfg > "$mutation.cfg"
    if tlc "$mutation.cfg" > "$mutation.log" 2>&1 || ! grep -Fq 'Invariant Bound is violated' "$mutation.log"; then
      cat "$mutation.log"
      exit 1
    fi
    echo "Detected $mutation mutation"
  done
fi
