#!/bin/sh
set -eu
script=$(dirname "$0")/user-file-usage.sh
stored=$(sh "$script" stored <<'JSON'
{"items":[
 {"metadata":{"name":"agentapi-user-files-fixture","labels":{"agentapi.proxy/user-files":"true"}},
  "data":{"0.id":"YQ==","0.path":"Yg==","0.content":"Yw==","1.id":"YQ==","1.path":"","2.path":"Yg==","4.id":"YQ==","4.path":"Yg==","4.secret_id":"Yw=="}},
 {"metadata":{"name":"agentapi-user-files-empty","labels":{"agentapi.proxy/user-files":"true"}}},
 {"metadata":{"name":"storage"},"data":{"0.id":"YQ==","0.path":"Yg=="}}
]}
JSON
)
[ "$(echo "$stored" | jq -c .)" = '{"user_files_stored":2}' ]
if echo '{"metadata":{"continue":"private"},"items":[]}' | sh "$script" stored 2>/dev/null; then exit 1; fi
launch=$(sh "$script" launch <<'LOG'
time [K8S_SESSION] user_files_embedded=2
time [K8S_SESSION] user_files_embedded=0
time [K8S_SESSION] user_files_embedded=3
time [K8S_SESSION] Warning: user_files_load_failed
time [K8S_SESSION] Embedded 1 session profile file(s)
LOG
)
[ "$launch" = '{"reads":3,"positive":2,"user_files_embedded":5,"failures":1}' ]
