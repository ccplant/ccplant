# Production Slack worker token incident (2026-12-04)

Production Slack events stopped being consumed after Slack Socket Mode handling
moved into the shared worker process. The SlackBot resource remained active and
offline event simulation continued to admit messages, but the Fly API and
worker did not receive the dedicated `AGENTAPI_SLACK_WORKER_TOKEN`. With that
token empty, the worker intentionally did not start its Slack Socket Manager.

The production deployment fix keeps this restricted token separate from the
generic worker control token, publishes the same value to the API and worker,
and verifies both worker configuration and authenticated access to
`/internal/slack-worker/slackbots` after deployment.

Relevant verification layers are:

- `api.integration.slackbot-state-machine` for paused/active event admission;
- `api.integration.slack-worker-authorization` for the internal API boundary;
- production deployment verification for the dedicated token and restricted
  API handshake;
- a real Slack mention after deployment for Socket Mode delivery.
