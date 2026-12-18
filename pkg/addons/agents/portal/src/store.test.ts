import { describe, expect, it, vi } from 'vitest'
import { ApiClient } from './api'
import { createStore } from './store'
import type { RailgridContext } from './types'

interface StreamStub {
  send: (event: unknown) => void
  signal?: AbortSignal
}

function createWatchMockFetch(opts: { projectsStatus?: number; macosGate?: Promise<void> } = {}) {
  const listCounts = new Map<string, number>()
  const watches = new Map<string, StreamStub[]>()
  const inboxCalls: string[] = []
  let agentsPayload = [
    { metadata: { name: 'helper', resourceVersion: '1' }, spec: { displayName: 'Helper', runtime: { type: 'Model' } } },
  ]
  const encoder = new TextEncoder()

  const fetch: RailgridContext['fetch'] = async (input, init) => {
    const url = new URL(String(input), 'https://portal.example')
    const path = url.pathname
    if (path.includes('/inbox')) {
      inboxCalls.push(path)
      return new Response(JSON.stringify({ items: [{ id: 'req-1', createdAt: '2026-12-01T00:00:00Z', state: 'pending' }] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    const resource = path.split('/').pop() ?? ''
    if (url.searchParams.get('watch') === '1') {
      let controller!: ReadableStreamDefaultController<Uint8Array>
      const body = new ReadableStream<Uint8Array>({ start(c) { controller = c } })
      init?.signal?.addEventListener('abort', () => {
        try { controller.error(new DOMException('aborted', 'AbortError')) } catch { /* closed */ }
      })
      const stub: StreamStub = {
        send: ev => controller.enqueue(encoder.encode(JSON.stringify(ev) + '\n')),
        signal: init?.signal ?? undefined,
      }
      const list = watches.get(resource) ?? []
      list.push(stub)
      watches.set(resource, list)
      return new Response(body, { status: 200 })
    }
    if (resource === 'macosservers' && opts.macosGate) {
      await opts.macosGate
    }
    listCounts.set(resource, (listCounts.get(resource) ?? 0) + 1)
    if (resource === 'projects' && opts.projectsStatus && opts.projectsStatus !== 200) {
      return new Response(JSON.stringify({ kind: 'Status', code: opts.projectsStatus, message: 'the server could not find the requested resource' }), {
        status: opts.projectsStatus,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    const itemsByResource: Record<string, unknown[]> = {
      agents: agentsPayload,
      projects: [{ metadata: { name: 'app-1', resourceVersion: '1', creationTimestamp: '2026-12-01T00:00:00Z' }, spec: { displayName: 'App 1' } }],
      models: [{ metadata: { name: 'gpt-5', resourceVersion: '1' }, spec: { providerRef: { name: 'openai' }, model: 'gpt-5' } }],
      modelproviders: [{ metadata: { name: 'openai', resourceVersion: '1' }, spec: { type: 'openai' } }],
      linuxservers: [{ metadata: { name: 'edge-lin', resourceVersion: '1' }, spec: {} }],
      macosservers: [{ metadata: { name: 'edge-mac', resourceVersion: '1' }, spec: {} }],
    }
    return new Response(JSON.stringify({ metadata: { resourceVersion: '1' }, items: itemsByResource[resource] ?? [] }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }

  const ctx = {
    addon: 'agents',
    cluster: 'c-1',
    orgUUID: 'org-1',
    workspaceUUID: 'ws-1',
    user: { id: 'u-1', email: 'u1@example.com' },
    theme: 'dark',
    basePath: '/org-1/ws-1/addons/agents',
    subPath: 'threads',
    fetch,
    navigate: () => {},
    openTerminal: () => {},
    downloadKubeconfig: async () => {},
  } as unknown as RailgridContext

  return {
    api: new ApiClient(ctx),
    listCounts,
    watches,
    inboxCalls,
    setAgentsPayload: (next: typeof agentsPayload) => { agentsPayload = next },
  }
}

const tick = (ms = 15) => new Promise(resolve => setTimeout(resolve, ms))

describe('agents store watch hydration', () => {
  it('hydrates followed collections with a single list each and shares in-flight promises with ensure and inbox', async () => {
    const mock = createWatchMockFetch()
    const store = createStore(mock.api)
    const failingStates: boolean[] = []

    const stop = store.follow(['agents', 'projects', 'models', 'modelProviders', 'edges', 'inbox'], f => failingStates.push(f))
    // Concurrent ensure and initial inbox refresh must join the watch-initiated in-flight list instead of double-listing.
    const ensurePromise = store.ensure(['models', 'modelProviders'])
    const inboxPromise = store.refresh('inbox')

    await Promise.all([ensurePromise, inboxPromise])
    await tick()

    expect(mock.listCounts.get('agents')).toBe(1)
    expect(mock.listCounts.get('projects')).toBe(1)
    expect(mock.listCounts.get('models')).toBe(1)
    expect(mock.listCounts.get('modelproviders')).toBe(1)
    expect(mock.listCounts.get('linuxservers')).toBe(1)
    expect(mock.listCounts.get('macosservers')).toBe(1)
    expect(mock.inboxCalls.length).toBe(1)

    expect(store.agents.hasSnapshot).toBe(true)
    expect(store.agents.data.map(a => a.metadata.name)).toEqual(['helper'])
    expect(store.projects.data.map(p => p.name)).toEqual(['app-1'])
    expect(store.edges.data.map(e => `${e.kind}:${e.metadata.name}`)).toEqual(['LinuxServer:edge-lin', 'MacOSServer:edge-mac'])
    expect(store.pendingInbox().map(i => i.id)).toEqual(['req-1'])
    expect(failingStates).toEqual([])

    // Subsequent agent watch event updates store directly without re-listing agents and triggers inbox refresh.
    mock.watches.get('agents')?.[0]?.send({
      type: 'ADDED',
      object: { metadata: { name: 'builder', resourceVersion: '2' }, spec: { displayName: 'Builder', runtime: { type: 'Model' } } },
    })
    await tick()
    expect(mock.listCounts.get('agents')).toBe(1)
    expect(store.agents.data.map(a => a.metadata.name)).toEqual(['builder', 'helper'])
    expect(mock.inboxCalls.length).toBe(3)

    stop()
  })

  it('marks projectsAvailable=false when projects returns 404 without retrying or flagging watch failure', async () => {
    vi.useFakeTimers()
    try {
      const mock = createWatchMockFetch({ projectsStatus: 404 })
      const store = createStore(mock.api)
      const failingStates: boolean[] = []

      const stop = store.follow(['agents', 'projects'], f => failingStates.push(f))
      await vi.advanceTimersByTimeAsync(50)

      expect(store.projectsAvailable).toBe(false)
      expect(store.projects.hasSnapshot).toBe(true)
      expect(store.projects.data).toEqual([])
      expect(store.projects.error).toBeNull()
      expect(failingStates).toEqual([])
      expect(mock.listCounts.get('projects')).toBe(1)

      // Advancing past retry backoff windows must not re-list projects once stopped on 404.
      await vi.advanceTimersByTimeAsync(35_000)
      expect(mock.listCounts.get('projects')).toBe(1)

      stop()
    } finally {
      vi.useRealTimers()
    }
  })

  it('keeps edges loaded=false until both LinuxServer and MacOSServer streams sync', async () => {
    let releaseMac!: () => void
    const macosGate = new Promise<void>(resolve => { releaseMac = resolve })
    const mock = createWatchMockFetch({ macosGate })
    const store = createStore(mock.api)

    const stop = store.follow(['edges'])
    await tick()

    // Linux is synced and visible in data, but edges must remain loaded=false until macOS settles too.
    expect(store.edges.data.map(e => `${e.kind}:${e.metadata.name}`)).toEqual(['LinuxServer:edge-lin'])
    expect(store.edges.loaded).toBe(false)
    expect(store.edges.hasSnapshot).toBe(false)

    let ensured = false
    const ensurePromise = store.ensure(['edges']).then(() => { ensured = true })
    await tick()
    expect(ensured).toBe(false)

    releaseMac()
    await ensurePromise
    expect(ensured).toBe(true)
    expect(store.edges.loaded).toBe(true)
    expect(store.edges.hasSnapshot).toBe(true)
    expect(store.edges.data.map(e => `${e.kind}:${e.metadata.name}`)).toEqual(['LinuxServer:edge-lin', 'MacOSServer:edge-mac'])

    stop()
  })
})
