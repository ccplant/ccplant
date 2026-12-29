# Addon implementation guide

An addon is an independently deployed frontend that makes tagged schedules, webhooks, and existing workspaces look like one environment-specific feature. It is not loaded into the ccplant JavaScript bundle and it does not get an API credential.

## Runtime boundary

Users enter through `/addons/<name>`. ccplant renders a trusted shell with the addon identity, publisher, and granted capabilities. The actual addon is loaded from its configured `ui_origin` in a sandboxed cross-origin iframe.

```text
ccplant /addons/repository-review
  trusted header and confirmation UI
  capability broker (owns ccplant credentials)
    └─ sandboxed iframe
       https://repository-review.addons.example.net
```

Use a different registrable domain from ccplant where possible. Do not host two addons on one origin. The shell validates both `event.source` and exact `event.origin`, and sends responses with an exact `targetOrigin`.

## Register an addon

Registration is operator-controlled configuration, not a general user-facing install operation. A system administrator can register a system-wide addon from `/admin/addons`; the registration is persisted in the application KV store and becomes visible in the catalog immediately. The Admin form accepts the browser-safe identity, exact HTTPS origin, access mode, enabled state, and an optional same-origin icon path. ccplant obtains capabilities and tag policy from the addon's permission manifest and asks the administrator to approve them. It does not accept credentials or deployment artifacts.

The addon must serve `/.well-known/ccplant-addon.json` from its exact `ui_origin`:

```json
{
  "version": 1,
  "permissions": {
    "capabilities": ["schedules.read"],
    "tag_policy": {
      "required": {"environment": "staging"},
      "visible_keys": ["environment", "repository"]
    }
  }
}
```

The backend rejects redirects, oversized documents, private-network destinations, unknown fields, unsupported capabilities, and invalid tag policies. Registration sends only the digest the user reviewed; the backend refetches the manifest and persists the normalized permissions only if that digest still matches. The trusted shell repeats this check before loading the iframe. Changing either capabilities or tag policy invalidates the approval and the addon cannot run until a team owner or administrator reviews and approves the new digest.

```yaml
addons:
  repository-review:
    enabled: true
    display_name: Repository review
    description: PRと定期実行からreview sessionを開始する
    publisher: Example Platform Team
    icon_url: /assets/addons/repository-review.svg
    ui_origin: https://repository-review.addons.example.net
    access: authenticated
    capabilities:
      - schedules.read
      - schedules.create
      - schedules.delete
      - webhooks.read
      - webhooks.create
      - webhooks.delete
      - session-profiles.read
      - workspaces.read
    tag_policy:
      required:
        environment: staging
      visible_keys:
        - environment
        - repository
    manifest_digest: <sha256-of-normalized-permission-manifest>
    artifact:
      image: ghcr.io/example/repository-review@sha256:<digest>
      signer: https://github.com/example/repository-review/.github/workflows/release.yml@refs/tags/v*
```

Enabled origins must use HTTPS, including development deployments. `icon_url` is a same-origin ccplant asset path. Unsupported or duplicate capabilities make configuration loading fail.

For immutable GitOps registration, place the same map under `backend.config.addons` in the Helm chart. A direct server deployment can use the config-file form above or set `AGENTAPI_ADDONS` to the equivalent JSON object. Changing that allowlist restarts the API deployment; those entries remain deployment-owned and cannot be edited from Admin. Admin-managed and deployment-owned registrations share the same name/origin collision boundary, and `enabled: false` is the kill switch.

### Team-owned registration

Authenticated team members with create permission can register an addon from `/addons` or `POST /team-addons`. Team registrations accept only a display name, description, and exact HTTPS UI origin. The capability list and addon tag policy come exclusively from the permission manifest and require explicit approval. They cannot provide deployment artifacts, icons, credentials, templates, an access mode, or an ownership label.

The server assigns an opaque registration ID such as `ta-…`. That ID is both the iframe protocol identity and the value of `ccplant.io/addon`; a user-supplied display name is never used for authorization. The owning `team_id` and `ui_origin` are immutable. Changing deployed code to another origin requires a new registration and therefore a new capability grant. An origin can belong to only one enabled registration, including operator registrations, so browser storage cannot become an implicit cross-team channel. If an operator later reserves an existing team origin, the operator registration takes precedence and the team registration is suppressed from the runtime catalog until it is removed. Update and delete require the corresponding current team permission, and the catalog returns a registration only to current readers of that team.

The trusted broker pins team registrations to their owning scope:

- schedule and webhook list/create calls always use `scope=team` and the registered `team_id`;
- session profile list calls use the registered team and return only selection-safe identity fields;
- conflicting scope input from the iframe is rejected;
- deletion checks the registration label, resource scope, and team ID;
- workspace disclosure is filtered to the registered team.

An optional `tag_policy` narrows this boundary without changing native ccplant authorization. `required` is a fixed tag selector: the broker adds it to schedule/webhook list calls, forces it onto created resources, requires it before deletion, and filters workspaces by it. `visible_keys` is the allowlist of ordinary label/tag keys that addon code may submit or receive. Other ordinary keys are removed from responses, while the reserved `ccplant.io/addon*` labels remain visible for grouping. A configured empty `visible_keys` list reveals no ordinary tags. Omitting `tag_policy` preserves the existing addon behavior.

Deleting a registration removes catalog access but deliberately does not cascade-delete schedules or webhooks. Those remain visible as native team resources so that removing an untrusted UI cannot destroy team data.

The `artifact` block is operator-only audit metadata and is not returned by the browser catalog. ccplant does not fetch or execute that image. Enforce the digest and signer in the addon application's own deployment admission policy; filling these fields alone does not verify a signature.

## Connect to the broker

The ready message also contains `appearance`, a versioned, non-sensitive set of
`--cc-*` semantic design tokens. Vendor `frontend/src/design-system/ccplant.css`
into the addon artifact and apply those allowlisted values locally; do not add
the ccplant origin to `style-src`. See [ccplant design system](design-system.md).

Make the trusted ccplant origin a build/deploy setting. Never infer it from an untrusted message and never use `targetOrigin: "*"`.

```ts
const parentOrigin = 'https://ccplant.example.com'
const addon = 'repository-review'
const pending = new Map<string, {
  resolve(value: unknown): void
  reject(reason: Error): void
}>()

window.addEventListener('message', (event) => {
  if (event.source !== window.parent || event.origin !== parentOrigin) return
  const message = event.data
  if (!message || message.version !== 1 || message.addon !== addon) return
  if (message.type === 'ccplant.addon.ready') return
  const request = pending.get(message.request_id)
  if (!request) return
  pending.delete(message.request_id)
  message.ok ? request.resolve(message.result) : request.reject(new Error(message.error?.message || 'Request failed'))
})

function request(action: string, payload: unknown = {}) {
  const request_id = crypto.randomUUID()
  const promise = new Promise((resolve, reject) => pending.set(request_id, { resolve, reject }))
  window.parent.postMessage({ version: 1, addon, request_id, action, payload }, parentOrigin)
  return promise
}
```

Keep a timeout around pending requests. Retry with the same request ID so the shell can deduplicate the operation.

## Compose resources

Start one logical instance, then create its components. The broker owns and overwrites reserved labels.

```ts
const { instance_id } = await request('instance.start') as { instance_id: string }

await request('schedules.create', {
  instance_id,
  component: 'daily-review',
  resource: {
    name: 'Daily repository review',
    cron_expr: '0 9 * * 1-5',
    timezone: 'Asia/Tokyo',
    session_config: {
      params: { message: 'Review open pull requests.' },
      tags: { repository: 'example/service' },
    },
  },
})
```

The resulting native resource contains:

```text
ccplant.io/addon=repository-review
ccplant.io/addon-instance=<broker-issued UUID>
ccplant.io/addon-component=daily-review
```

List operations are restricted to the current addon label. Delete operations fetch the target first, reject resources owned by another addon, and show a confirmation in trusted ccplant UI.

Supported v1 actions and payloads are maintained in `.agents/skills/build-ccplant-addon/references/protocol.md` and `frontend/src/lib/addon-broker.ts`.

## Open a native chat

An operator addon with `schedules.read` and `schedules.openchat` can return a user to a personal schedule created with `session_config.reuse_session: true`. The shell checks ownership, registration labels, required tags and direct session access. It replaces the addon page with the latest successful session's chat. The only success response is `{opened: true}`. Session IDs, routing, history, and chat content stay in ccplant.

```ts
await request('schedules.openchat', { id: schedule.id })
```

Use this read-only request on every revisit. For a one-time schedule, let the worker start the session. If the broker returns `chat_unavailable` while waiting, repeat the lookup with a fresh request ID and a bounded delay. On `chat_ended`, stop polling and direct the user to the completed schedule in ccplant. The native chat must use the current deployment’s standard proxy.

To start an active recurring schedule when no chat is available, send `{id: schedule.id, start: true}` after an explicit user action. This requires `schedules.create` and confirmation in ccplant. Allow several minutes for startup. A manual trigger can send a message to an existing session if history is unavailable. If the response is lost, check the chat without `start` before offering another manual attempt. Concurrent requests are coalesced within one shell only.

## Secret handling

Do not put secrets in addon forms or messages. The broker rejects schedule/webhook environment values, GitHub tokens, Docker credentials, and explicit webhook secrets. If webhook creation generates a secret, ccplant shows it once outside the iframe; the addon receives only `has_secret`.

Read capabilities are data-disclosure capabilities. Responses are reduced to purpose-specific DTOs, but addon code can still observe those fields. Request only the capabilities and resource types the feature needs.

## Static hosting policy

Use a restrictive response policy similar to:

```text
Content-Security-Policy:
  default-src 'none';
  script-src 'self';
  style-src 'self';
  img-src 'self' data:;
  connect-src 'none';
  form-action 'none';
  object-src 'none';
  base-uri 'none';
  frame-ancestors https://ccplant.example.com
```

The addon has no backend and normally needs no network egress. Pin the container image by digest, verify its signature/provenance at admission, run without a service-account token, and apply Restricted Pod Security plus default-deny ingress/egress policies.

## Failure and retry behavior

There is no addon parent record or cross-resource transaction. Record each created component in memory. On partial failure, delete completed components in reverse order when deletion capabilities are available. If cleanup fails, list by addon and instance labels and render the instance as incomplete instead of retrying forever.

Use stable request IDs for retries. A new `instance.start` intentionally creates a new logical instance.

## Verification checklist

- The app never reads ccplant cookies, localStorage, or API keys.
- Messages reject the wrong source, origin, addon name, version, and unknown request ID.
- The deployment CSP has `connect-src 'none'` and an exact `frame-ancestors` origin.
- Templates cannot serialize credential-bearing fields.
- Partial creation and failed cleanup remain visible.
- The image is digest-pinned and signature policy rejects an unapproved signer.
- The workload has no service-account token or unnecessary ingress/egress.
