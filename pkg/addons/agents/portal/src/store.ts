// The workspace's collections the pages share, each a Slice: {data, loading,
// error}, so a failing list renders as an error rather than as "nothing yet".
// v1's store also followed a provider-wide event stream; v2 has none for the
// workspace, so the shell reloads what the current page reads on every
// navigation and then on a 30s poll (what v1 fell back to while its stream
// reconnected).

import { reactive } from 'vue'
import type { ApiClient } from './api'
import type { Agent, Channel, InboxItem, LinuxServer, Model, ModelProvider, Schedule, Skill, ToolConnection, Trigger, Webhook } from './types'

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
  schedules: Schedule[]
  triggers: Trigger[]
  webhooks: Webhook[]
  channels: Channel[]
  models: Model[]
  modelProviders: ModelProvider[]
  toolConnections: ToolConnection[]
  skills: Skill[]
  edges: LinuxServer[]
  inbox: InboxItem[]
}

export type SliceKey = keyof Collections

export type AppStore = { [K in SliceKey]: Slice<Collections[K]> } & {
  refresh(key: SliceKey): Promise<void>
  ensure(keys: readonly SliceKey[]): Promise<void>
  refreshAll(keys: readonly SliceKey[]): Promise<void>
  pendingInbox(): InboxItem[]
  agent(name: string): Agent | undefined
}

function byName<T extends { metadata: { name: string } }>(items: T[]): T[] {
  return [...items].sort((a, b) => a.metadata.name.localeCompare(b.metadata.name))
}

export function createStore(api: ApiClient): AppStore {
  const loaders: { [K in SliceKey]: () => Promise<Collections[K]> } = {
    agents: async () => byName(await api.listAgents()),
    schedules: async () => byName(await api.listSchedules()),
    triggers: async () => byName(await api.listTriggers()),
    webhooks: async () => byName(await api.listWebhooks()),
    channels: async () => byName(await api.listChannels()),
    models: async () => byName(await api.listModels()),
    modelProviders: async () => byName(await api.listModelProviders()),
    toolConnections: async () => byName(await api.listToolConnections()),
    skills: async () => byName(await api.listSkills()),
    edges: async () => byName(await api.listLinuxServers()),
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
    schedules: slice<Schedule[]>([]),
    triggers: slice<Trigger[]>([]),
    webhooks: slice<Webhook[]>([]),
    channels: slice<Channel[]>([]),
    models: slice<Model[]>([]),
    modelProviders: slice<ModelProvider[]>([]),
    toolConnections: slice<ToolConnection[]>([]),
    skills: slice<Skill[]>([]),
    edges: slice<LinuxServer[]>([]),
    inbox: slice<InboxItem[]>([]),
    refresh,
    async ensure(keys: readonly SliceKey[]) {
      await Promise.all(keys.filter(key => !store[key].loaded).map(refresh))
    },
    async refreshAll(keys: readonly SliceKey[]) {
      await Promise.all(keys.map(refresh))
    },
    pendingInbox(): InboxItem[] {
      return store.inbox.data.filter(item => item.state === 'pending')
    },
    agent(name: string): Agent | undefined {
      return store.agents.data.find(agent => agent.metadata.name === name)
    },
  }) as unknown as AppStore
  return store
}
