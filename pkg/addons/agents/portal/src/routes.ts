// The add-on's own routing: what follows the console's page for it
// (ctx.subPath). v1 routed on location.hash; the v2 console hands the
// add-on a path, so a session that v1 carried as ?thread= is a segment here.
//
//   '' | 'agents'                                 agents
//   'create/agent[/<template>]'                   new agent, from a template
//   'agents/<name>[/chat[/<session>]]'            the agent's chat
//   'agents/<name>/config|automation|runs'        the agent's other tabs
//   'agents/<name>/runs/<run>'                    one run, in the agent
//   'agents/<name>/schedules/create'              new schedule (also triggers)
//   'agents/<name>/schedules/<name>/edit'         edit a schedule (also triggers)
//   'activity'                                    run history
//   'activity/<run>'                              one run
//   'inbox'                                       approvals and questions
//   'channels' | 'create/channel[/<type>]' | 'channels/<name>'
//   'webhooks' | 'create/webhook' | 'webhooks/<name>'

export type MenuKey = 'agents' | 'activity' | 'channels' | 'webhooks'
export type ActivityTab = 'runs' | 'inbox'
export type AgentTab = 'chat' | 'config' | 'automation' | 'runs'
export type CreateResource = 'agent' | 'channel' | 'webhook'
export type AutomationResource = 'schedule' | 'trigger'

export type Route =
  | { kind: 'menu'; menu: MenuKey; activityTab?: ActivityTab }
  | { kind: 'agent'; name: string; tab: AgentTab; runID?: string; threadID?: string }
  | { kind: 'run'; id: string }
  | { kind: 'edit'; resource: 'channel' | 'webhook'; name: string }
  | { kind: 'create'; resource: CreateResource; type?: string }
  | { kind: 'automation'; resource: AutomationResource; agent: string; action: 'create' }
  | { kind: 'automation'; resource: AutomationResource; agent: string; action: 'edit'; name: string }

export const DEFAULT_ROUTE: Route = { kind: 'menu', menu: 'agents' }
const AGENT_TABS: AgentTab[] = ['chat', 'config', 'automation', 'runs']

function decode(segment: string): string {
  try {
    return decodeURIComponent(segment)
  } catch {
    return segment
  }
}

export function parseRoute(subPath: string | null | undefined): Route {
  const parts = (subPath ?? '').replace(/^\/+|\/+$/g, '').split('/').filter(Boolean).map(decode)
  const [head, second, third, fourth, fifth] = parts
  if (parts.length === 0) return DEFAULT_ROUTE
  if (head === 'create') {
    if (second === 'agent' && parts.length <= 3) return { kind: 'create', resource: 'agent', ...(third ? { type: third } : {}) }
    if (second === 'webhook' && parts.length === 2) return { kind: 'create', resource: 'webhook' }
    if (second === 'channel' && parts.length <= 3) return { kind: 'create', resource: 'channel', ...(third ? { type: third } : {}) }
    return DEFAULT_ROUTE
  }
  if (head === 'agents' && second) {
    if ((third === 'schedules' || third === 'triggers') && fourth === 'create' && parts.length === 4) {
      return { kind: 'automation', resource: third === 'schedules' ? 'schedule' : 'trigger', agent: second, action: 'create' }
    }
    if ((third === 'schedules' || third === 'triggers') && fourth && fifth === 'edit' && parts.length === 5) {
      return { kind: 'automation', resource: third === 'schedules' ? 'schedule' : 'trigger', agent: second, action: 'edit', name: fourth }
    }
    if (third === 'runs' && fourth && parts.length === 4) return { kind: 'agent', name: second, tab: 'runs', runID: fourth }
    if ((third === 'chat' || !third) && fourth && parts.length === 4) return { kind: 'agent', name: second, tab: 'chat', threadID: fourth }
    const tab = AGENT_TABS.includes(third as AgentTab) ? third as AgentTab : 'chat'
    return { kind: 'agent', name: second, tab }
  }
  if (head === 'activity' && second && parts.length === 2) return { kind: 'run', id: second }
  if (head === 'activity' && parts.length === 1) return { kind: 'menu', menu: 'activity', activityTab: 'runs' }
  if (head === 'inbox' && parts.length === 1) return { kind: 'menu', menu: 'activity', activityTab: 'inbox' }
  if (head === 'channels' && second && parts.length === 2) return { kind: 'edit', resource: 'channel', name: second }
  if (head === 'webhooks' && second && parts.length === 2) return { kind: 'edit', resource: 'webhook', name: second }
  if (head === 'agents' || head === 'channels' || head === 'webhooks') return { kind: 'menu', menu: head }
  return DEFAULT_ROUTE
}

const enc = encodeURIComponent

// pathFor is the subPath of a route, what ctx.navigate takes.
export function pathFor(route: Route): string {
  switch (route.kind) {
    case 'agent':
      if (route.tab === 'runs' && route.runID) return `agents/${enc(route.name)}/runs/${enc(route.runID)}`
      if (route.tab === 'chat' && route.threadID) return `agents/${enc(route.name)}/chat/${enc(route.threadID)}`
      return `agents/${enc(route.name)}/${route.tab}`
    case 'run':
      return `activity/${enc(route.id)}`
    case 'edit':
      return `${route.resource}s/${enc(route.name)}`
    case 'create':
      return `create/${route.resource}${route.type ? `/${enc(route.type)}` : ''}`
    case 'automation': {
      const collection = `${route.resource}s`
      return route.action === 'create'
        ? `agents/${enc(route.agent)}/${collection}/create`
        : `agents/${enc(route.agent)}/${collection}/${enc(route.name)}/edit`
    }
    default:
      if (route.menu === 'activity') return route.activityTab === 'inbox' ? 'inbox' : 'activity'
      return route.menu
  }
}

// activeMenu is which top tab lights up for a route.
export function activeMenu(route: Route): MenuKey {
  switch (route.kind) {
    case 'agent':
    case 'automation':
      return 'agents'
    case 'run':
      return 'activity'
    case 'edit':
      return route.resource === 'channel' ? 'channels' : 'webhooks'
    case 'create':
      return route.resource === 'agent' ? 'agents' : route.resource === 'channel' ? 'channels' : 'webhooks'
    default:
      return route.menu
  }
}
