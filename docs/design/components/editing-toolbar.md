---
{"schema":1,"id":"design.components.editing-toolbar","title":"Editing toolbar controls","kind":"component","status":"draft","authority":{"design":"normative","implementation":"reference"},"implementation":{"state":"planned","notes":"Shared EditorToolbar, ToggleButton, SegmentedControl, and ColorSwatchPicker live in PortalKit Vue."},"appliesTo":["provider-portals","portalkit"],"owner":"design-system","canonicalSource":[{"path":"docs/design/components/editing-toolbar.md#editing-toolbar-controls","role":"design"},{"path":"provider-sdk/portalkit-vue/EditorToolbar.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/ToggleButton.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/SegmentedControl.vue","role":"implementation"},{"path":"provider-sdk/portalkit-vue/ColorSwatchPicker.vue","role":"implementation"}],"verification":{"state":"unverified","checks":[{"kind":"review","ref":"Toolbar component contract review","status":"not-run"}]},"relatedDocuments":[{"id":"design.patterns.authoring-workbench","relation":"implements"},{"id":"design.foundations.geometry","relation":"prerequisite"},{"id":"design.accessibility.interaction","relation":"see-also"}]}
---

# Editing toolbar controls

## Purpose

Provide accessible, Violet-Circuit-aligned toolbar containers, toggle buttons,
segmented mode switches, and content color pickers for workplace authoring
providers.

## Use when

Building persistent second-row formatting/insert toolbars (`EditorToolbar`),
inspector mode switches (`SegmentedControl`), pressed formatting states
(`ToggleButton`), or user-data text/fill color grids (`ColorSwatchPicker`).

## Avoid when

Do not use `EditorToolbar` for top-level page actions (use `EditorHeader`) or
section navigation (use `Tabs`). Do not use `ColorSwatchPicker` for UI chrome
tokens.

## Anatomy and variants

- **`EditorToolbar`:** `role="toolbar"` container with grouped actions, subtle
  vertical separators, and horizontal scroll on narrow viewports.
- **`ToggleButton`:** button with `aria-pressed`; pressed state uses
  `--color-accent-subtle` and `--color-accent` without glow.
- **`SegmentedControl`:** mutually exclusive radio-like control group styled at
  `12px` / `500` weight, `4px` container radius, `3px` active segment radius.
- **`ColorSwatchPicker`:** grid of content color tokens with **Default** first,
  driven by `--color-content-*` variables.

## Behavior

`EditorToolbar`, `SegmentedControl`, and `ColorSwatchPicker` manage roving
keyboard focus (`ArrowLeft`, `ArrowRight`, `Home`, `End`, and 2D arrows on the
swatch grid) so each group acts as one tab stop.

## Content

Every icon-only toolbar control requires a descriptive `aria-label` (and
optional shortcut hint). Keep segmented labels short (`1–2` words).

## Layout and responsive behavior

Desktop controls target `28–32px` height (`4px` radius). Under `@media
(pointer: coarse)`, interactive targets expand to at least `44 × 44px`. Below
`640px`, `EditorToolbar` scrolls horizontally instead of wrapping across many
lines.

## Accessibility

Enforce `role="toolbar"`, `aria-pressed` on toggles, `role="radiogroup"` /
`aria-checked` (or `role="listbox"`) on segmented controls and swatch pickers,
and visible `:focus-visible` focus rings.

## Code and evidence

Canonical implementations reside in `provider-sdk/portalkit-vue/` (`EditorToolbar.vue`,
`ToggleButton.vue`, `SegmentedControl.vue`, `ColorSwatchPicker.vue`) and
`provider-sdk/portalkit/railgrid-ui.css`. Rendered verification pending.

## Related guidance

- [Authoring workbench shell](../patterns/authoring-workbench.md)
- [Geometry and radius law](../foundations/geometry.md)
