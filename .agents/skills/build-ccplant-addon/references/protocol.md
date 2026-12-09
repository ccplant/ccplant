# Addon broker protocol

The parent shell sends this after the iframe loads:

```json
{"version":1,"type":"ccplant.addon.ready","addon":"repository-review","capabilities":["schedules.read"]}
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
- `schedules.delete` with `{id}`. Requires `schedules.delete` and trusted-shell confirmation.
- `webhooks.list` with optional `{scope,team_id}`. Requires `webhooks.read`.
- `webhooks.create` with `{instance_id,component,resource}`. Requires `webhooks.create`.
- `webhooks.delete` with `{id}`. Requires `webhooks.delete` and trusted-shell confirmation.
- `workspaces.list` with `{}`. Requires `workspaces.read`.

Create payloads may include ordinary labels, but the broker overwrites the three reserved addon labels. Schedule and webhook session configuration may not contain `environment`, `github_token`, Docker credentials, or webhook `secret`. A generated webhook secret is shown by the trusted shell and is never returned to the addon.

The broker returns minimal DTOs. Do not depend on unlisted fields from native resource APIs.
