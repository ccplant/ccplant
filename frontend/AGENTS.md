# Frontend implementation rules

## Resource UI

All newly added resource screens and resource-list surfaces must use the ccplant design system in `src/design-system`. Import the React primitives from `@/design-system` instead of recreating their layout and states with page-local Tailwind classes.

- Wrap full pages with `cc-page` and `cc-page__content`, and use `PageIntro` for the title, description, and page actions.
- Render collections with `ResourceList` and `ResourceRow`. Use `StatusPill`, `Tag`, `Alert`, `EmptyState`, and `actionClass` for their corresponding semantics.
- Keep status text visible; color alone must not communicate state. Keep one primary action per row and do not give destructive actions persistent primary emphasis.
- Put resource-specific content inside the primitives. If a new screen cannot be expressed with the existing contract, extend `src/design-system/ccplant.css` and `components.tsx` first and document the reusable behavior in `docs/guide/design-system.md`; do not introduce a parallel page-local component system.
- Preserve the design system's mobile targets, focus states, reduced-motion behavior, and light/dark tokens. New semantic styling belongs in `--cc-*` tokens rather than literal colors in resource screens.

Independently deployed addons cannot import the core React primitives. They must vendor `src/design-system/ccplant.css`, use its framework-free `cc-*` class contract, and apply only the allowlisted appearance tokens supplied by the trusted addon shell. Follow `.agents/skills/build-ccplant-addon/SKILL.md` for addon work.
