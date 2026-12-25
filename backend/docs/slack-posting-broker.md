# Slack posting from a session

In a Session Profile, configure one CCPlant Slackbot and the Slack channel IDs
the session may post to.

```json
{
  "config": {
    "slack_posting": {
      "slackbot_id": "ccplant-slackbot-id",
      "allowed_channel_ids": ["C0123456789"]
    }
  }
}
```

The bot must be active and accessible to the launch principal. A team session
uses a bot owned by its team. On each request the API checks both the policy
bound at launch and the current profile. Revoking a channel or changing the
bot takes effect on subsequent calls. Additional channels require a new
session. Source profiles do not contribute Slack posting access.

Provisioner installs the embedded `ccplant-slack-posting` skill at startup
for sessions with a Unix broker.

Use the provisioner Unix socket from inside the session:

```sh
curl --unix-socket "${AGENTAPI_PROXY_ENDPOINT#unix://}" \
  -H 'Content-Type: application/json' \
  --data '{"channel":"C0123456789","text":"Deployment completed"}' \
  http://unix/slack/api/chat.postMessage
```

The API resolves the bot token from an owner-scoped Settings secret or a bot-owned credential.
For a managed Slackbot using the API deployment credential, set the comma-separated
`AGENTAPI_SLACK_POSTING_MANAGED_BOT_IDS` on the API. The broker executes
`chat.postMessage` synchronously and supports Slack JSON fields such as
`blocks`, `attachments`, and `thread_ts`.

Append `?dry_run=true` to authorize and record the request without resolving the
credential or contacting Slack. The response includes a `delivery_id`.
Every admitted request also returns its ID in `X-CCPlant-Slack-Delivery-ID`.

```sh
curl --unix-socket "${AGENTAPI_PROXY_ENDPOINT#unix://}" \
  "http://unix/slack/deliveries/$delivery_id"
```

Delivery records are visible to the originating live session. Slack posting
requires a SQL-backed application store and writes to
`agentapi_slack_posting_deliveries`, independently of
the automatic reply outbox. Records contain the session, bot, channel, time,
dry-run flag, and delivery outcome. They omit the message body and credentials.
A `pending` record can survive an API interruption after Slack receives a
request. The broker does not automatically retry a potentially delivered post.
