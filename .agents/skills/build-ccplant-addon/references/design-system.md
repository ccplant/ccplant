# Addon design-system contract

An addon is cross-origin and cannot import ccplant's React primitives. Copy `frontend/src/design-system/ccplant.css` into the addon during the build and compose the equivalent framework-free classes:

- page shell: `cc-page`, `cc-page__content`, `cc-page-intro`, and its `__copy`, `__title`, `__description`, and `__actions` elements
- resources: `cc-resource-list`, `cc-resource-row`, `cc-resource-row__content`, and `cc-resource-row__actions`
- semantics: `cc-status` with `data-tone`, `cc-tag`, `cc-alert` with `data-tone`, `cc-empty` with its title and description elements
- actions: `cc-action` plus one of `cc-action--primary`, `--secondary`, `--quiet`, or `--danger`

Use native semantic HTML and accessible names around these classes. Status must have visible text in addition to its dot/color. Prefer one primary action per resource row. Render denied, loading, partial, failed, and empty states explicitly.

## Appearance v1

After validating the message source, exact parent origin, addon identity, protocol version, message type, and `appearance.version`, apply only these token names from `appearance.tokens`:

```text
--cc-color-canvas
--cc-color-surface
--cc-color-surface-subtle
--cc-color-text
--cc-color-text-muted
--cc-color-border
--cc-color-border-strong
--cc-color-accent
--cc-color-accent-hover
--cc-color-accent-soft
--cc-color-on-accent
--cc-color-info
--cc-color-success
--cc-color-warning
--cc-color-danger
--cc-radius-control
--cc-radius-surface
--cc-focus-ring
```

Do not accept arbitrary properties merely because they start with `--cc-`. Ignore unknown names and non-string values. Keep the vendored CSS defaults when the payload is missing, malformed, or uses an unsupported version. Set the local theme from the validated `color_scheme`, but never use appearance for authorization decisions.

## Release check

When the shared stylesheet changes, refresh the vendored copy deliberately and review the diff. Test light and dark appearance payloads, unsupported versions, unknown tokens, keyboard focus, narrow layout, reduced motion, and the addon's resource states. Runtime CSP must continue to use self-hosted styles only.
