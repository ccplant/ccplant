# Addon broker protocol

Every addon serves its requested authority from `/.well-known/ccplant-addon.json`:

```json
{"version":1,"permissions":{"capabilities":["schedules.read"],"tag_policy":{"required":{"environment":"staging"},"visible_keys":["environment","repository"]}}}
```

ccplant fetches and normalizes this document during registration. The user approves its SHA-256 digest; capabilities and tag policy are never accepted as registration-form authority. The trusted shell fetches it again immediately before loading the iframe and refuses to start when the digest differs. Any capability or tag-policy change therefore requires a fresh approval.

The parent shell sends this after the iframe loads. `appearance` is a
non-sensitive snapshot of the ccplant design-system v1 semantic tokens; addons
may apply the custom properties without loading CSS from the ccplant origin:

```json
{"version":1,"type":"ccplant.addon.ready","addon":"repository-review","capabilities":["schedules.read"],"tag_policy":{"required":{"environment":"staging"},"visible_keys":["environment","repository"]},"scope":"operator","appearance":{"version":1,"color_scheme":"light","tokens":{"--cc-color-surface":"#ffffff","--cc-color-text":"#102a2d","--cc-color-accent":"#176b73"}}}
```

An addon request is:

```json
{"version":1,"addon":"repository-review","request_id":"unique-id","action":"instance.start","payload":{}}
```

The parent replies to the exact addon origin:

```json
{"version":1,"addon":"repository-review","request_id":"unique-id","ok":true,"result":{}}
```

Errors use `ok:false` and `error:{code,message}`. Keep each request ID stable across a retry; the shell deduplicates it.

## Actions

- `instance.start` → `{instance_id}`. No resource capability required.
- `schedules.list` with optional `{scope,team_id}`. Requires `schedules.read`.
- `schedules.create` with `{instance_id,component,resource}`. Requires `schedules.create`.
- `schedules.openchat` with `{id, start?: boolean}`. Operator only. Requires `schedules.read` and `schedules.openchat`. Opens the native chat of the caller's personal, reusable schedule under this registration. Returns only `{opened:true}` on success. If there is no chat, `start:true` can run an active recurring schedule with `schedules.create` and trusted confirmation. For one-shot schedules wait for worker execution, then retry without `start` using a fresh request ID on `chat_unavailable`. Stop polling on `chat_ended` (completed with no available chat). Never automatically resend a trigger.
- `schedules.delete` with `{id}`. Requires `schedules.delete` and trusted-shell confirmation.
- `webhooks.list` with optional `{scope,team_id}`. Requires `webhooks.read`.
- `webhooks.create` with `{instance_id,component,resource}`. Requires `webhooks.create`.
- `webhooks.delete` with `{id}`. Requires `webhooks.delete` and trusted-shell confirmation.
- `profiles.list` with optional `{scope,team_id}`. Requires `session-profiles.read`; returns only selection-safe identity fields, never profile configuration or secrets.
- `workspaces.list` with `{}`. Requires `workspaces.read`.

Create payloads may include ordinary labels, but the broker overwrites the three reserved addon labels. Schedule and webhook session configuration may not contain `environment`, `github_token`, Docker credentials, or webhook `secret`. A generated webhook secret is shown by the trusted shell and is never returned to the addon.

For a team registration, `ready` contains `scope:"team"` and its `team_id`. The broker rejects conflicting `scope` or `team_id` values, pins schedule/webhook list and create operations plus session-profile lists to the registered team, checks both registration identity and team ownership before deletion, and filters workspace responses to that team. The registration ID in `addon` and `ccplant.io/addon` is the ownership identity; display names are never authorization keys.

The broker returns minimal DTOs. Do not depend on unlisted fields from native resource APIs.

When the registration has `tag_policy`, `required` tags are added to schedule and webhook list selectors and forced onto created resources. Workspace reads are filtered by the same tags. The broker rejects addon-supplied resource tags outside `visible_keys` and removes non-visible keys from schedule labels, webhook labels, and workspace tags before returning them. The three reserved `ccplant.io/addon*` ownership labels remain visible for instance grouping. This policy applies only to addon broker traffic; native ccplant UI, CLI, and API responses are unchanged.
