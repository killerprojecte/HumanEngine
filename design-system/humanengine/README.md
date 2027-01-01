# HumanEngine design system

This console uses [UI UX Pro Max](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill) and Nuxt UI. The exact upstream source is pinned in [the design command](../../scripts/ui-ux-pro-max.sh). It runs only at design time, with no service, runtime dependency, or external font request.
The project skill entry is available in `.agents/skills/ui-ux-pro-max`.

- Read [MASTER](MASTER.md) for the shared design and light palette, and [DARK](DARK.md) for the dark operations palette.
- Read the generated [Nuxt UI](NUXT-UI.md) and [UX](UX.md) selections. For page or interaction changes, run a relevant search before editing. Keep any page-specific guidance in this directory.
- The output includes marketing patterns. This existing app uses only the console-relevant patterns: a responsive sidebar and navbar, a shared page header, clear surfaces, readable data, visible focus, and truthful status. There is no sales funnel, decorative animation, or hero carousel.
- Use the generated color and spacing tokens through `app/assets/css/main.css`. Body text uses the generated Fira Sans and technical headings/terminal text use Fira Code. Fonts are self-hosted with system fallbacks for Chinese.
- Keep existing routes, requests, wire types, mutation guards, and translations intact while restyling. Verify the base theme and edited screens in both modes.

```sh
npm run ui:design
scripts/ui-ux-pro-max.sh "admin dashboard navigation responsive" --stack nuxt-ui
scripts/ui-ux-pro-max.sh "visible keyboard focus touch targets" --domain ux
```

The optional `UI_PRO_MAX_SOURCE` points to a clean local checkout of the pinned revision. No design-system files are regenerated as part of normal app boot or builds.

## Administrative interaction review

The pinned tool's Nuxt UI and UX searches inform these interaction changes:

- **Submit Feedback** and **Loading Buttons**: keep the settings result next to the save button and prevent duplicate writes; after a scene write is unconfirmed, offer verification where the failure occurred.
- **Empty States**: distinguish unavailable data from a successful empty result. A missing overview or sticker metadata endpoint should not hide independent results.
- **Table Handling**, **Horizontal Scroll**, and **Long Token Wrapping**: keep model-call measurements in a named, keyboard-focusable scroll region; keep editor buttons available on small viewports without forcing page-wide horizontal scrolling.

The Fira Sans and Fira Code Latin WOFF2 files are unchanged OFL-licensed assets from
`@fontsource/fira-sans@5.3.0` and `@fontsource/fira-code@5.3.0`. Only used weights
are stored in `app/assets/fonts`. The licenses are in `public/licenses`. This keeps
fonts independent of the application dependency lock used by the Go parity fixtures.

## Chat reply trace

The pinned tool's **Modal Dialog Focus**, **Touch Friendly**, **Error Recovery**
and Nuxt UI overlay and skeleton guidance inform the click-to-load trace. Keep a
labeled dialog with keyboard dismissal and return focus to its message action.
Increase the action's touch target on narrow screens, show distinctly empty and
retryable error states, and put long diagnostic references behind a disclosure.
Do not prefetch a lookup for each message.

For decision content, the pinned **Heading Hierarchy**, **Line Length** and
**Truncation** guidance surface the actual participation reason and Planner
strategy before execution timing, wrap long language intact, and put detailed
claims, references and constraints behind an accessible disclosure. Claims are
labeled as selected by the Planner rather than independently verified.

## Runtime console diagnostics

The pinned UI UX Pro Max **Error Recovery**, **Error Messages** and **Horizontal
Scroll** guidance keeps each console row short, makes the failure code visible
without opening a panel, and moves technical details into the expanded row. The
related-events action resets filters that would hide the other steps. Turn,
request, batch and trace IDs wrap on narrow screens. A WARN outcome summary
links to its root without showing another error panel.

## Memory workspace

Pinned Nuxt UI and UX queries for responsive data, status, empty states, and
disclosure informed the memory workspace. Keep conclusions, conversation-scoped
experiences, and learning operations separately navigable. Show data provenance
and revision clocks near the record, and distinguish an unavailable or disabled
view from a valid empty result. The learning queue is a timestamped snapshot;
message counters are not model-call counters. On mobile, controls retain touch
targets, wrap safely, and preserve visible keyboard focus.

The learning queue uses a short disclosure for source admission. Its log link
prefills the existing local search instead of adding a second status panel or
exposing message bodies. Keep the default view focused on queue counts, and
retain a textual explanation and full-sized touch target on mobile.

## Reranker and interpersonal social state

Pinned Nuxt UI and UX guidance for **Submit Feedback**, **Loading Buttons**,
**Empty States**, **Visible Keyboard Focus**, and **Touch Targets** informs
`RerankerSettings.vue` (under model routes) and `MemorySocialState.vue` (under
memory activity):

- Keep save feedback and sanitized connectivity probe diagnostics adjacent to
  the action buttons, disable duplicate submissions while writes or probes are
  in flight, and never echo raw secret values or upstream error bodies.
- Distinguish loading (`USkeleton`), transport failure (`UAlert` with retry),
  and empty interpersonal state (`people`, `openLoops`, `episodeAnchor`), using
  `tabular-nums`, keyboard-focusable horizontal table wrappers, and `min-h-11`
  mobile touch targets.
