# `@railgrid/embed` Host Bridge & Auth Reference

Install `"@railgrid/embed": "^0.1.0"` in the frontend `package.json`.

## Connecting and syncing theme, mode, and props

```ts
import { connectRailgridEmbed } from '@railgrid/embed';

const embed = connectRailgridEmbed();

embed.onInit((state) => {
  // state = { surface, mode, theme, blockId, widgetId, props }
  applyTheme(state.theme);
  applyProps(state.props);
});

embed.onThemeChange((theme) => {
  // Syncs live when the Railgrid host switches between 'light' and 'dark'
  applyTheme(theme);
});

embed.onPropsChange((props) => {
  // Updated live when the Document author edits widget config in the drawer
  applyProps(props);
});

// Observe root container size and report clamped heights (120..1400px)
const stopAutoHeight = embed.enableAutoHeight(document.getElementById('widget-root') ?? undefined);
```

## Proposing structured prose back to a Document

Widgets never mutate Document content silently. Call `proposeSummary(markdown, title?)` (max **16 KiB** UTF-8 Markdown) when the user explicitly clicks a "Summarize to document" action; the Document host opens a human-reviewed proposal card with **Accept** / **Dismiss**.

## Standalone & Railgrid Auth compatibility

- Always check `embed.isEmbedded` before hiding page-level navigation chrome so the route remains usable when opened standalone.
- `railgrid-access-proxy` serves private production Projects inside iframes using `SameSite=None; Partitioned` cookies (`__Host-railgrid-app-session` and `__Host-railgrid-app-auth`). Keep API calls same-origin (`/api/...`) and verify identity server-side with `@railgrid/auth-node` as usual; never store or pass bearer tokens in URLs or `postMessage`.
