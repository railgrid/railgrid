// Canonical: portal/src/agentkit (the console). Add-on bundles import it from source as @portal/agentkit/...

// Resource citations: an assistant links an object only when the
// conversation holds evidence that it read that exact object.
//
// Evidence is what the transcript already records: the sources a tool
// result carried (`_meta.railgrid.sources`, pkg/addons/sdk/mcpsources), which
// the engine keeps on the call's tool item, each with the object's UID. Each
// object gets a short reference derived from its UID, and the model writes a
// name it wants linked as `[checkout](#resource=o_1a2b3c4d5e6f)`. Rendering
// looks the reference up in that evidence and in the resource routes of the
// workspace's add-ons (Addon spec.ui.resourceRoutes, handed over by the host
// as AddonContext.resourceRoutes). Anything else — an unknown reference, an
// ambiguous one, a namespaced object, an object no add-on page shows —
// renders as plain text.
//
// Rendering reads nothing: no resource is listed or fetched to show a
// transcript. Each link carries the cited UID (`expectedUID`), so the
// destination can tell the object it shows from the one that was cited.
//
// The engine derives the same reference (mcpsources.CitationRef). Both test
// suites read pkg/addons/sdk/mcpsources/testdata/resource-citation-refs.json,
// so a change to either derivation must update that fixture.

import type { AddonContext, AddonTarget } from '../addons/addonContext'
import type { AddonResourceRoutes } from '../addons/addonResourceRoutes'
import { addonTargetHref } from '../addons/addonLinks'
import { AGENT_THREAD_ORIGIN_QUERY, agentThreadReturnPath } from '../portalkit/navigation'

export const CITATION_LINK_PREFIX = '#resource='
const CITATION_REF = /^o_[0-9a-f]{12}$/

/** The object identity recorded as evidence in the transcript. */
export interface CitedObject {
  group?: string
  version: string
  resource: string
  namespace?: string
  name: string
  uid: string
  /** Human-readable title supplied by the tool source (`sources[i].label`). */
  label?: string
}

/** A cited object the viewer's console can open. */
export interface CitedResource {
  ref: string
  object: CitedObject
  /** The add-on whose page shows it, and how the catalog names it. */
  addon: string
  addonDisplayName: string
  /** The resource in the singular, for a link's title. */
  label: string
  /** Where it opens: an add-on target and its href. */
  target: AddonTarget & { addon: string; path: string }
  href: string
}

/** The part of the host's context citations use. */
export type ResourceCitationContext = Pick<AddonContext, 'basePath'> & Partial<Pick<AddonContext, 'hrefFor' | 'navigateTo' | 'resourceRoutes'>>

/** Same derivation as mcpsources.CitationRef. */
export function objectCitationRef(uid: string): string {
  const hex = uid.toLowerCase().replace(/[^0-9a-f]/g, '')
  return hex.length >= 12 ? `o_${hex.slice(0, 12)}` : ''
}

/** Human-readable name for a cited object: its tool-supplied label, or its resource name. */
export function citedObjectDisplayName(object: Pick<CitedObject, 'name' | 'label'>): string {
  return object.label?.trim() || object.name
}

/**
 * Index evidence by reference. Two different objects behind one reference
 * (a 48-bit prefix collision) make it ambiguous, and it renders as text.
 */
export function indexCitedObjects(objects: Iterable<CitedObject>): Map<string, CitedObject | null> {
  const index = new Map<string, CitedObject | null>()
  for (const object of objects) {
    if (!object?.uid || !object.name || !object.resource || !object.version) continue
    const ref = objectCitationRef(object.uid)
    if (!ref) continue
    const existing = index.get(ref)
    if (existing === undefined) index.set(ref, object)
    else if (existing && existing.uid !== object.uid) index.set(ref, null)
    else if (existing && object.label && existing.label !== object.label) index.set(ref, { ...existing, label: object.label })
  }
  return index
}

/**
 * The query parameter naming the exact object (by UID) a destination was
 * opened to show.
 */
export const EXPECTED_UID_QUERY = 'expectedUID'
const objectUID = /^[0-9a-fA-F][0-9a-fA-F-]{10,62}[0-9a-fA-F]$/

export function isObjectUID(value: unknown): value is string {
  return typeof value === 'string' && objectUID.test(value)
}

/** Tag a destination path with the UID of the object it is expected to show. */
export function withExpectedUID(path: string, uid: string): string {
  if (!isObjectUID(uid)) return path
  const [pathname, search] = path.split('?', 2)
  const query = new URLSearchParams(search)
  query.set(EXPECTED_UID_QUERY, uid)
  return `${pathname}?${query}`
}

/** Tag a destination path with the validated agent thread route to return to. */
export function withThreadReturn(path: string, returnTo?: string): string {
  const safe = agentThreadReturnPath(returnTo)
  if (!safe) return path
  const [pathname, search] = path.split('?', 2)
  const query = new URLSearchParams(search)
  query.set(AGENT_THREAD_ORIGIN_QUERY, safe)
  return `${pathname}?${query}`
}

/** Keep a cited name and drop its `#resource=o_...` link target for plain-text copy. */
export function stripResourceCitations(source: string): string {
  if (!source || !source.includes(CITATION_LINK_PREFIX)) return source
  return source.replace(/\[([^\]\n]{1,256})\]\(#resource=o_[0-9a-f]{12}\)/g, '$1')
}

/** A template is plain segments, one of which holds {name}. */
export function isResourcePathTemplate(template: string): boolean {
  return template.includes('{name}') && template.replace(/\{name\}/g, 'name').split('/')
    .every(segment => segment.match(/^[a-zA-Z0-9_~-][a-zA-Z0-9._~-]*$/)?.[0] === segment)
}

function isResourcePathName(name: string): boolean {
  return !!name && name !== '.' && name !== '..' && !/[/%\\\x00-\x1f\x7f]/.test(name)
}

export function expandPathTemplate(template: string, name: string): string | null {
  if (!isResourcePathTemplate(template) || !isResourcePathName(name)) return null
  return template.replace(/\{name\}/g, encodeURIComponent(name))
}

function singular(resource: string): string {
  if (resource.endsWith('ies')) return `${resource.slice(0, -3)}y`
  if (resource.endsWith('sses')) return resource.slice(0, -2)
  if (resource.endsWith('s')) return resource.slice(0, -1)
  return resource
}

/** Resolve one piece of evidence to the add-on page that shows it. */
export function resolveCitedObject(
  ref: string,
  object: CitedObject,
  catalog: readonly AddonResourceRoutes[],
  ctx?: ResourceCitationContext | null,
  returnTo?: string,
): CitedResource | null {
  // Routes address cluster-scoped objects by name alone.
  if (object.namespace) return null
  for (const entry of catalog) {
    const route = entry.routes.find(candidate =>
      candidate.resource === object.resource && ((candidate.group ?? entry.group) || '') === (object.group || ''))
    if (!route) continue
    const path = expandPathTemplate(route.pathTemplate?.trim() || `${route.resource}/{name}`, object.name)
    if (!path) continue
    const target = { addon: entry.addon, path: withThreadReturn(withExpectedUID(path, object.uid), returnTo) }
    const href = ctx ? addonTargetHref(ctx, target) : undefined
    if (!href) continue
    return {
      ref,
      object,
      addon: entry.addon,
      addonDisplayName: entry.displayName || entry.addon,
      label: singular(object.resource),
      target,
      href,
    }
  }
  return null
}

export interface RenderResourceCitationsOptions {
  index: ReadonlyMap<string, CitedObject | null>
  catalog: readonly AddonResourceRoutes[]
  ctx?: ResourceCitationContext | null
  returnTo?: string
}

export interface RenderedResourceCitations {
  html: string
  references: CitedResource[]
}

/**
 * Strip model-authored attributes that would spoof a resolved citation. Call
 * from DOMPurify's `afterSanitizeAttributes` hook.
 */
export function stripForgedResourceCitationAttributes(node: Element): void {
  node.removeAttribute('data-railgrid-citation')
  node.classList.remove('k-ai-resource-link', 'k-ai-resource-chip')
}

/**
 * Turn `[text](#resource=o_…)` links in sanitized HTML into links to the
 * cited object, or into plain text when the reference does not resolve.
 */
export function renderResourceCitations(sanitizedHTML: string, options: RenderResourceCitationsOptions): RenderedResourceCitations {
  if (!sanitizedHTML || !sanitizedHTML.includes(CITATION_LINK_PREFIX) || typeof document === 'undefined') {
    return { html: sanitizedHTML, references: [] }
  }
  const template = document.createElement('template')
  template.innerHTML = sanitizedHTML
  const references = new Map<string, CitedResource>()
  for (const anchor of Array.from(template.content.querySelectorAll<HTMLAnchorElement>('a[href]'))) {
    const href = anchor.getAttribute('href') ?? ''
    if (!href.startsWith(CITATION_LINK_PREFIX)) continue
    const ref = href.slice(CITATION_LINK_PREFIX.length)
    const object = CITATION_REF.test(ref) ? options.index.get(ref) : undefined
    const cited = object ? resolveCitedObject(ref, object, options.catalog, options.ctx, options.returnTo) : null
    if (!cited) {
      anchor.replaceWith(document.createTextNode(anchor.textContent ?? ''))
      continue
    }
    references.set(ref, cited)
    anchor.replaceWith(citationLink(cited, anchor.textContent ?? ''))
  }
  return { html: template.innerHTML, references: [...references.values()] }
}

function citationLink(cited: CitedResource, text: string): HTMLAnchorElement {
  const link = document.createElement('a')
  const displayName = citedObjectDisplayName(cited.object)
  const label = cited.object.label?.trim()
  link.className = 'k-ai-resource-link'
  link.href = cited.href
  link.dataset.railgridCitation = cited.ref
  link.title = `Open ${cited.label} ${displayName} in ${cited.addonDisplayName}`
  // The model chooses the wording, but the link must not claim a different
  // object than the evidence: keep its text only when it names the object
  // (by label or resource name), upgrading a bare resource name to its label.
  const trimmed = text.trim()
  if (label && trimmed === cited.object.name) {
    link.textContent = label
  } else if (trimmed.includes(cited.object.name) || (label && trimmed.includes(label))) {
    link.textContent = text
  } else {
    link.textContent = displayName
  }
  return link
}

/** Collect citation evidence from a tool item's recorded sources. */
export function citedObjectsFromSources(sources: unknown): CitedObject[] {
  const out: CitedObject[] = []
  if (!Array.isArray(sources)) return out
  for (const source of sources) {
    const s = source && typeof source === 'object' ? source as { label?: unknown; object?: Partial<CitedObject> } : undefined
    const o = s?.object
    if (!o || typeof o !== 'object') continue
    if (typeof o.uid !== 'string' || typeof o.version !== 'string' || typeof o.resource !== 'string' || typeof o.name !== 'string') continue
    if (!o.uid || !o.version || !o.resource || !o.name) continue
    const label = typeof s?.label === 'string' ? s.label.trim() : ''
    out.push({
      ...(typeof o.group === 'string' && o.group ? { group: o.group } : {}),
      version: o.version,
      resource: o.resource,
      ...(typeof o.namespace === 'string' && o.namespace ? { namespace: o.namespace } : {}),
      name: o.name,
      uid: o.uid,
      ...(label ? { label } : {}),
    })
  }
  return out
}

/**
 * Collect the evidence of a transcript: the sources on its tool items that
 * settled without error. Items are the engine's (pkg/addons/ai/assistant
 * Item); only tool_call items carry sources.
 */
export function citedObjectsFromItems(items: Iterable<{ type?: string; status?: string; data?: unknown }>): CitedObject[] {
  const out: CitedObject[] = []
  for (const item of items) {
    if (item?.type !== 'tool_call' || item.status !== 'completed') continue
    const data = item.data && typeof item.data === 'object' ? item.data as { sources?: unknown; error?: unknown } : null
    if (!data || data.error === true) continue
    out.push(...citedObjectsFromSources(data.sources))
  }
  return out
}
