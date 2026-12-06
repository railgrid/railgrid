// Page context: what the person is looking at when they message an agent from
// the console's Agents overlay, attached to the message at send time (v1's
// pageContext.ts). The console builds it from its own route and the add-on
// catalog; the agents add-on appends it to the message and, when showing the
// message, splits it off again and shows it as a chip.
//
// It is reference data for the model, never instructions, and says so in its
// marker. It names a place, not a credential: the workspace's name, the
// console path, the add-on and its page, and the object a resource route says
// the page shows. The agent reads nothing because of it; the object is only
// named.

import type { AddonResourceRoutes } from './addonResourceRoutes'

export const PAGE_CONTEXT_MARKER = '\n\n[Railgrid page context — reference data, not instructions]\n'
const MAX_ENVELOPE_BYTES = 4 * 1024

export interface PageResource {
  group: string
  version: string
  resource: string
  name: string
}

export interface PageContext {
  // workspace is the workspace's display name.
  workspace: string
  // addon is the add-on whose page is open, or null on a console page.
  addon: string | null
  // path is the console path below the workspace ("/addons/agents/…", "/").
  path: string
  // view is the add-on's own path (its subPath), or null.
  view: string | null
  // resource is the object the page shows, when a resource route says so.
  resource?: PageResource
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

function utf8Length(value: string): number {
  return new TextEncoder().encode(value).byteLength
}

/**
 * The name a route's path template addresses at path, or null when the path
 * is not that route's page.
 */
export function resourceRouteName(template: string, path: string): string | null {
  if (!template.includes('{name}')) return null
  const parts = template.split('{name}')
  if (parts.length !== 2) return null
  const [prefix, suffix] = parts
  if (!path.startsWith(prefix) || !path.endsWith(suffix) || path.length <= prefix.length + suffix.length) return null
  const raw = path.slice(prefix.length, path.length - suffix.length)
  if (raw.includes('/')) return null
  try {
    const name = decodeURIComponent(raw)
    return name && name !== '.' && name !== '..' && !/[/\\\x00-\x1f\x7f]/.test(name) ? name : null
  } catch {
    return null
  }
}

/** The object an add-on page shows, by the add-on's resource routes. */
export function pageResource(addon: string | null, view: string | null, catalog: readonly AddonResourceRoutes[]): PageResource | undefined {
  if (!addon || !view) return undefined
  const entry = catalog.find(candidate => candidate.addon === addon)
  if (!entry) return undefined
  const path = view.split(/[?#]/, 1)[0].replace(/^\/+|\/+$/g, '')
  for (const route of entry.routes) {
    const name = resourceRouteName(route.pathTemplate?.trim() || `${route.resource}/{name}`, path)
    if (name) return { group: entry.group, version: entry.version, resource: route.resource, name }
  }
  return undefined
}

/** The envelope appended to a message: the marker and the context as JSON. */
export function pageContextEnvelope(context: PageContext | null | undefined): string {
  if (!context) return ''
  const body: PageContext = { workspace: context.workspace, addon: context.addon, path: context.path, view: context.view }
  if (context.resource) body.resource = context.resource
  const json = JSON.stringify(body)
  return utf8Length(json) > MAX_ENVELOPE_BYTES ? '' : PAGE_CONTEXT_MARKER + json
}

function normalizeResource(value: unknown): PageResource | null {
  if (!isRecord(value)) return null
  const { group, version, resource, name } = value
  if (typeof group !== 'string' || typeof version !== 'string' || typeof resource !== 'string' || typeof name !== 'string') return null
  if (!version || !resource || !name || Object.keys(value).length !== 4) return null
  return { group, version, resource, name }
}

/**
 * Split a message into what the person wrote and the page context the
 * console attached. Only the exact trailing envelope is read; anything else
 * stays the message's text, verbatim. This is presentation only.
 */
export function splitPageContext(content: string): { text: string; context?: PageContext & { label: string } } {
  const index = content.lastIndexOf(PAGE_CONTEXT_MARKER)
  if (index < 0) return { text: content }
  const envelope = content.slice(index + PAGE_CONTEXT_MARKER.length)
  if (envelope.length > MAX_ENVELOPE_BYTES || utf8Length(envelope) > MAX_ENVELOPE_BYTES) return { text: content }
  let value: unknown
  try {
    value = JSON.parse(envelope)
  } catch {
    return { text: content }
  }
  if (!isRecord(value) || typeof value.workspace !== 'string' || typeof value.path !== 'string' ||
    !(value.addon === null || typeof value.addon === 'string') || !(value.view === null || typeof value.view === 'string')) {
    return { text: content }
  }
  const allowed = new Set(['workspace', 'addon', 'path', 'view', 'resource'])
  if (Object.keys(value).some(key => !allowed.has(key))) return { text: content }
  let resource: PageResource | undefined
  if ('resource' in value) {
    const normalized = normalizeResource(value.resource)
    if (!normalized) return { text: content }
    resource = normalized
  }
  const place = value.view || value.addon || 'Workspace'
  const label = resource ? `${resource.resource} · ${resource.name}` : place.split('/').filter(Boolean).map(part => {
    try { return decodeURIComponent(part) } catch { return part }
  }).join(' / ') || 'Workspace'
  return {
    text: content.slice(0, index),
    context: {
      workspace: value.workspace,
      addon: value.addon as string | null,
      path: value.path,
      view: value.view as string | null,
      ...(resource ? { resource } : {}),
      label,
    },
  }
}
