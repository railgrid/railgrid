// CANONICAL SOURCE — provider-sdk/agentkit. Do not edit vendored copies
// under providers/*/portal/src/agentkit/; edit here and run
// `make sync-portalkit`.

import { createKubeClient, KubeError, type KubeObject, type KubeResourceRef } from '../portalkit/kube'
import {
  CORE_RESOURCE_ROUTES,
  resolveResourceDestination,
  type NavigableProviderEntry,
  type NavigationScope,
  type UIResourceRoute,
} from '../portalkit/navigation'
import { providerFetch, type ProviderFetchContext } from '../portalkit/tenant'

export interface NavigableResourceEntry {
  provider: string
  providerDisplayName: string
  apiVersion: string
  kind: string
  resource: string
  name: string
  uid?: string
  target: 'provider' | 'portal'
  path: string
  href: string
  label: string
}

export interface TurnResourceHint {
  provider?: string
  apiVersion?: string
  kind: string
  resource?: string
  name: string
}

export interface ResourceDiscoveryContext extends ProviderFetchContext {
  tenant?: string | null
  orgUUID?: string | null
  workspaceUUID?: string | null
}

export interface AnnotateResourceReferencesOptions {
  resources: readonly NavigableResourceEntry[]
  turnResources?: readonly TurnResourceHint[]
}

export interface AnnotatedResourceReferencesResult {
  html: string
  references: NavigableResourceEntry[]
}

const RESOURCE_NAME_TOKEN = /^[a-z0-9](?:[-a-z0-9.]{0,251}[a-z0-9])?$/
const QUALIFIED_MENTION = /\b([A-Z][A-Za-z0-9]{1,62})\/([a-z0-9](?:[-a-z0-9.]{0,251}[a-z0-9])?)\b/g
const BARE_TOKEN = /\b([a-z0-9](?:[-a-z0-9.]{2,251}[a-z0-9])?)\b/g

// Common English / config words that should never auto-link in bare prose
// even if a user happens to name a resource after them.
const BARE_PROSE_STOPWORDS = new Set([
  'admin', 'agent', 'agents', 'app', 'apps', 'auth', 'build', 'chat', 'code',
  'config', 'connection', 'connections', 'core', 'create', 'data', 'database',
  'default', 'delete', 'dev', 'edge', 'edges', 'error', 'false', 'file', 'files',
  'get', 'git', 'help', 'http', 'https', 'info', 'instance', 'instances', 'json',
  'kcp', 'kind', 'kube', 'kubernetes', 'list', 'logs', 'main', 'mcp', 'model',
  'models', 'name', 'namespace', 'none', 'null', 'org', 'portal', 'prod',
  'production', 'project', 'projects', 'provider', 'providers', 'ready', 'repo',
  'repository', 'repositories', 'resource', 'resources', 'root', 'run', 'runs',
  'server', 'service', 'services', 'settings', 'skill', 'skills', 'staging',
  'status', 'system', 'template', 'templates', 'test', 'tool', 'tools', 'true',
  'update', 'user', 'users', 'view', 'web', 'webhook', 'webhooks', 'workspace',
])

const CACHE_TTL_MS = 30_000

/**
 * Strip any model-authored attributes or classes that could spoof a verified
 * resource link. Call from DOMPurify's `afterSanitizeAttributes` hook.
 */
export function stripForgedResourceReferenceAttributes(node: Element): void {
  node.removeAttribute('data-railgrid-resource-provider')
  node.removeAttribute('data-railgrid-resource-target')
  node.removeAttribute('data-railgrid-resource-kind')
  node.removeAttribute('data-railgrid-resource-name')
  node.removeAttribute('data-railgrid-resource-path')
  node.classList.remove('k-ai-resource-link', 'k-ai-resource-link__kind', 'k-ai-resource-chip')
}

interface RouteTarget {
  provider: string
  providerDisplayName: string
  route: UIResourceRoute
}

function routeTargetsFromProviders(providers: readonly NavigableProviderEntry[]): RouteTarget[] {
  const targets: RouteTarget[] = []
  for (const coreRoute of CORE_RESOURCE_ROUTES) {
    targets.push({ provider: 'portal', providerDisplayName: 'Workspace', route: coreRoute })
  }
  for (const provider of providers) {
    if (provider.ready === false) continue
    const routes = provider.serving?.ui?.resourceRoutes ?? []
    for (const route of routes) {
      if (!route.apiVersion || !route.kind || !route.resource) continue
      targets.push({
        provider: provider.name,
        providerDisplayName: provider.displayName?.trim() || provider.name,
        route,
      })
    }
  }
  return targets
}

async function listTargetResources(
  ctx: ResourceDiscoveryContext,
  target: RouteTarget,
  providers: readonly NavigableProviderEntry[],
  scope: NavigationScope,
): Promise<NavigableResourceEntry[]> {
  const tenant = ctx.tenant?.trim() || ''
  if (!tenant) return []
  const separator = target.route.apiVersion.indexOf('/')
  const ref: KubeResourceRef = separator > 0
    ? {
        group: target.route.apiVersion.slice(0, separator),
        version: target.route.apiVersion.slice(separator + 1),
        resource: target.route.resource,
      }
    : { group: '', version: target.route.apiVersion, resource: target.route.resource }

  const client = createKubeClient({ fetch: providerFetch(ctx), cluster: tenant })
  const list = await client.list<KubeObject>(ref)
  const out: NavigableResourceEntry[] = []
  for (const item of list.items ?? []) {
    const name = typeof item?.metadata?.name === 'string' ? item.metadata.name.trim() : ''
    if (!name) continue
    const dest = resolveResourceDestination(
      {
        provider: target.provider,
        apiVersion: target.route.apiVersion,
        kind: target.route.kind,
        resource: target.route.resource,
        name,
      },
      providers,
      scope,
    )
    if (!dest) continue
    out.push({
      provider: target.provider,
      providerDisplayName: target.providerDisplayName,
      apiVersion: target.route.apiVersion,
      kind: target.route.kind,
      resource: target.route.resource,
      name,
      ...(typeof item.metadata?.uid === 'string' ? { uid: item.metadata.uid } : {}),
      target: dest.target,
      path: dest.path,
      href: dest.href,
      label: dest.label,
    })
  }
  return out
}

interface ResourceDiscoveryResult {
  entries: NavigableResourceEntry[]
  retryable: boolean
}

interface ResourceDiscoverySnapshot {
  scopeKey: string
  suppliedCatalog?: readonly NavigableProviderEntry[]
  lists: Map<string, { checkedAt: number; entries: NavigableResourceEntry[] }>
  catalog?: { checkedAt: number; providers: readonly NavigableProviderEntry[] }
  pending?: Promise<ResourceDiscoveryResult | undefined>
  result?: ResourceDiscoveryResult
}

function retryableResourceRead(error: unknown): boolean {
  if (error instanceof KubeError) {
    return error.status === 408 || error.status === 429 || error.status >= 500
  }
  return !(error instanceof Error && error.name === 'AbortError')
}

/** One discovery owner per chat surface. Reset when its authority changes. */
export function createNavigableResourceDiscovery() {
  let current: ResourceDiscoverySnapshot | undefined

  async function readSnapshot(
    snapshot: ResourceDiscoverySnapshot,
    ctx: ResourceDiscoveryContext,
    providersArg?: readonly NavigableProviderEntry[],
  ): Promise<ResourceDiscoveryResult | undefined> {
    const now = Date.now()
    let providers = providersArg ?? snapshot.catalog?.providers
    if (!providersArg && (!snapshot.catalog || now - snapshot.catalog.checkedAt >= CACHE_TTL_MS)) {
      try {
        const response = await providerFetch(ctx)('/api/providers')
        if (!response.ok) throw new KubeError('GET', '/api/providers', response.status, null, '')
        const body = (await response.json()) as { items?: NavigableProviderEntry[] }
        providers = Array.isArray(body?.items) ? body.items : []
        snapshot.catalog = { checkedAt: Date.now(), providers }
      } catch (error) {
        if (snapshot !== current) return
        return retryableResourceRead(error)
          ? { entries: snapshot.result?.entries ?? [], retryable: true }
          : { entries: [], retryable: false }
      }
    }
    if (snapshot !== current || !providers) return

    const scope: NavigationScope = {
      orgUUID: ctx.orgUUID ?? null,
      workspaceUUID: ctx.workspaceUUID ?? null,
    }
    const targets = new Map(routeTargetsFromProviders(providers).map(target => [JSON.stringify(target), target]))
    for (const key of snapshot.lists.keys()) {
      if (!targets.has(key)) snapshot.lists.delete(key)
    }

    const results = await Promise.all([...targets].map(async ([key, target]) => {
      const previous = snapshot.lists.get(key)
      if (previous && now - previous.checkedAt < CACHE_TTL_MS) return { entries: previous.entries, retryable: false }
      try {
        const entries = await listTargetResources(ctx, target, providers, scope)
        snapshot.lists.set(key, { checkedAt: Date.now(), entries })
        return { entries, retryable: false }
      } catch (error) {
        if (retryableResourceRead(error)) return { entries: previous?.entries ?? [], retryable: true }
        snapshot.lists.set(key, { checkedAt: Date.now(), entries: [] })
        return { entries: [], retryable: false }
      }
    }))
    if (snapshot !== current) return
    const entries = new Map<string, NavigableResourceEntry>()
    for (const result of results) {
      for (const entry of result.entries) entries.set(resourceKey(entry), entry)
    }
    return { entries: [...entries.values()], retryable: results.some(result => result.retryable) }
  }

  function reset(): void {
    current = undefined
  }

  function read(ctx: ResourceDiscoveryContext, providers?: readonly NavigableProviderEntry[]) {
    const scopeKey = JSON.stringify([ctx.tenant, ctx.orgUUID, ctx.workspaceUUID])
    if (!current || current.scopeKey !== scopeKey) {
      current = { scopeKey, suppliedCatalog: providers, lists: new Map() }
    } else if (current.suppliedCatalog !== providers) {
      current = { scopeKey, suppliedCatalog: providers, lists: new Map(current.lists) }
    }
    const snapshot = current
    return snapshot.pending ??= readSnapshot(snapshot, ctx, providers).then(result => {
      if (snapshot !== current) return
      snapshot.result = result
      return result
    }).finally(() => {
      snapshot.pending = undefined
    })
  }

  return { read, reset }
}

function resourceKey(entry: NavigableResourceEntry): string {
  return JSON.stringify([entry.provider, entry.apiVersion, entry.kind, entry.resource, entry.name])
}

function isTurnVerified(entry: NavigableResourceEntry, turnResources: readonly TurnResourceHint[]): boolean {
  return turnResources.some(
    (hint) =>
      hint.name === entry.name &&
      hint.kind === entry.kind &&
      (!hint.provider || hint.provider === entry.provider) &&
      (!hint.apiVersion || hint.apiVersion === entry.apiVersion) &&
      (!hint.resource || hint.resource === entry.resource),
  )
}

function resolveCandidate(
  candidates: readonly NavigableResourceEntry[] | undefined,
  turnResources: readonly TurnResourceHint[],
): NavigableResourceEntry | null {
  if (!candidates?.length) return null
  if (candidates.length === 1) return candidates[0]
  const turnMatches = candidates.filter(candidate => isTurnVerified(candidate, turnResources))
  return turnMatches.length === 1 ? turnMatches[0] : null
}

function buildResourceLinkElement(doc: Document, entry: NavigableResourceEntry, showKindBadge: boolean): HTMLAnchorElement {
  const link = doc.createElement('a')
  link.className = 'k-ai-resource-link'
  link.href = entry.href
  link.dataset.railgridResourceProvider = entry.provider
  link.dataset.railgridResourceTarget = entry.target
  link.dataset.railgridResourceKind = entry.kind
  link.dataset.railgridResourceName = entry.name
  link.dataset.railgridResourcePath = entry.path
  link.title = `${entry.label} · ${entry.name} (${entry.providerDisplayName})`

  if (showKindBadge) {
    const kindSpan = doc.createElement('span')
    kindSpan.className = 'k-ai-resource-link__kind'
    kindSpan.textContent = entry.label
    link.append(kindSpan)
  }
  const nameSpan = doc.createElement('span')
  nameSpan.textContent = entry.name
  link.append(nameSpan)
  return link
}

/**
 * Post-sanitization DOM matcher that turns verified platform resource mentions
 * (`Kind/name`, backticked `name`, or unambiguous turn-verified names) into
 * semantic `<a class="k-ai-resource-link">` anchors and returns the unique
 * matched resources for the turn summary strip.
 */
export function annotateResourceReferences(
  sanitizedHTML: string,
  options: AnnotateResourceReferencesOptions,
): AnnotatedResourceReferencesResult {
  if (!sanitizedHTML || !options.resources.length || typeof document === 'undefined') {
    return { html: sanitizedHTML, references: [] }
  }

  const turnResources = options.turnResources ?? []
  const byKindAndName = new Map<string, NavigableResourceEntry[]>()
  const byName = new Map<string, NavigableResourceEntry[]>()

  for (const entry of options.resources) {
    const knKey = `${entry.kind.toLowerCase()}\u0000${entry.name}`
    const qualified = byKindAndName.get(knKey) ?? []
    qualified.push(entry)
    byKindAndName.set(knKey, qualified)
    const list = byName.get(entry.name) ?? []
    list.push(entry)
    byName.set(entry.name, list)
  }

  const matched = new Map<string, NavigableResourceEntry>()
  const recordMatch = (entry: NavigableResourceEntry) => {
    const key = resourceKey(entry)
    if (!matched.has(key)) matched.set(key, entry)
  }

  const template = document.createElement('template')
  template.innerHTML = sanitizedHTML

  // 1. Check single-token inline <code> elements (outside <pre>, <a>, <button>).
  for (const codeEl of Array.from(template.content.querySelectorAll('code'))) {
    if (codeEl.closest('pre, a, button, script, style')) continue
    const raw = (codeEl.textContent ?? '').trim()
    if (!raw) continue

    // Qualified `Kind/name` inside backticks
    const slash = raw.indexOf('/')
    if (slash > 0 && slash < raw.length - 1) {
      const kindPart = raw.slice(0, slash)
      const namePart = raw.slice(slash + 1)
      if (/^[A-Z][A-Za-z0-9]{1,62}$/.test(kindPart) && RESOURCE_NAME_TOKEN.test(namePart)) {
        const hit = resolveCandidate(byKindAndName.get(`${kindPart.toLowerCase()}\u0000${namePart}`), turnResources)
        if (hit) {
          recordMatch(hit)
          codeEl.replaceWith(buildResourceLinkElement(document, hit, true))
        }
      }
      continue
    }

    if (!RESOURCE_NAME_TOKEN.test(raw)) continue
    const hit = resolveCandidate(byName.get(raw), turnResources)
    if (hit) {
      recordMatch(hit)
      codeEl.replaceWith(buildResourceLinkElement(document, hit, true))
    }
  }

  // 2. Walk plain text nodes outside code, pre, a, button, script, style.
  const walker = document.createTreeWalker(template.content, 4 /* NodeFilter.SHOW_TEXT */)
  const textNodes: Text[] = []
  while (walker.nextNode()) textNodes.push(walker.currentNode as Text)

  for (const node of textNodes) {
    let parent = node.parentElement
    let excluded = false
    while (parent) {
      if (parent.matches('code, pre, a, button, script, style')) {
        excluded = true
        break
      }
      parent = parent.parentElement
    }
    if (excluded || !node.data) continue

    const text = node.data
    const replacements: Array<{ start: number; end: number; entry: NavigableResourceEntry }> = []

    const qualifiedRanges: Array<{ start: number; end: number }> = []
    QUALIFIED_MENTION.lastIndex = 0
    for (const match of text.matchAll(QUALIFIED_MENTION)) {
      const start = match.index ?? 0
      const end = start + match[0].length
      qualifiedRanges.push({ start, end })
      const hit = resolveCandidate(byKindAndName.get(`${match[1].toLowerCase()}\u0000${match[2]}`), turnResources)
      if (hit) replacements.push({ start, end, entry: hit })
    }

    BARE_TOKEN.lastIndex = 0
    for (const match of text.matchAll(BARE_TOKEN)) {
      const start = match.index ?? 0
      const end = start + match[0].length
      if (qualifiedRanges.some((r) => !(end <= r.start || start >= r.end))) continue
      const token = match[1]
      if (token.length < 4 || BARE_PROSE_STOPWORDS.has(token.toLowerCase())) continue
      const hit = resolveCandidate(byName.get(token), turnResources)
      // In bare prose, require either turn provenance or a hyphenated/dotted
      // identifier so ordinary single words don't falsely link.
      if (!hit) continue
      if (!isTurnVerified(hit, turnResources) && !token.includes('-') && !token.includes('.')) continue
      replacements.push({ start, end, entry: hit })
    }

    if (!replacements.length) continue
    replacements.sort((a, b) => a.start - b.start)

    const fragment = document.createDocumentFragment()
    let cursor = 0
    for (const rep of replacements) {
      if (rep.start < cursor) continue
      if (rep.start > cursor) fragment.append(document.createTextNode(text.slice(cursor, rep.start)))
      recordMatch(rep.entry)
      fragment.append(buildResourceLinkElement(document, rep.entry, true))
      cursor = rep.end
    }
    if (cursor < text.length) fragment.append(document.createTextNode(text.slice(cursor)))
    node.replaceWith(fragment)
  }

  return {
    html: template.innerHTML,
    references: [...matched.values()],
  }
}
