#!/usr/bin/env bash
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
tool_dir="${XDG_CACHE_HOME:-/tmp}/ccplant-formal-tools"
jar="$tool_dir/tla2tools-1.8.0.jar"
metadata_dir="$(mktemp -d)"
trap 'rm -rf -- "$metadata_dir"' EXIT
mkdir -p "$tool_dir"

if [[ ! -f "$jar" ]]; then
  curl --fail --location --silent --show-error \
    https://github.com/tlaplus/tlaplus/releases/download/v1.8.0/tla2tools.jar \
    --output "$jar"
fi

cd "$repo_root/verification/github_team_authorization"
tlc=(mise exec java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC -cleanup -deadlock -noGenerateSpecTE -metadir "$metadata_dir" GitHubTeamAuthorization.tla)
"${tlc[@]}" -config good.cfg

output="$(mktemp)"
if "${tlc[@]}" -config broken-injected-exact.cfg >"$output" 2>&1; then
  rm -f "$output"
  echo "broken model unexpectedly preserved the authorization boundary" >&2
  exit 1
fi
if ! grep -Eq "Invariant (SelectedTeamsHaveGitHubEvidence|GrantedAuthorityIsEvidenceBacked) is violated" "$output"; then
  cat "$output" >&2
  rm -f "$output"
  echo "broken model failed without the expected authorization counterexample" >&2
  exit 1
fi
rm -f "$output"

cd "$repo_root/backend"
mise exec -- go test ./pkg/auth \
  -run 'TestGitHubAuthProvider_(WildcardIntegration|WildcardAuthorizationEvidenceBoundary)$' \
  -count=1
