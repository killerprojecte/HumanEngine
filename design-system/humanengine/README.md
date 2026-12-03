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
