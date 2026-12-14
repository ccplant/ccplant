---
name: build-ccplant-addon
description: Build or update a frontend-only ccplant addon that composes schedules, webhooks, and workspaces through the isolated addon capability broker. Use for addon UI, templates, catalog registration, deployment hardening, or addon protocol integration; do not use for ordinary ccplant core UI features.
---

# Build a ccplant addon

Treat the addon as independently deployable and potentially compromised. It owns its UI, templates, grouping, and partial-failure handling. It never receives ccplant credentials or calls ccplant APIs directly.

Before changing an addon, read [references/protocol.md](references/protocol.md). For any addon UI work, also read [references/design-system.md](references/design-system.md). When working in the ccplant repository, read `docs/guide/addons.md` and inspect `frontend/src/lib/addon-broker.ts`; the implementation is the source of truth if documentation has drifted.

## Required boundaries

- Serve the static app from a dedicated origin, preferably a separate registrable domain from ccplant and from every other addon.
- Communicate only with the parent trusted shell using the versioned `postMessage` protocol. Pin the exact parent origin; never use `*` as `targetOrigin`.
- Request the smallest catalog capability set. A read capability authorizes disclosure of its sanitized response to addon code.
- Keep resource templates in the addon. Start an instance through the broker, then reuse the broker-issued `instance_id` for its components.
- Do not accept, store, log, or message API keys, cookies, OAuth tokens, webhook secrets, environment secrets, or other credentials.
- Treat `ccplant.io/addon*` labels as broker-owned. Never infer authorization from labels.
- Handle partial creation explicitly. Track completed component requests, delete them through broker capabilities on failure when safe, and show anything that could not be cleaned up.

## Design-system contract

- Every new or updated addon UI uses the ccplant design system. Vendor `frontend/src/design-system/ccplant.css` into the static artifact at build time and use its framework-free `cc-*` classes; never load styles from the ccplant origin at runtime.
- Treat the vendored CSS version as part of the addon release. Validate `appearance.version`, then apply only the exact v1 token names listed in the design-system reference. Unknown names and malformed values are ignored. The CSS defaults remain the fallback when appearance is absent or unsupported.
- Follow the same resource rail used by native screens: page intro, resource list/row, visible status text, tags, alerts, empty state, and a single primary row action. Extend the shared contract before inventing a parallel resource-card language.
- Appearance is presentation-only. Never use theme values or color scheme to infer identity, capability, scope, or authorization.

## Delivery

Produce a static build with a restrictive CSP: start from `default-src 'none'`, allow only self-hosted scripts/styles/assets, keep `connect-src 'none'`, set `form-action 'none'`, `object-src 'none'`, `base-uri 'none'`, and restrict `frame-ancestors` to the ccplant origin.

Pin the deployed image by digest. Use a dedicated namespace and ServiceAccount without an automounted token, Restricted Pod Security settings, read-only root filesystem, non-root execution, dropped Linux capabilities, and default-deny ingress/egress. Static addons normally require no egress.

Test the protocol client, template validation, retry/idempotency, grouping, partial cleanup, incomplete-state rendering, appearance-version fallback, and exact token allowlisting. Include negative tests for wrong origin, duplicate response IDs, denied capabilities, accidental secret fields, and unknown appearance tokens.
