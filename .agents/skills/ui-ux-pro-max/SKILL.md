---
name: ui-ux-pro-max
description: Use the pinned upstream UI UX Pro Max engine to design, implement, or review HumanEngine frontend visuals and interactions.
---

# UI UX Pro Max for HumanEngine

Use this project adapter to run the upstream design engine rather than inventing a palette, typography system, or component style.

1. Read `design-system/humanengine/README.md`, `MASTER.md`, and `DARK.md`.
2. For a system-wide change, use `npm run ui:design` to run the pinned upstream generator. For a page or component, query `scripts/ui-ux-pro-max.sh "<intent>" --stack nuxt-ui`; add a relevant `--domain ux`, `--domain chart`, or other domain query when needed.
3. Implement the relevant output with Nuxt UI and the design tokens. Keep design work separate from runtime API or backend changes.
4. Check both themes, focus, touch targets, and responsive layouts before reporting completion. Do not claim browser checks that you could not run.
