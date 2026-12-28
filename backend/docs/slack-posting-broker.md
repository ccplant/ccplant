# Slack posting from a session

In a Session Profile, open 認証・API 接続 → Slack 投稿 and choose a
credential source. Enter one allowed Slack channel ID per line, or leave the
list empty to use any channel the bot can post to.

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
in the editor. In the API, set `slackbot_id` to `default`, or omit both
`slackbot_id` and `secret_id` from the `slack_posting` object.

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

## Slack Web API

To opt in, reference a dedicated Bot token in a settings secret:

```json
{"config":{"slack_posting":{"secret_id":"your-secret-id","allow_web_api":true}}}
```

Tag the secret `slack-bot-token` and store the token under `bot_token`.
Slack enforces the token's scopes and workspace permissions. This profile has
no CCPlant channel filter. Enable it before creating a session. Removing the
option from the profile revokes generic API access for existing sessions.

Send GET or POST requests to `http://unix/slack/api/<method>` over the provisioner
socket. CCPlant supplies the Slack authorization header. This endpoint accepts
Slack's JSON, form and multipart request bodies. For uploads, call
`files.getUploadURLExternal`, send the file to Slack's returned upload URL, then
call `files.completeUploadExternal` through the socket. The Bot needs
`files:write` and the session needs network access to the returned upload URL.

On Node.js 22, install `@slack/web-api` with custom Fetch support and `undici@6`.
Use the provisioner socket for Slack Web API requests. File bytes still go
directly to Slack's HTTPS upload endpoint.

```js
import { WebClient } from '@slack/web-api'
import { Agent } from 'undici'

const endpoint = process.env.AGENTAPI_PROXY_ENDPOINT
if (!endpoint?.startsWith('unix:///')) {
  throw new Error('The session provisioner socket is unavailable')
}

const dispatcher = new Agent({ connect: { socketPath: endpoint.slice('unix://'.length) } })
const slack = new WebClient(undefined, {
  slackApiUrl: 'http://unix/slack/api/',
  allowAbsoluteUrls: false,
  fetch(input, init) {
    if (new URL(input.url ?? input).origin === 'http://unix') {
      return globalThis.fetch(input, { ...init, dispatcher, redirect: 'error' })
    }
    return globalThis.fetch(input, init)
  },
})
```

Generic requests return the upstream HTTP status and payload. The delivery
records and `dry_run` option are available in channel-restricted posting mode.
