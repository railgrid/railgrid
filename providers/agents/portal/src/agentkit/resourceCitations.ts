// CANONICAL SOURCE — provider-sdk/agentkit. Do not edit vendored copies
// under providers/*/portal/src/agentkit/; edit here and run
// `make sync-portalkit`.

// Resource citations: an assistant links an object only when the
// conversation holds evidence that it read that exact object.
//
// Evidence is what the transcript already records — the sources a tool
// result carries (`_meta.railgrid.sources`, provider-sdk/mcpsources) and the
// resources a user attached to a message, both with the object's UID. Each
// object gets a short reference derived from its UID, and the model writes a
// name it wants linked as `[checkout](#resource=o_1a2b3c4d5e6f)`. Rendering
// looks the reference up in that evidence and the provider's declared UI route
// (`spec.serving.ui.resourceRoutes`). Anything else — an unknown reference, an
// ambiguous one, an object with no route — renders as plain text.
//
// Rendering reads nothing: no resource is listed or fetched to show a
// transcript. Each link carries the cited UID (`expectedUID`), and the host
// checks it against the object when the destination opens, however it was
// opened (click, new tab, copied link): one read, as the viewer.
//
// The backend derives the same reference (providers/agents/resulttypes
// citation.go). Both test suites check test/fixtures/resource-citation-refs.json,
// so a change to either derivation must update that fixture.

import { KubeError } from '../portalkit/kube'
import {
  resolveResourceDestination,
  withExpectedUID,
  type NavigableProviderEntry,
  type NavigationScope,
} from '../portalkit/navigation'
import { providerFetch, type ProviderFetchContext } from '../portalkit/tenant'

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
  /** Set when the evidence names the serving provider (user attachments). */
  provider?: string
  kind?: string
}

/** A cited object the viewer's portal can open. */
export interface CitedResource {
  ref: string
  object: CitedObject
  provider: string
  providerDisplayName: string
  kind: string
  label: string
  target: 'provider' | 'portal'
  path: string
  href: string
}

export interface ResourceCitationContext extends ProviderFetchContext {
  tenant?: string | null
  orgUUID?: string | null
  workspaceUUID?: string | null
}

/** Same derivation as resulttypes.ObjectCitationRef. */
export function objectCitationRef(uid: string): string {
  const hex = uid.toLowerCase().replace(/[^0-9a-f]/g, '')
  return hex.length >= 12 ? `o_${hex.slice(0, 12)}` : ''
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
    else if (existing && !existing.provider && object.provider) index.set(ref, { ...existing, ...object })
  }
  return index
}

function apiVersion(object: CitedObject): string {
  return object.group ? `${object.group}/${object.version}` : object.version
}

/** Resolve one piece of evidence to the route its provider declares. */
export function resolveCitedObject(
  ref: string,
  object: CitedObject,
  providers: readonly NavigableProviderEntry[],
  scope?: Partial<NavigationScope> | null,
): CitedResource | null {
  // Declared routes address cluster-scoped objects by name alone.
  if (object.namespace) return null
  const destination = resolveResourceDestination(
    { provider: object.provider, apiVersion: apiVersion(object), kind: object.kind, resource: object.resource, name: object.name },
    providers,
    scope,
  )
  if (!destination) return null
  const provider = destination.target === 'portal'
    ? undefined
    : providers.find(entry => entry.name === destination.provider)
  return {
    ref,
    object,
    provider: destination.provider ?? 'portal',
    providerDisplayName: provider?.displayName?.trim() || provider?.name || 'Workspace',
    kind: destination.kind,
    label: destination.label,
    target: destination.target,
    // The destination checks this UID against the object it shows.
    path: withExpectedUID(destination.path, object.uid),
    href: withExpectedUID(destination.href, object.uid),
  }
}

export interface RenderResourceCitationsOptions {
  index: ReadonlyMap<string, CitedObject | null>
  providers: readonly NavigableProviderEntry[]
  scope?: Partial<NavigationScope> | null
  /** Adds return-to-conversation context to a destination path or href. */
  decorate?: (pathOrHref: string) => string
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
  const decorate = options.decorate ?? ((value: string) => value)
  const template = document.createElement('template')
  template.innerHTML = sanitizedHTML
  const references = new Map<string, CitedResource>()
  for (const anchor of Array.from(template.content.querySelectorAll<HTMLAnchorElement>('a[href]'))) {
    const href = anchor.getAttribute('href') ?? ''
    if (!href.startsWith(CITATION_LINK_PREFIX)) continue
    const ref = href.slice(CITATION_LINK_PREFIX.length)
    const object = CITATION_REF.test(ref) ? options.index.get(ref) : undefined
    const cited = object ? resolveCitedObject(ref, object, options.providers, options.scope) : null
    if (!cited) {
      anchor.replaceWith(document.createTextNode(anchor.textContent ?? ''))
      continue
    }
    const resolved = { ...cited, path: decorate(cited.path), href: decorate(cited.href) }
    references.set(ref, resolved)
    anchor.replaceWith(citationLink(resolved, anchor.textContent ?? ''))
  }
  return { html: template.innerHTML, references: [...references.values()] }
}

function citationLink(cited: CitedResource, text: string): HTMLAnchorElement {
  const link = document.createElement('a')
  link.className = 'k-ai-resource-link'
  link.href = cited.href
  link.dataset.railgridCitation = cited.ref
  link.title = `Open ${cited.label} ${cited.object.name} in ${cited.providerDisplayName}`
  // The model chooses the wording, but the link must not claim a different
  // object than the evidence: keep its text only when it names the object.
  link.textContent = text.includes(cited.object.name) ? text : cited.object.name
  return link
}

/** Collect citation evidence from attachments on a message. */
export function citedObjectsFromAttachments(resources: readonly {
  provider?: string
  resourceRef?: { apiVersion?: string; kind?: string; resource?: string; name?: string }
  uid?: string
}[] | undefined): CitedObject[] {
  const out: CitedObject[] = []
  for (const resource of resources ?? []) {
    const ref = resource.resourceRef
    if (!resource.uid || !ref?.apiVersion || !ref.resource || !ref.name) continue
    const slash = ref.apiVersion.indexOf('/')
    out.push({
      group: slash > 0 ? ref.apiVersion.slice(0, slash) : undefined,
      version: slash > 0 ? ref.apiVersion.slice(slash + 1) : ref.apiVersion,
      resource: ref.resource,
      name: ref.name,
      uid: resource.uid,
      ...(resource.provider ? { provider: resource.provider } : {}),
      ...(ref.kind ? { kind: ref.kind } : {}),
    })
  }
  return out
}

/** Collect citation evidence from a tool receipt's sources. */
export function citedObjectsFromSources(sources: readonly { object?: Partial<CitedObject> }[] | undefined): CitedObject[] {
  const out: CitedObject[] = []
  for (const source of sources ?? []) {
    const o = source.object
    if (!o?.uid || !o.version || !o.resource || !o.name) continue
    out.push({
      ...(o.group ? { group: o.group } : {}),
      version: o.version,
      resource: o.resource,
      ...(o.namespace ? { namespace: o.namespace } : {}),
      name: o.name,
      uid: o.uid,
    })
  }
  return out
}

/**
 * Read the providers whose routes can resolve a citation: the workspace's
 * bound providers when the scope is known, else the catalog. One request per
 * scope, independent of how many resources the workspace holds.
 */
export async function fetchResourceRouteCatalog(ctx: ResourceCitationContext): Promise<NavigableProviderEntry[]> {
  const bindingPath = ctx.orgUUID && ctx.workspaceUUID
    ? `/api/orgs/${encodeURIComponent(ctx.orgUUID)}/workspaces/${encodeURIComponent(ctx.workspaceUUID)}/providers/enabled`
    : null
  const path = bindingPath ?? '/api/providers'
  const response = await providerFetch(ctx)(path)
  if (!response.ok) throw new KubeError('GET', path, response.status, null, `resource routes: ${response.status}`)
  const body = (await response.json()) as {
    items?: NavigableProviderEntry[]
    bindingsByProvider?: Record<string, { ready?: boolean; terminating?: boolean; boundProvider?: NavigableProviderEntry }>
  }
  // An org catalog can prefer a shadow provider while the workspace still
  // uses a different copy. Its mounted portal follows the binding.
  if (bindingPath) {
    return Object.values(body?.bindingsByProvider ?? {}).flatMap(binding =>
      binding.boundProvider && binding.ready !== false && !binding.terminating ? [binding.boundProvider] : [])
  }
  return Array.isArray(body?.items) ? body.items : []
}
