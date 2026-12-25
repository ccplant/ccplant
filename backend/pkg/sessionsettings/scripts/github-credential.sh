
[ "${1:-get}" = "get" ] || exit 0
repository=""
while IFS='=' read -r key value && [ -n "$key" ]; do
  [ "$key" = "path" ] && repository="${value%.git}"
done
token=$(broker_token "$repository")
printf 'username=x-access-token\npassword=%s\n\n' "$token"
