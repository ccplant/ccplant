#!/usr/bin/env bash
set -euo pipefail

repo_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
model_dir="$repo_dir/formal/github-connection"
cache_dir="${XDG_CACHE_HOME:-/tmp}/ccplant-tla/v1.7.4"
jar="$cache_dir/tla2tools.jar"
sha=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88

mkdir -p "$cache_dir"
if [[ ! -f "$jar" ]] || ! echo "$sha  $jar" | sha256sum -c --status; then
  curl -fsSL https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar -o "$jar.tmp"
  echo "$sha  $jar.tmp" | sha256sum -c -
  mv "$jar.tmp" "$jar"
fi

work_dir=$(mktemp -d)
trap 'find "$work_dir" -depth -delete' EXIT
cp "$model_dir"/*.tla "$model_dir"/*.cfg "$work_dir"
cd "$work_dir"

run_tlc() {
  mise x java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC \
    -cleanup -deadlock -workers 1 -config "$2" "$1"
}

run_tlc GitHubOAuthState OAuth-login.cfg
run_tlc GitHubOAuthState OAuth-link.cfg
run_tlc GitHubBrokerLease Broker.cfg

check_mutation() {
  local module=$1 config=$2 guard=$3 invariant=$4
  sed "s/$guard = TRUE/$guard = FALSE/" "$config" > Mutation.cfg
  if run_tlc "$module" Mutation.cfg > mutation.log 2>&1; then
    echo "Mutation $guard unexpectedly passed" >&2
    return 1
  fi
  if ! grep -F "Invariant $invariant is violated" mutation.log; then
    cat mutation.log >&2
    return 1
  fi
}

check_mutation GitHubOAuthState OAuth-login.cfg RequireConsumption AtMostOneExchange
check_mutation GitHubOAuthState OAuth-link.cfg RequireMode CorrectMode
check_mutation GitHubBrokerLease Broker.cfg RequireLease LeaseStillValid
check_mutation GitHubBrokerLease Broker.cfg RequireConnection ConnectionStillValid
check_mutation GitHubBrokerLease Broker.cfg RequireIdentity PersonalIdentityStillLinked
