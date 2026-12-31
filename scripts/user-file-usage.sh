#!/bin/sh
# Run inside the existing trusted read boundary. Never forward parser diagnostics.
set -eu
case ${1-} in
stored)
  jq -es '
    def present: type == "string" and length > 0;
    def count_files:
      (.data // {}) as $data |
      if ($data | type) != "object" then error("invalid data") else
        [ $data | keys[] | select(test("^(0|-?[1-9][0-9]*)\\.id$"))
          | rtrimstr(".id") as $i
          | select(($data[.] | present) and ($data[$i + ".path"] | present))
        ] | length
      end;
    if length != 1 or (.[0].items | type) != "array" or
       ((.[0].metadata.continue // "") != "") then error("incomplete list") else
      {user_files_stored: ([.[0].items[]
        | select(.metadata.labels["agentapi.proxy/user-files"] == "true"
                 and (.metadata.name | startswith("agentapi-user-files-"))
                 and .metadata.deletionTimestamp == null)
        | count_files] | add // 0)}
    end
  ' 2>/dev/null || { echo "Invalid or incomplete user file snapshot" >&2; exit 1; }
  ;;
launch)
  awk '
    /\[K8S_SESSION\] user_files_embedded=[0-9]+$/ {
      sub(/^.*=/, "")
      reads++
      total += $0
      if ($0 > 0) positive++
    }
    /\[K8S_SESSION\] Warning: user_files_load_failed$/ { failures++ }
    END {
      printf "{\"reads\":%d,\"positive\":%d,\"user_files_embedded\":%d,\"failures\":%d}\n", reads, positive, total, failures
    }'
  ;;
*) echo "usage: user-file-usage.sh stored|launch" >&2; exit 2 ;;
esac
