# Slack posting from a session

In a Session Profile, open 認証・API 接続 → Slack 投稿 and choose a
credential source. Enter one allowed Slack channel ID per line.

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

Registered Slackbots must be active and accessible to the launch principal.
A team session uses a registered bot owned by its team.

To use the server-configured Slackbot, include `default` in the API server's
comma-separated `AGENTAPI_SLACK_POSTING_MANAGED_BOT_IDS` and configure the
server's Slack bot token. This grants profiles access to the default bot's
Slack posting capability for their configured channels. Select サーバーのデフォルト Slackbot
in the editor, or set `slackbot_id` to `default` in the API.

To use a dedicated token, create a Slackbot token Secret in the editor. The
Settings Secret uses the `slack-bot-token` tag and the `bot_token` key. The
profile stores its ID in `secret_id` in place of `slackbot_id`. The Secret is
resolved in the profile's Settings scope, including its selected Settings team.
The API checks the launch principal's access when binding and posting. On each
request it checks both the policy bound at launch and the current profile.
Revoking a channel or changing the credential reference takes effect on
subsequent calls. Additional channels require a new session. Source profiles do not contribute Slack posting access.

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

Append `?dry_run=true` to authorize and record the request without contacting
Slack. The response includes a `delivery_id`.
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
