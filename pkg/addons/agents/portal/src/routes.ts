// The consolidated Agents add-on's routing:
//
//   '' | 'agents'                                 agents directory
//   'threads'                                     cross-agent threads hub
//   'threads/~agent/<name>'                       threads hub pre-selected & filtered by agent
//   'threads/<agent>/<session>'                   cross-agent threads hub with open session
//   'projects'                                    projects directory
//   'projects/<name>[/<tab>]'                     fullscreen project preview
//   'create/agent[/<template>]'                   new agent, from a template
//   'agents/<name>[/config|tools|automation|runs|skills]'  dedicated agent config view
//   'agents/<name>/runs/<run>'                    one run, in the agent config view
//   'agents/<name>/skills/<skillID>'              one skill detail, in the agent skills view
//   'agents/<name>/schedules/create'              new schedule (also triggers)
//   'agents/<name>/schedules/<name>/edit'         edit a schedule (also triggers)
//   'activity' | 'inbox'                          run history / approvals
//   'channels' | 'create/channel[/<type>]' | 'channels/<name>'
//   'webhooks' | 'create/webhook' | 'webhooks/<name>'

export type MenuKey = 'agents' | 'activity' | 'channels' | 'webhooks'
export type ActivityTab = 'runs' | 'inbox'
export type AgentTab = 'config' | 'tools' | 'automation' | 'runs' | 'skills' | 'chat' | 'preview' | 'code' | 'publishing' | 'history'
export type ProjectRouteTab = 'preview' | 'code' | 'publishing' | 'history' | 'settings'
export type CreateResource = 'agent' | 'channel' | 'webhook'
export type AutomationResource = 'schedule' | 'trigger'

export type Route =
  | { kind: 'menu'; menu: MenuKey; activityTab?: ActivityTab }
  | { kind: 'threads'; agent?: string; threadID?: string }
  | { kind: 'projects-list' }
  | { kind: 'agent'; name: string; tab: AgentTab; runID?: string; skillID?: string; threadID?: string; newProject?: string }
  | { kind: 'project'; name: string; tab?: ProjectRouteTab }
  | { kind: 'run'; id: string }
  | { kind: 'edit'; resource: 'channel' | 'webhook'; name: string }
  | { kind: 'create'; resource: CreateResource; type?: string }
  | { kind: 'automation'; resource: AutomationResource; agent: string; action: 'create' }
  | { kind: 'automation'; resource: AutomationResource; agent: string; action: 'edit'; name: string }

export const DEFAULT_ROUTE: Route = { kind: 'menu', menu: 'agents' }
const AGENT_TABS: AgentTab[] = ['config', 'tools', 'automation', 'runs', 'skills', 'chat', 'preview', 'code', 'publishing', 'history']
const PROJECT_TABS: ProjectRouteTab[] = ['preview', 'code', 'publishing', 'history', 'settings']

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
  if (head === 'threads') {
    if (parts.length === 1) return { kind: 'threads' }
    if (second === '~agent' && third && parts.length === 3) return { kind: 'threads', agent: third }
    if (parts.length === 2) return { kind: 'threads', threadID: second }
    return { kind: 'threads', agent: second, threadID: third }
  }
  if (head === 'projects') {
    if (!second) return { kind: 'projects-list' }
    const tab = third && PROJECT_TABS.includes(third as ProjectRouteTab) ? third as ProjectRouteTab : undefined
    return { kind: 'project', name: second, ...(tab ? { tab } : {}) }
  }
  if (head === 'agents' && second) {
    if (third === 'projects' && fourth && fifth === 'new' && parts.length === 5) {
      return { kind: 'agent', name: second, tab: 'chat', newProject: fourth }
    }
    if ((third === 'schedules' || third === 'triggers') && fourth === 'create' && parts.length === 4) {
      return { kind: 'automation', resource: third === 'schedules' ? 'schedule' : 'trigger', agent: second, action: 'create' }
    }
    if ((third === 'schedules' || third === 'triggers') && fourth && fifth === 'edit' && parts.length === 5) {
      return { kind: 'automation', resource: third === 'schedules' ? 'schedule' : 'trigger', agent: second, action: 'edit', name: fourth }
    }
    if (third === 'runs' && fourth && parts.length === 4) return { kind: 'agent', name: second, tab: 'runs', runID: fourth }
    if (third === 'skills' && fourth && parts.length === 4) return { kind: 'agent', name: second, tab: 'skills', skillID: fourth }
    if ((third === 'chat' || !third) && fourth && parts.length === 4) return { kind: 'agent', name: second, tab: 'chat', threadID: fourth }
    const tab = AGENT_TABS.includes(third as AgentTab) ? third as AgentTab : 'config'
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

export function pathFor(route: Route): string {
  switch (route.kind) {
    case 'agent':
      if (route.newProject) return `agents/${enc(route.name)}/projects/${enc(route.newProject)}/new`
      if (route.tab === 'runs' && route.runID) return `agents/${enc(route.name)}/runs/${enc(route.runID)}`
      if (route.tab === 'skills' && route.skillID) return `agents/${enc(route.name)}/skills/${enc(route.skillID)}`
      if (route.tab === 'chat' && route.threadID) return `agents/${enc(route.name)}/chat/${enc(route.threadID)}`
      return `agents/${enc(route.name)}/${route.tab}`
    case 'threads':
      if (route.agent && route.threadID) return `threads/${enc(route.agent)}/${enc(route.threadID)}`
      if (route.agent) return `threads/~agent/${enc(route.agent)}`
      if (route.threadID) return `threads/${enc(route.threadID)}`
      return 'threads'
    case 'projects-list':
      return 'projects'
    case 'project':
      return route.tab ? `projects/${enc(route.name)}/${route.tab}` : `projects/${enc(route.name)}`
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

export function activeMenu(route: Route): MenuKey {
  switch (route.kind) {
    case 'agent':
    case 'automation':
    case 'threads':
    case 'projects-list':
    case 'project':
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
