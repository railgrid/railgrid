// The workspace's collections the pages share, each a Slice: {data, loading,
// error}, so a failing list renders as an error rather than as "nothing yet".
// The shell reads what the current page reads on every navigation and then
// follows each of those collections by watch (follow, @portal/portalkit/watch):
// a change to one reads it again. The inbox is no collection (each agent's is
// a verb), so it alone is read again on a slow timer.

import { reactive } from 'vue'
import type { KubeObject, KubeResourceRef } from '@portal/portalkit/kube'
import { watchCollection } from '@portal/portalkit/watch'
import { R, type ApiClient } from './api'
import { LINUX_SERVER, MACOS_SERVER } from './edges'
import { APPS_R, isAppsUnavailableError, listProjects, projectSummaryFromCR, type ProjectCR, type ProjectSummary } from './projectsApi'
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

function sortProjects(items: ProjectSummary[]): ProjectSummary[] {
  return [...items].sort((a, b) => (b.updatedAt || b.createdAt).localeCompare(a.updatedAt || a.createdAt))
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
  edges: [R.linuxservers, R.macosservers],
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
      if (!store.agents.hasSnapshot) await refresh('agents')
      if (!store.agents.hasSnapshot && store.agents.error) throw new Error(store.agents.error)
      const agents = store.agents.data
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

  function applySliceData<K extends SliceKey>(key: K, data: Collections[K]): void {
    const target = store[key] as Slice<Collections[K]>
    target.data = data
    target.error = null
    target.errorStatus = undefined
    target.hasSnapshot = true
    target.loaded = true
    target.loading = false
  }

  function applySliceError(key: SliceKey, error: unknown): void {
    const target = store[key] as Slice<unknown>
    if (target.hasSnapshot) return
    target.error = error instanceof Error ? error.message : String(error)
    target.errorStatus = (error as { status?: number } | null)?.status
    target.loaded = true
    target.loading = false
  }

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
      const cleanups: Array<() => void> = []
      const setFailing = (key: SliceKey, now: boolean) => {
        const before = failing.size > 0
        if (now) failing.add(key)
        else failing.delete(key)
        if (before !== failing.size > 0) onFailing?.(failing.size > 0)
      }
      const registerPending = (key: SliceKey): (() => void) => {
        const target = store[key] as Slice<unknown>
        if (target.hasSnapshot || inflight.has(key)) return () => {}
        target.loading = true
        let resolvePending!: () => void
        const pending = new Promise<void>(resolve => { resolvePending = resolve })
        inflight.set(key, pending)
        let settled = false
        return () => {
          if (settled) return
          settled = true
          if (inflight.get(key) === pending) {
            inflight.delete(key)
            if (!target.hasSnapshot && !target.loaded) {
              target.loading = false
            }
          }
          resolvePending()
        }
      }

      for (const key of keys) {
        const watched = WATCHED[key]
        if (!watched) continue
        const settle = registerPending(key)
        cleanups.push(settle)

        if (key === 'projects') {
          let stopProjects: (() => void) | null = null
          let stopProjectsPending = false
          const stop = watchCollection<ProjectCR>(api.ctx.fetch, { cluster: api.ctx.cluster, ref: APPS_R.projects }, {
            onSync: items => {
              store.projectsAvailable = true
              applySliceData('projects', sortProjects(items.map(projectSummaryFromCR)))
              settle()
              setFailing('projects', false)
            },
            onEvent: (_event, items) => {
              store.projectsAvailable = true
              applySliceData('projects', sortProjects(items.map(projectSummaryFromCR)))
              settle()
              setFailing('projects', false)
            },
            onError: error => {
              if (error && isAppsUnavailableError(error)) {
                store.projectsAvailable = false
                applySliceData('projects', [])
                settle()
                setFailing('projects', false)
                if (stopProjects) stopProjects()
                else stopProjectsPending = true
                return
              }
              if (error) {
                applySliceError('projects', error)
                settle()
              }
              setFailing('projects', !!error)
            },
          })
          stopProjects = stop
          if (stopProjectsPending) stop()
          cleanups.push(stop)
          continue
        }

        if (key === 'edges') {
          let linuxItems: EdgeServer[] = []
          let macItems: EdgeServer[] = []
          let linuxDone = false
          let macDone = false
          let linuxErr: Error | null = null
          let macErr: Error | null = null
          const publishEdges = () => {
            const combined = byName([
              ...linuxItems.map(edge => ({ ...edge, kind: LINUX_SERVER })),
              ...macItems.map(edge => ({ ...edge, kind: MACOS_SERVER })),
            ])
            if (linuxDone && macDone) {
              if (linuxErr && macErr) applySliceError('edges', linuxErr)
              else applySliceData('edges', combined)
              settle()
            } else if (combined.length > 0) {
              store.edges.data = combined
            }
          }
          const stopLinux = watchCollection(api.ctx.fetch, { cluster: api.ctx.cluster, ref: R.linuxservers }, {
            onSync: items => {
              linuxItems = items as unknown as EdgeServer[]
              linuxDone = true
              linuxErr = null
              publishEdges()
              setFailing('edges', Boolean(macErr))
            },
            onEvent: (_event, items) => {
              linuxItems = items as unknown as EdgeServer[]
              linuxDone = true
              linuxErr = null
              publishEdges()
              setFailing('edges', Boolean(macErr))
            },
            onError: error => {
              linuxErr = error
              if (error) linuxDone = true
              if (linuxDone && macDone) publishEdges()
              setFailing('edges', Boolean(linuxErr || macErr))
            },
          })
          const stopMac = watchCollection(api.ctx.fetch, { cluster: api.ctx.cluster, ref: R.macosservers }, {
            onSync: items => {
              macItems = items as unknown as EdgeServer[]
              macDone = true
              macErr = null
              publishEdges()
              setFailing('edges', Boolean(linuxErr))
            },
            onEvent: (_event, items) => {
              macItems = items as unknown as EdgeServer[]
              macDone = true
              macErr = null
              publishEdges()
              setFailing('edges', Boolean(linuxErr))
            },
            onError: error => {
              macErr = error
              if (error) macDone = true
              if (linuxDone && macDone) publishEdges()
              setFailing('edges', Boolean(linuxErr || macErr))
            },
          })
          cleanups.push(stopLinux, stopMac)
          continue
        }

        const ref = watched as KubeResourceRef
        const hadSnapshotAtStart = (store[key] as Slice<unknown>).hasSnapshot
        const initialAgentNames = key === 'agents' && hadSnapshotAtStart
          ? store.agents.data.map(a => a.metadata.name).join(',')
          : ''
        let firstSync = true
        const applyStandard = (items: KubeObject[], isSync: boolean) => {
          const sorted = byName(items as unknown as Array<{ metadata: { name: string } }>)
          applySliceData(key, sorted as Collections[typeof key])
          settle()
          setFailing(key, false)
          if (key === 'skills' && !isSync) {
            api.invalidateSkillCatalog()
          }
          if (key === 'agents' && keys.includes('inbox')) {
            if (isSync && firstSync) {
              firstSync = false
              if (hadSnapshotAtStart) {
                const nextNames = (sorted as Agent[]).map(a => a.metadata.name).join(',')
                if (nextNames !== initialAgentNames) refreshAfterChange('inbox')
              }
            } else {
              firstSync = false
              refreshAfterChange('inbox')
            }
          } else {
            firstSync = false
          }
        }
        const stop = watchCollection(api.ctx.fetch, { cluster: api.ctx.cluster, ref }, {
          onSync: items => applyStandard(items, true),
          onEvent: (_event, items) => applyStandard(items, false),
          onError: error => {
            if (error) {
              applySliceError(key, error)
              settle()
            }
            setFailing(key, !!error)
          },
        })
        cleanups.push(stop)
      }
      return () => { for (const cleanup of cleanups) cleanup() }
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
