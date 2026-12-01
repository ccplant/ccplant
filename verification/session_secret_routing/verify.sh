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

cd "$repo_root/verification/session_secret_routing"
tlc=(mise exec java@temurin-21 -- java -XX:+UseParallelGC -cp "$jar" tlc2.TLC -cleanup -deadlock SessionSecretRouting.tla)
"${tlc[@]}" -config good.cfg

for mutation in token generation inactive stale-capability expand list-value resurrect; do
	  cfg=".mutation-${mutation}.cfg"
  output="$(mktemp)"
  printf 'CONSTANT Broken = "%s"\nSPECIFICATION Spec\nINVARIANT TypeOK\nINVARIANT RouteHasSingleOwner\nINVARIANT CapabilityIsLaunchSnapshot\nINVARIANT NoInactiveDisclosure\nINVARIANT MetadataIsWriteOnly\nINVARIANT NoResurrection\nINVARIANT AuthorizedDisclosure\n' "$mutation" >"$cfg"
	  if "${tlc[@]}" -config "$cfg" >"$output" 2>&1; then
    rm -f "$cfg" "$output"
    echo "$mutation unexpectedly satisfied the XSM-06 invariants" >&2
    exit 1
  fi
  if ! grep -Eq 'Invariant (CapabilityIsLaunchSnapshot|NoInactiveDisclosure|MetadataIsWriteOnly|NoResurrection|AuthorizedDisclosure) is violated' "$output"; then
    cat "$output" >&2
    rm -f "$cfg" "$output"
    echo "$mutation failed without the expected XSM-06 counterexample" >&2
    exit 1
  fi
  rm -f "$cfg" "$output"
done

cd "$repo_root/backend"
mise exec -- go test -race ./internal/interfaces/controllers ./internal/infrastructure/repositories ./internal/infrastructure/services \
  -run 'SessionSettingsSecret|SecretCapability|SessionRouteSnapshot|DoesNotProjectProfileSecrets' -count=1
