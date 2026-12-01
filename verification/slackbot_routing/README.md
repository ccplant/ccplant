# SlackBot shared-credential routing state machine

`SlackBotRouting.tla` models two SlackBot definitions sharing one Slack
credential and one channel while owning disjoint user allowlists.

Implementation mapping:

- `PickEvent`: `SlackSocketWorker` receives one event for the credential group.
- `Route`: `resolveBotBySettingsSecret`, `botMatchesEvent`, and
  `uniqueMatchingBot` select at most one eligible SlackBot.
- `ValidateAmbiguousConfig`: `SlackBotController.validateUnambiguousRouting`
  rejects a create, update, or resume that overlaps another active bot in the
  same credential group.
- `deliveries`: `processEvent` replaces the credential-group key with the
  selected SlackBot ID before creating or reusing a session.

The checked invariants require that routing never selects an ineligible bot,
never delivers an event more than once, drops unmatched users, and delivers
every event with exactly one eligible bot. The verifier also confirms that the
model checker rejects channel-only routing, dropping the second user's route,
duplicate delivery, and accepting an overlapping configuration.

Run `./verification/slackbot_routing/verify.sh`.
