// The workspace's collections the pages share, each a Slice: {data, loading,
// error}, so a failing list renders as an error rather than as "nothing yet".
// The shell reads what the current page reads on every navigation and then
// follows each of those collections by watch (follow, @portal/portalkit/watch):
// a change to one reads it again. The inbox is no collection (each agent's is
// a verb), so it alone is read again on a slow timer.

import { reactive } from 'vue'
import type { KubeResourceRef } from '@portal/portalkit/kube'
import { watchChanges } from '@portal/portalkit/watch'
import { R, type ApiClient } from './api'
import { APPS_R, listProjects, type ProjectSummary } from './projectsApi'
import type { Agent, Channel, EdgeServer, InboxItem, Model, ModelProvider, Schedule, Skill, ToolConnection, Trigger, Webhook } from './types'

export interface Slice<T> {
  data: T
  loading: boolean
  error: string | null
  errorStatus?: number
  // loaded flips true after the first settled load, failed or not.
  loaded: boolean
  // hasSnapshot flips true after the first successful load.
  hasSnapshot: boolean
}

function slice<T>(initial: T): Slice<T> {
  return { data: initial, loading: false, error: null, loaded: false, hasSnapshot: false }
}

export interface Collections {
  agents: Agent[]
  projects: ProjectSummary[]
  schedules: Schedule[]
  triggers: Trigger[]
  webhooks: Webhook[]
  channels: Channel[]
  models: Model[]
  modelProviders: ModelProvider[]
  toolConnections: ToolConnection[]
  skills: Skill[]
  edges: EdgeServer[]
  inbox: InboxItem[]
}

export type SliceKey = keyof Collections

export type AppStore = { [K in SliceKey]: Slice<Collections[K]> } & {
  projectsAvailable: boolean
  refresh(key: SliceKey): Promise<void>
  ensure(keys: readonly SliceKey[]): Promise<void>
  refreshAll(keys: readonly SliceKey[]): Promise<void>
  // follow reads keys again whenever their collections change, until the
  // returned stop. onFailing hears whether any of those watches is failing.
  follow(keys: readonly SliceKey[], onFailing?: (failing: boolean) => void): () => void
  pendingInbox(): InboxItem[]
  agent(name: string): Agent | undefined
  project(name: string): ProjectSummary | undefined
}

function byName<T extends { metadata: { name: string } }>(items: T[]): T[] {
  return [...items].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))
}

// WATCHED is the collections each slice lists; the inbox has none.
export const WATCHED: Partial<Record<SliceKey, KubeResourceRef | KubeResourceRef[]>> = {
  agents: R.agents,
  projects: APPS_R.projects,
  schedules: R.schedules,
  triggers: R.triggers,
  webhooks: R.webhooks,
  channels: R.channels,
  models: R.models,
  modelProviders: R.modelproviders,
  toolConnections: R.toolconnections,
  skills: R.skills,
  edges: [R.linuxservers, R.macosservers, R.windowsservers],
}

export function createStore(api: ApiClient): AppStore {
  const loaders: { [K in SliceKey]: () => Promise<Collections[K]> } = {
    agents: async () => byName(await api.listAgents()),
    projects: async () => {
      const res = await listProjects(api.ctx)
      store.projectsAvailable = res.available
      return res.items
    },
    schedules: async () => byName(await api.listSchedules()),
    triggers: async () => byName(await api.listTriggers()),
    webhooks: async () => byName(await api.listWebhooks()),
    channels: async () => byName(await api.listChannels()),
    models: async () => byName(await api.listModels()),
    modelProviders: async () => byName(await api.listModelProviders()),
    toolConnections: async () => byName(await api.listToolConnections()),
    skills: async () => byName(await api.listSkills()),
    edges: async () => byName(await api.listEdgeServers()),
    // There is no workspace-wide inbox: each agent's is its own verb.
    inbox: async () => {
      const agents = store.agents.hasSnapshot ? store.agents.data : await api.listAgents()
      const lists = await Promise.allSettled(agents.map(agent => api.inbox(agent.metadata.name, 'pending')))
      const items = lists.flatMap(result => result.status === 'fulfilled' ? result.value : [])
      if (agents.length && lists.every(result => result.status === 'rejected')) {
        throw (lists[0] as PromiseRejectedResult).reason
      }
      return items.sort((a, b) => b.createdAt.localeCompare(a.createdAt))
    },
  }
  const inflight = new Map<SliceKey, Promise<void>>()
  // again is a change seen while that key's read was in flight: the read
  // may have started before it, so one more follows.
  const again = new Set<SliceKey>()

  function refreshAfterChange(key: SliceKey): void {
    if (!inflight.has(key)) {
      void refresh(key)
      return
    }
    if (again.has(key)) return
    again.add(key)
    void inflight.get(key)!.finally(() => {
      again.delete(key)
      void refresh(key)
    })
  }

  async function refresh(key: SliceKey): Promise<void> {
    const running = inflight.get(key)
    if (running) return running
    const target = store[key] as Slice<unknown>
    target.loading = true
    const done = (async () => {
      try {
        target.data = await loaders[key]()
        target.error = null
        target.errorStatus = undefined
        target.hasSnapshot = true
      } catch (e) {
        target.error = e instanceof Error ? e.message : String(e)
        target.errorStatus = (e as { status?: number } | null)?.status
      } finally {
        target.loading = false
        target.loaded = true
        inflight.delete(key)
      }
    })()
    inflight.set(key, done)
    return done
  }

  const store = reactive({
    agents: slice<Agent[]>([]),
    projects: slice<ProjectSummary[]>([]),
    projectsAvailable: true,
    schedules: slice<Schedule[]>([]),
    triggers: slice<Trigger[]>([]),
    webhooks: slice<Webhook[]>([]),
    channels: slice<Channel[]>([]),
    models: slice<Model[]>([]),
    modelProviders: slice<ModelProvider[]>([]),
    toolConnections: slice<ToolConnection[]>([]),
    skills: slice<Skill[]>([]),
    edges: slice<EdgeServer[]>([]),
    inbox: slice<InboxItem[]>([]),
    refresh,
    async ensure(keys: readonly SliceKey[]) {
      await Promise.all(keys.filter(key => !store[key].loaded).map(refresh))
    },
    async refreshAll(keys: readonly SliceKey[]) {
      await Promise.all(keys.map(refresh))
    },
    follow(keys: readonly SliceKey[], onFailing?: (failing: boolean) => void): () => void {
      const failing = new Set<SliceKey>()
      const stops = keys.flatMap(key => {
        const watched = WATCHED[key]
        if (!watched) return []
        const refs = Array.isArray(watched) ? watched : [watched]
        // An agent added or removed changes whose inbox there is.
        const changed = key === 'agents' && keys.includes('inbox')
          ? () => { refreshAfterChange('agents'); refreshAfterChange('inbox') }
          : () => refreshAfterChange(key)
        const onError = (now: boolean) => {
          const before = failing.size > 0
          if (now) failing.add(key)
          else failing.delete(key)
          if (before !== failing.size > 0) onFailing?.(failing.size > 0)
        }
        return [watchChanges(api.ctx.fetch, refs.map(ref => ({ cluster: api.ctx.cluster, ref })), changed, { onError })]
      })
      return () => { for (const stop of stops) stop() }
    },
    pendingInbox(): InboxItem[] {
      return store.inbox.data.filter(item => item.state === 'pending')
    },
    agent(name: string): Agent | undefined {
      return store.agents.data.find(agent => agent.metadata.name === name)
    },
    project(name: string): ProjectSummary | undefined {
      return store.projects.data.find(project => project.name === name)
    },
  }) as unknown as AppStore
  return store
}
