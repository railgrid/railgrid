---
name: railgrid-embed
description: Make a Railgrid Project embeddable as widgets or routes inside Documents and Slides with railgrid-embed.json and @railgrid/embed.
tags: [apps, ui, slides]
---

Use this guide whenever building or updating an App Studio Project that will be embedded inside Railgrid Documents or Slides.

## How Railgrid embedding works

1. **Zero-config fallback:** Any promoted Project can already be embedded whole (`/`) or by relative route (`/reports/q4`) once promoted to production (`apps__promote_project`).
2. **Declared widgets (`railgrid-embed.json`):** Add `railgrid-embed.json` at the repository root to declare named widgets, routes, default heights, and a typed scalar `props` configuration schema. The platform validates `railgrid-embed.json` when you promote to production.
3. **Host bridge (`@railgrid/embed`):** Connect the frontend to `railgrid.embed.v1` so the widget automatically adapts to `light` / `dark` themes, resizes to fit its content cleanly without nested scrollbars, reacts to configured `props`, and optionally emits human-reviewed summary proposals (`proposeSummary`).

## Workflow

1. Read `manifest.md` for the exact `railgrid-embed.json` v1 schema, bounds, and route restrictions.
2. Read `bridge.md` for wiring `@railgrid/embed` (`connectRailgridEmbed`, `enableAutoHeight`, `onThemeChange`, `onPropsChange`, `proposeSummary`), standalone fallback, and `@railgrid/auth-node` iframe cookie considerations.
3. Design each widget route so it renders cleanly at compact embed widths without redundant outer navigation chrome when `embed.isEmbedded` is `true`, while still functioning when opened directly at its standalone production URL.
4. Sync to the development sandbox (`apps__sync_development`), verify the widget route renders and adapts to both themes, and promote (`apps__promote_project`) so Documents/Slides pick up the validated `railgrid-embed.json`.
