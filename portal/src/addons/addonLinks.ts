// Links from an add-on's page to another page of the workspace, for the
// add-ons' bundles (imported as @portal/addons/addonLinks). A link is a real
// <a href> (open in a new tab, copy the address) whose plain click the
// console's router follows instead of reloading the console.
//
// With a host that predates hrefFor/navigateTo the href is derived from the
// add-on's own basePath, and a click is an ordinary link.

import type { AddonContext, AddonTarget } from './addonContext'

type LinkContext = Pick<AddonContext, 'basePath'> & Partial<Pick<AddonContext, 'hrefFor' | 'navigateTo'>>

// isPlainClick is a primary click without a modifier: one the page may take
// over. Anything else (middle-click, cmd/ctrl-click) is the browser's.
export function isPlainClick(event: MouseEvent): boolean {
  return !event.defaultPrevented && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey
}

function fallbackHref(ctx: LinkContext, target: AddonTarget): string | null {
  const base = (ctx.basePath ?? '').replace(/\/+$/, '')
  const workspace = base.replace(/\/addons\/[^/]+$/, '')
  if (!workspace || workspace === base) return null
  if ('console' in target) return target.console === 'mcp' ? `${workspace}/settings/workspaces/mcp` : workspace
  const path = (target.path ?? '').replace(/^\/+/, '')
  return path ? `${workspace}/addons/${target.addon}/${path}` : `${workspace}/addons/${target.addon}`
}

// addonTargetHref is target's address, or undefined when the console refuses
// it (render the link without an href).
export function addonTargetHref(ctx: LinkContext | null | undefined, target: AddonTarget): string | undefined {
  if (!ctx) return undefined
  const href = ctx.hrefFor ? ctx.hrefFor(target) : fallbackHref(ctx, target)
  return href ?? undefined
}

// followAddonTarget takes over a plain click on a link to target and has the
// console navigate there. Other clicks, and every click on an older host, are
// left to the browser.
export function followAddonTarget(ctx: LinkContext | null | undefined, target: AddonTarget, event: MouseEvent, options?: { replace?: boolean }): void {
  if (!ctx?.navigateTo || !isPlainClick(event)) return
  // A link that opens elsewhere (target="_blank") is left to open there.
  const anchor = event.currentTarget as { target?: unknown } | null
  if (anchor && typeof anchor.target === 'string' && anchor.target && anchor.target !== '_self') return
  event.preventDefault()
  ctx.navigateTo(target, options)
}
