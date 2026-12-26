---
name: ccplant-slack-posting
description: Post authorized messages, thread replies, and rich messages to Slack from a CCPlant session, or dry-run a post and inspect its delivery record.
---

Use the session's provisioner socket. The Session Profile selects the Slackbot and allowed channel IDs. Use the Slack channel ID provided for the task and send the usual Slack JSON. Ask for the channel ID if it is unknown.

```sh
case "${AGENTAPI_PROXY_ENDPOINT:-}" in
  unix:///*) socket=${AGENTAPI_PROXY_ENDPOINT#unix://} ;;
  *) printf '%s\n' 'CCPlant provisioner socket is unavailable' >&2; exit 1 ;;
esac
curl -sS --unix-socket "$socket" -H 'Content-Type: application/json' \
  --data-binary @message.json 'http://unix/slack/api/chat.postMessage?dry_run=true'
```

Put `channel` and `text` in `message.json`. Include `blocks` or `attachments` for rich formatting and `thread_ts` for a thread reply. Leave bot selection and authentication to CCPlant.

A successful dry-run returns `ok: true` and a `delivery_id`. Retrieve its record from the same session.

```sh
curl -sS --unix-socket "$socket" "http://unix/slack/deliveries/$delivery_id"
```

For an authorized live post, call the same POST endpoint without the dry-run query. Confirm Slack returned `ok: true`. A 403 indicates the broker denied the request. For a timeout or other uncertain result, check the delivery record before considering another post. Live responses include the delivery ID in `X-CCPlant-Slack-Delivery-ID` when a record was created.

When the profile grants full Slack Web API access via a settings secret, use
GET or POST on `http://unix/slack/api/<method>` with Slack's usual parameters
and content type. CCPlant supplies authentication. Do not use the posting
dry-run flag in this mode. For file uploads, call `files.getUploadURLExternal`
through the socket, upload the file directly to the returned Slack URL, then
call `files.completeUploadExternal` through the socket. For SDKs that need an
HTTP base URL, use the loopback URL printed by `ccplant client slack-proxy`.
