// Hash routing for the embedded micro-frontend. The element has no server
// routes of its own, so navigation state lives in location.hash (never sent to
// the host). The shell mirrors user navigation to the hash with pushState and
// restores routes on load, host hash assignments, and browser back/forward.
//
// Scheme:
//   #/agents                          Agents grid (default)
//   #/agents/<name>/chat|config|tools|automation|runs  agent detail
//   #/agents/<name>/runs/<runID>      agent-scoped run detail
//   #/activity                        run history
//   #/inbox                           Activity inbox
//   #/activity/<runID>                run trace
//   #/connections #/webhooks #/models
//   #/models/provider-connections
//   #/assistant-settings             Workspace assistant settings
//   #/activity?view=usage             Agents usage and cost
//   #/connections/<name>/edit         connection edit
//   #/toolsets/<name>/edit            toolset edit
//   #/webhooks/<name>/edit            webhook detail (URL, routes, deliveries)
//   #/agents/<name>/schedules/create
//   #/agents/<name>/schedules/<schedule>/edit
//   #/agents/<name>/triggers/create
//   #/agents/<name>/triggers/<trigger>/edit
//   #/create/agent
//   #/create/connection[/<type>]
//   #/create/toolset #/create/webhook #/create/model #/create/skill

import type { SliceKey } from './store'
import { isAgentThreadID } from './portalkit/navigation'

export type MenuKey = 'agents' | 'skills' | 'activity' | 'connections' | 'webhooks' | 'models'
export type ModelsTab = 'models' | 'provider-connections' | 'workspace-assistant' | 'usage'
export const MODELS_TABS: { id: ModelsTab; label: string }[] = [
  { id: 'models', label: 'Models' },
  { id: 'provider-connections', label: 'AI accounts' },
  { id: 'workspace-assistant', label: 'Workspace assistant' },
  { id: 'usage', label: 'Usage & cost' },
]
export type ActivityTab = 'runs' | 'inbox' | 'usage'
export type AgentTab = 'chat' | 'config' | 'tools' | 'automation' | 'runs' | 'skills'
export type CreateResource = 'agent' | 'connection' | 'toolset' | 'webhook' | 'model' | 'skill'
export type EditResource = 'connection' | 'toolset' | 'webhook'
export type AutomationResource = 'schedule' | 'trigger'

export const MENUS: MenuKey[] = ['agents', 'activity', 'connections', 'skills', 'webhooks', 'models']
const AGENT_TABS: AgentTab[] = ['chat', 'config', 'tools', 'automation', 'runs', 'skills']

export type Route =
  | { kind: 'menu'; menu: MenuKey; modelsTab?: ModelsTab; activityTab?: ActivityTab; assistantSettings?: true; returnAgent?: string }
  | { kind: 'agent'; name: string; tab: AgentTab; runID?: string; sessionID?: string; from?: 'threads'; draft?: string; threadID?: string; messageID?: string }
  | { kind: 'run'; id: string }
  | { kind: 'edit'; resource: EditResource; name: string }
  | { kind: 'create'; resource: CreateResource; type?: string; returnAgent?: string }
  | { kind: 'automation'; resource: AutomationResource; agent: string; action: 'create' }
  | { kind: 'automation'; resource: AutomationResource; agent: string; action: 'edit'; name: string }

// Resources may change outside the portal while a route is unmounted. The
// shell revalidates the collections each destination reads on navigation.
// Run history and the skills library have their own view-owned loaders.
export function resourceSlicesForRoute(route: Route): SliceKey[] {
  if (route.kind === 'menu') {
    switch (route.menu) {
      case 'agents': return ['agents', 'credentials']
      case 'connections': return ['connections', 'toolsets']
      case 'models': return ['credentials', 'connections']
      case 'webhooks': return ['webhooks']
      case 'activity': return ['inbox']
      case 'skills': return []
    }
  }
  if (route.kind === 'agent' || route.kind === 'automation') {
    return ['agents', 'credentials', 'connections', 'toolsets', 'schedules', 'triggers', 'webhooks', 'edges']
  }
  if (route.kind === 'edit') {
    switch (route.resource) {
      case 'connection': return ['connections']
      case 'toolset': return ['toolsets', 'connections']
      case 'webhook': return ['webhooks', 'triggers']
    }
  }
  if (route.kind === 'create') {
    switch (route.resource) {
      case 'agent': return ['credentials', 'connections', 'toolsets', 'edges']
      case 'connection': return ['credentials']
      case 'toolset': return ['connections']
      case 'model': return ['credentials', 'connections']
      case 'webhook': return []
    }
  }
  return []
}

// Create surfaces send this event after their API write succeeds. Keeping the
// result on the event lets the shell make it immediately visible in the owning
// collection while its authoritative reload is still in flight.
export interface CreateSuccessDetail {
  resource: CreateResource
  name?: string
  item?: unknown
  destination?: Route
  store?: unknown
  authorityEpoch?: number
  createSession?: number
}

export interface EditSuccessDetail {
  resource: EditResource
  name: string
  item?: unknown
  store?: unknown
  authorityEpoch?: number
  createSession?: number
}

export type EditCancelDetail = Pick<
  EditSuccessDetail,
  'resource' | 'name' | 'store' | 'authorityEpoch' | 'createSession'
>

export const DEFAULT_ROUTE: Route = { kind: 'menu', menu: 'agents' }

// parseHash turns the current location.hash into a Route. Routes from the old
// 7-tab scheme (inbox / schedules / triggers / toolsets, agent flow+settings
// tabs) redirect one-way onto their new home. An agent's conversational surface
// is the default so a bare agent URL can be shared as the place to talk.
export function parseHash(hash = location.hash): Route {
  const [path, query = ''] = hash.replace(/^#\/?/, '').split('?')
  const parts = path.split('/').filter(Boolean)
  const [head, second, third, fourth, fifth] = parts
  if (parts.length === 1 && head === 'assistant-settings' || parts.length === 2 && head === 'models' && second === 'workspace-assistant') {
    return { kind: 'menu', menu: 'agents', assistantSettings: true }
  }
  if (parts.length === 1 && head === 'activity' && new URLSearchParams(query).get('view') === 'usage' ||
      parts.length === 2 && head === 'models' && second === 'usage') {
    return { kind: 'menu', menu: 'activity', activityTab: 'usage' }
  }
  if (head === 'create') {
    // #/create/agent/harness preselects the harness backend; any other third
    // segment names an agent template to start from.
    if (second === 'agent') {
      return { kind: 'create', resource: second, ...(third ? { type: decodePart(third) } : {}) }
    }
    if (second === 'model') {
      return {
        kind: 'create',
        resource: second,
        ...(['harness', 'from-connection'].includes(third) ? { type: third } : {}),
      }
    }
    if (second === 'toolset') return { kind: 'create', resource: 'toolset' }
    if (second === 'webhook') return { kind: 'create', resource: 'webhook' }
    if (second === 'skill' && parts.length === 2) {
      const returnAgent = new URLSearchParams(query).get('agent')
      return { kind: 'create', resource: 'skill', ...(returnAgent ? { returnAgent } : {}) }
    }
    if (second === 'connection') {
      return { kind: 'create', resource: 'connection', ...(third ? { type: decodePart(third) } : {}) }
    }
  }
  if ((head === 'agents' || head === 'agent') && second) {
    if ((third === 'schedules' || third === 'triggers') && fourth === 'create' && parts.length === 4) {
      return { kind: 'automation', resource: third === 'schedules' ? 'schedule' : 'trigger', agent: decodePart(second), action: 'create' }
    }
    if ((third === 'schedules' || third === 'triggers') && fourth && fifth === 'edit' && parts.length === 5) {
      return {
        kind: 'automation', resource: third === 'schedules' ? 'schedule' : 'trigger',
        agent: decodePart(second), action: 'edit', name: decodePart(fourth),
      }
    }
    if (third === 'runs' && fourth && parts.length === 4) {
      return { kind: 'agent', name: decodePart(second), tab: 'runs', runID: decodePart(fourth) }
    }
    const tab = normalizeTab(third)
    const params = new URLSearchParams(query)
    const from = params.get('from') === 'threads' ? 'threads' : undefined
    const draft = params.get('draft') || undefined
    const sessionID = (third === 'chat' && fourth && parts.length === 4) ? decodePart(fourth) : undefined
    const rawThread = tab === 'chat' ? params.get('thread') : null
    const threadID = isAgentThreadID(rawThread) ? rawThread : undefined
    const rawMessage = threadID ? params.get('message') : null
    const messageID = isAgentThreadID(rawMessage) ? rawMessage : undefined
    return {
      kind: 'agent',
      name: decodePart(second),
      tab,
      ...(sessionID ? { sessionID } : {}),
      ...(from ? { from } : {}),
      ...(draft ? { draft } : {}),
      ...(threadID ? { threadID } : {}),
      ...(messageID ? { messageID } : {}),
    }
  }
  if (head === 'connections' && second && third === 'edit' && parts.length === 3) {
    return { kind: 'edit', resource: 'connection', name: decodePart(second) }
  }
  if (head === 'toolsets' && second && third === 'edit' && parts.length === 3) {
    return { kind: 'edit', resource: 'toolset', name: decodePart(second) }
  }
  // A bare #/webhooks/<name> is what someone types or shares for "that
  // webhook"; it opens the same detail page the edit route does.
  if (head === 'webhooks' && second && ((third === 'edit' && parts.length === 3) || parts.length === 2)) {
    return { kind: 'edit', resource: 'webhook', name: decodePart(second) }
  }
  if (head === 'activity' && second) return { kind: 'run', id: decodePart(second) }
  if (head === 'runs' && second) return { kind: 'run', id: decodePart(second) }
  if (head === 'models' && MODELS_TABS.some(tab => tab.id === second) && second !== 'models') {
    return { kind: 'menu', menu: 'models', modelsTab: second as ModelsTab }
  }
  if (head === 'skills') {
    const returnAgent = new URLSearchParams(query).get('agent') || ''
    return { kind: 'menu', menu: 'skills', ...(returnAgent ? { returnAgent } : {}) }
  }
  if ((MENUS as string[]).includes(head)) return { kind: 'menu', menu: head as MenuKey }
  // Legacy tabs fold into their absorbing surface.
  if (head === 'inbox') return { kind: 'menu', menu: 'activity', activityTab: 'inbox' }
  if (head === 'runs') return { kind: 'menu', menu: 'activity' }
  if (head === 'toolsets') return { kind: 'menu', menu: 'connections' }
  if (head === 'schedules' || head === 'triggers') return { kind: 'menu', menu: 'agents' }
  return DEFAULT_ROUTE
}

export function hashFor(route: Route): string {
  switch (route.kind) {
    case 'agent': {
      if (route.tab === 'runs' && route.runID) {
        return `#/agents/${encodeURIComponent(route.name)}/runs/${encodeURIComponent(route.runID)}`
      }
      const base = (route.tab === 'chat' && route.sessionID)
        ? `#/agents/${encodeURIComponent(route.name)}/chat/${encodeURIComponent(route.sessionID)}`
        : `#/agents/${encodeURIComponent(route.name)}/${route.tab}`
      const params = new URLSearchParams()
      if (route.from === 'threads') params.set('from', 'threads')
      if (route.draft) params.set('draft', route.draft)
      if (route.tab === 'chat' && route.threadID) {
        params.set('thread', route.threadID)
        if (route.messageID) params.set('message', route.messageID)
      }
      const q = params.toString()
      return q ? `${base}?${q}` : base
    }
    case 'run':
      return `#/activity/${encodeURIComponent(route.id)}`
    case 'edit':
      return `#/${route.resource}s/${encodeURIComponent(route.name)}/edit`
    case 'create':
      if (route.resource === 'skill' && route.returnAgent) return `#/create/skill?${new URLSearchParams({ agent: route.returnAgent })}`
      return `#/create/${route.resource}${route.type ? `/${encodeURIComponent(route.type)}` : ''}`
    case 'automation': {
      const collection = `${route.resource}s`
      return route.action === 'create'
        ? `#/agents/${encodeURIComponent(route.agent)}/${collection}/create`
        : `#/agents/${encodeURIComponent(route.agent)}/${collection}/${encodeURIComponent(route.name)}/edit`
    }
    default:
      if (route.menu === 'agents' && route.assistantSettings) return '#/assistant-settings'
      if (route.menu === 'activity' && route.activityTab === 'inbox') return '#/inbox'
      if (route.menu === 'activity' && route.activityTab === 'usage') return '#/activity?view=usage'
      if (route.menu === 'skills' && route.returnAgent) return `#/skills?${new URLSearchParams({ agent: route.returnAgent })}`
      return route.menu === 'models' && route.modelsTab && route.modelsTab !== 'models'
        ? `#/models/${route.modelsTab}` : `#/${route.menu}`
  }
}

export type HashHistoryMode = 'push' | 'replace'

// writeHash mirrors the route to the URL. pushState deliberately does not fire
// hashchange, so the caller updates its in-memory route at the same time;
// popstate and hashchange listeners in the shell cover browser traversal and
// host-side hash assignments respectively.
export function writeHash(route: Route, mode: HashHistoryMode = 'push'): void {
  const h = hashFor(route)
  if (location.hash !== h) {
    try {
      // Embedded navigation is delegated to the host router by App.vue. Keep
      // any ambient state intact in the standalone/fallback path so a host
      // that does not acknowledge the event still avoids clobbering it.
      if (mode === 'replace') history.replaceState(history.state, '', h)
      else history.pushState(history.state, '', h)
    } catch {
      // Sandboxed history — assignment still gives the host a usable route.
      location.hash = h
    }
  }
}

// syncHash is retained for callers that need to canonicalize an initial or
// externally supplied hash without adding a history entry.
export function syncHash(route: Route): void {
  writeHash(route, 'replace')
}

// routeForSubPath maps a host sub-nav selection onto a top-level menu.
//
// CatalogEntry.spec.serving.ui.children declares the sidebar entries indented under
// "Agents"; the portal composes each as /providers/agents/<builtinRoute> and
// pushes the trailing segment back as railgridContext.subPath. This element
// routes on its own hash, so the two have to be reconciled somewhere — here.
// Only a segment that names a real top-level menu is honoured: an unknown one
// means the host and this bundle disagree about what exists, and following it
// would land the user on a blank page instead of leaving them where they are.
export function routeForSubPath(subPath: string | undefined | null): MenuKey | null {
  const segment = (subPath || '').replace(/^\/+|\/+$/g, '').split('/')[0]
  if (!segment) return null
  return MENUS.includes(segment as MenuKey) ? (segment as MenuKey) : null
}

/**
 * Resolve a host-supplied provider-relative subPath (e.g. "agents/foo/chat",
 * "connections/bar/edit", "activity/run-1") into a full Agents Route. Returns
 * null for empty or unknown subPaths so existing hash navigation is preserved.
 */
export function detailRouteForSubPath(subPath: string | undefined | null): Route | null {
  const normalized = (subPath || '').replace(/^#?\/+|\/+$/g, '')
  if (!normalized) return null
  const [head, second] = normalized.split('/')
  if (!second && MENUS.includes(head as MenuKey)) return null
  const parsed = parseHash(`#/${normalized}`)
  if (parsed.kind === 'menu' && parsed.menu === 'agents' && head !== 'agents' && head !== 'assistant-settings') {
    return null
  }
  return parsed
}

/** Stable host path for cross-provider links to the question on a run. */
export function questionRunForSubPath(subPath: string | undefined | null): Route | null {
  const match = /^\/?activity\/([^/]+)\/question\/?$/.exec(subPath || '')
  if (!match) return null
  const id = decodePart(match[1])
  return /^[A-Za-z0-9][A-Za-z0-9._-]{0,252}$/.test(id) ? { kind: 'run', id } : null
}

/** Stable host path for Threads links into a specific agent conversation. */
export function threadRouteForSubPath(subPath: string | undefined | null, search = ''): Route | null {
  const match = /^\/?agents\/([^/]+)\/chat(?:\/([^/]+))?\/?$/.exec(subPath || '')
  if (!match) return null
  const name = decodePart(match[1])
  const sessionID = match[2] ? decodePart(match[2]) : undefined
  const params = new URLSearchParams(search)
  const from = params.get('from') === 'threads' ? 'threads' : undefined
  const draft = params.get('draft') || undefined
  return {
    kind: 'agent',
    name,
    tab: 'chat',
    ...(sessionID ? { sessionID } : {}),
    ...(from ? { from } : {}),
    ...(draft ? { draft } : {}),
  }
}

// activeMenu is which nav tab lights up for a route (detail pages keep their
// parent tab highlighted).
export function activeMenu(route: Route): MenuKey {
  if (route.kind === 'agent') return 'agents'
  if (route.kind === 'run') return 'activity'
  if (route.kind === 'edit') return route.resource === 'webhook' ? 'webhooks' : 'connections'
  if (route.kind === 'automation') return 'agents'
  if (route.kind === 'create') {
    if (route.resource === 'skill') return 'skills'
    if (route.resource === 'model') return 'models'
    if (route.resource === 'webhook') return 'webhooks'
    if (route.resource === 'connection' || route.resource === 'toolset') return 'connections'
    return 'agents'
  }
  return route.menu
}

function decodePart(value: string): string {
  try {
    return decodeURIComponent(value)
  } catch {
    // A malformed external hash should not break the entire embedded portal.
    return value
  }
}

function normalizeTab(t: string | undefined): AgentTab {
  if (AGENT_TABS.includes(t as AgentTab)) return t as AgentTab
  if (t === 'flow' || t === 'wiring' || t === 'settings') return 'config'
  // A missing or unknown tab opens the primary conversation surface.
  return 'chat'
}
