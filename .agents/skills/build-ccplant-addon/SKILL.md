---
name: build-ccplant-addon
description: Build or update a frontend-only ccplant addon that composes schedules, webhooks, and workspaces through the isolated addon capability broker. Use for addon UI, templates, catalog registration, deployment hardening, or addon protocol integration; do not use for ordinary ccplant core UI features.
---

# Build a ccplant addon

Treat the addon as independently deployable and potentially compromised. It owns its UI, templates, grouping, and partial-failure handling. It never receives ccplant credentials or calls ccplant APIs directly.

Before changing an addon, read [references/protocol.md](references/protocol.md). When working in the ccplant repository, also read `docs/guide/addons.md` and inspect `frontend/src/lib/addon-broker.ts`; the implementation is the source of truth if documentation has drifted.

## Required boundaries

- Serve the static app from a dedicated origin, preferably a separate registrable domain from ccplant and from every other addon.
- Communicate only with the parent trusted shell using the versioned `postMessage` protocol. Pin the exact parent origin; never use `*` as `targetOrigin`.
- Request the smallest catalog capability set. A read capability authorizes disclosure of its sanitized response to addon code.
- Keep resource templates in the addon. Start an instance through the broker, then reuse the broker-issued `instance_id` for its components.
- Do not accept, store, log, or message API keys, cookies, OAuth tokens, webhook secrets, environment secrets, or other credentials.
- Treat `ccplant.io/addon*` labels as broker-owned. Never infer authorization from labels.
- Handle partial creation explicitly. Track completed component requests, delete them through broker capabilities on failure when safe, and show anything that could not be cleaned up.

## Delivery

Produce a static build with a restrictive CSP: start from `default-src 'none'`, allow only self-hosted scripts/styles/assets, keep `connect-src 'none'`, set `form-action 'none'`, `object-src 'none'`, `base-uri 'none'`, and restrict `frame-ancestors` to the ccplant origin.

Pin the deployed image by digest. Use a dedicated namespace and ServiceAccount without an automounted token, Restricted Pod Security settings, read-only root filesystem, non-root execution, dropped Linux capabilities, and default-deny ingress/egress. Static addons normally require no egress.

Test the protocol client, template validation, retry/idempotency, grouping, partial cleanup, and incomplete-state rendering. Include negative tests for wrong origin, duplicate response IDs, denied capabilities, and accidental secret fields.
