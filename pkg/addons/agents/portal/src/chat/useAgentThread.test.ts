import { describe, expect, it } from 'vitest'
import { effectScope, nextTick, ref } from 'vue'
import type { AddonContext } from '@portal/addons/addonContext'
import { useAgentThread, useWorkspaceAgents } from '@portal/agentkit/thread'

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

function sseResponse(frames: string[], holdOpen = false): Response {
  const enc = new TextEncoder()
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const frame of frames) {
        controller.enqueue(enc.encode(frame))
      }
      if (!holdOpen) controller.close()
    },
  })
  return new Response(stream, {
    status: 200,
    headers: { 'Content-Type': 'text/event-stream' },
  })
}

function flushMicrotasks(): Promise<void> {
  return new Promise(resolve => setTimeout(resolve, 30))
}

function makeCtx(
  fetchImpl: AddonContext['fetch'],
  cluster = 'cluster-1',
): AddonContext {
  return {
    addon: 'metric-desk',
    user: { id: 'user-1', email: 'analyst@railgrid.ai' },
    cluster,
    orgUUID: 'org-1',
    workspaceUUID: 'ws-1',
    theme: 'light',
    basePath: '/services/portal/o/org/ws/addons/metric-desk',
    subPath: 'ask',
    fetch: fetchImpl,
    navigate: () => {},
    openTerminal: () => {},
    downloadKubeconfig: async () => {},
    resourceRoutes: () => [
      {
        addon: 'semantic-ai',
        displayName: 'Semantic AI',
        group: 'semantic-ai.railgrid.ai',
        version: 'v1alpha1',
        routes: [{ resource: 'semanticmodels' }],
      },
    ],
  }
}

describe('useAgentThread composable', () => {
  it('loads sessions, hydrates snapshot, streams live item deltas, citations, and Generative UI', async () => {
    const scope = effectScope()
    const ctxRef = ref<AddonContext | null>(makeCtx(async (input) => {
      const url = String(input)
      if (url.endsWith('/session-list')) {
        return jsonResponse({ result: { items: [{ id: 's-1', title: 'Bakehouse' }] } })
      }
      if (url.endsWith('/item-list')) {
        return jsonResponse({
          result: {
            session: { id: 's-1', createdBy: 'user-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: 'x', updatedAt: 'x' },
            turns: [{ id: 't-1', sessionID: 's-1', actor: 'user-1', status: 'running', createdAt: '2026-12-12T00:00:00Z' }],
            items: [{ id: 'u-1', sessionID: 's-1', seq: 1, turnID: 't-1', type: 'user_message', status: 'completed', content: 'Top products?', createdAt: '2026-12-12T00:00:00Z', updatedAt: '2026-12-12T00:00:00Z' }],
            requests: [],
            eventSeq: 1,
          },
        })
      }
      if (url.includes('/events')) {
        return sseResponse([
          'id: 2\nevent: item.started\ndata: ' + JSON.stringify({
            sessionID: 's-1',
            turnID: 't-1',
            data: {
              item: {
                sessionID: 's-1',
                seq: 2,
                id: 'tc-1',
                turnID: 't-1',
                type: 'tool_call',
                status: 'in_progress',
                data: { callID: 'c1', name: 'semantic-ai__query', arguments: '{"limit":5}' },
                createdAt: '2026-12-12T00:00:01Z',
                updatedAt: '2026-12-12T00:00:01Z',
              },
            },
          }) + '\n\n',
          'id: 3\nevent: item.completed\ndata: ' + JSON.stringify({
            sessionID: 's-1',
            turnID: 't-1',
            data: {
              item: {
                sessionID: 's-1',
                seq: 2,
                id: 'tc-1',
                turnID: 't-1',
                type: 'tool_call',
                status: 'completed',
                content: '{"rows":5}',
                data: {
                  callID: 'c1',
                  name: 'semantic-ai__query',
                  sources: [{
                    object: {
                      group: 'semantic-ai.railgrid.ai',
                      version: 'v1alpha1',
                      resource: 'semanticmodels',
                      name: 'bakehouse-sales',
                      uid: '4921e695-afd4-4a11-b21e-000000000001',
                    },
                  }],
                  ui: {
                    id: 'chart-1',
                    title: 'Top Sales',
                    placement: 'inline',
                    html: '<div>Chart</div>',
                  },
                },
                createdAt: '2026-12-12T00:00:01Z',
                updatedAt: '2026-12-12T00:00:02Z',
              },
            },
          }) + '\n\n',
          'id: 4\nevent: item.started\ndata: ' + JSON.stringify({
            sessionID: 's-1',
            turnID: 't-1',
            data: {
              item: { sessionID: 's-1', seq: 3, id: 'a-1', turnID: 't-1', type: 'agent_message', status: 'in_progress', phase: 'final', content: 'Top: ', createdAt: '2026-12-12T00:00:03Z', updatedAt: '2026-12-12T00:00:03Z' },
            },
          }) + '\n\n',
          'id: 5\nevent: item.delta\ndata: ' + JSON.stringify({
            sessionID: 's-1',
            turnID: 't-1',
            itemID: 'a-1',
            data: { delta: 'Golden Gate' },
          }) + '\n\n',
          'id: 6\nevent: turn.completed\ndata: ' + JSON.stringify({
            sessionID: 's-1',
            data: {
              turn: { id: 't-1', sessionID: 's-1', actor: 'user-1', status: 'completed', createdAt: '2026-12-12T00:00:00Z' },
            },
          }) + '\n\n',
        ], true)
      }
      throw new Error(`unexpected url ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctxRef, {
      agent: 'bi-analyst',
      autoSelectLatest: true,
    }))!

    await flushMicrotasks()
    await nextTick()

    expect(thread.sessions.value.map(s => s.id)).toEqual(['s-1'])
    expect(thread.sessionID.value).toBe('s-1')
    expect(thread.messages.value.length).toBe(2)
    expect(thread.messages.value[0].content).toBe('Top products?')
    expect(thread.messages.value[1].content).toBe('Top: Golden Gate')
    expect(thread.citedObjects.value[0]?.name).toBe('bakehouse-sales')
    expect(thread.citationIndex.value.get('o_4921e695afd4')?.name).toBe('bakehouse-sales')
    expect(thread.uiArtifacts.value[0]?.title).toBe('Top Sales')
    expect(thread.busy.value).toBe(false)

    scope.stop()
  })

  it('lazily creates session on send, manages optimistic turns, and settles journal echo', async () => {
    const scope = effectScope()
    const createdSessions: string[] = []
    const createPayloads: Array<Record<string, unknown>> = []

    const ctxRef = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const body = init?.body ? JSON.parse(String(init.body)) as { input?: Record<string, unknown> } : null
      if (url.endsWith('/session-list')) {
        return jsonResponse({ result: { items: [] } })
      }
      if (url.endsWith('/create-session')) {
        if (body?.input) createPayloads.push(body.input)
        return jsonResponse({
          result: {
            id: String(body?.input?.id ?? 's-new'),
            createdBy: 'analyst@railgrid.ai',
            visibility: 'private',
            eventSeq: 0,
            itemSeq: 0,
            createdAt: '2026-12-12T00:00:00Z',
            updatedAt: '2026-12-12T00:00:00Z',
          },
        })
      }
      if (url.includes('/events')) {
        return sseResponse([], true)
      }
      if (url.endsWith('/turn')) {
        return jsonResponse({
          result: {
            turn: { id: 't-new', sessionID: String(body?.input?.sessionID), actor: 'analyst@railgrid.ai', status: 'running', createdAt: '2026-12-12T00:00:01Z' },
          },
        })
      }
      throw new Error(`unexpected url ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctxRef, {
      agent: 'bi-analyst',
      onSessionCreated: s => createdSessions.push(s.id),
    }))!

    await flushMicrotasks()
    const turn = await thread.send('Compare revenue by franchise')
    expect(turn?.id).toBe('t-new')
    expect(String(createPayloads[0]?.id)).toMatch(/^chat-/)
    expect(createdSessions).toEqual([thread.sessionID.value])
    expect(thread.messages.value.some(m => m.role === 'user' && m.content === 'Compare revenue by franchise')).toBe(true)
    expect(thread.messages.value.map(m => m.role)).toEqual(['user', 'assistant'])

    scope.stop()
  })

  it('applies opening user_message item returned from POST .../turn immediately before SSE delivers it', async () => {
    const scope = effectScope()
    const ctxRef = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const body = init?.body ? JSON.parse(String(init.body)) as { input?: Record<string, unknown> } : null
      if (url.endsWith('/session-list')) {
        return jsonResponse({ result: { items: [] } })
      }
      if (url.endsWith('/create-session')) {
        return jsonResponse({
          result: {
            id: String(body?.input?.id ?? 's-item'),
            createdBy: 'analyst@railgrid.ai',
            visibility: 'private',
            eventSeq: 0,
            itemSeq: 0,
            createdAt: '2026-12-30T16:00:00Z',
            updatedAt: '2026-12-30T16:00:00Z',
          },
        })
      }
      if (url.includes('/events')) {
        return sseResponse([], true)
      }
      if (url.endsWith('/turn')) {
        return jsonResponse({
          result: {
            turn: { id: 't-item', sessionID: String(body?.input?.sessionID), actor: 'analyst@railgrid.ai', status: 'running', createdAt: '2026-12-30T16:00:01Z' },
            item: {
              id: 'u-t-item',
              sessionID: String(body?.input?.sessionID),
              turnID: 't-item',
              type: 'user_message',
              role: 'user',
              status: 'completed',
              seq: 1,
              content: 'Instant opening message',
              createdAt: '2026-12-30T16:00:01Z',
            },
          },
        })
      }
      throw new Error(`unexpected url ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctxRef, { agent: 'bi-analyst' }))!
    await flushMicrotasks()
    await thread.send('Instant opening message')

    expect(thread.messages.value.map(m => ({ id: m.id, role: m.role }))).toEqual([
      { id: 'u-t-item', role: 'user' },
      { id: 'turn:t-item', role: 'assistant' },
    ])

    scope.stop()
  })

  it('resolves approval and multi-question respond verbs and supports steer and interrupt', async () => {
    const scope = effectScope()
    const posted: Array<{ verb: string; input: Record<string, unknown> }> = []

    const ctxRef = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const body = init?.body ? JSON.parse(String(init.body)) as { input?: Record<string, unknown> } : {}
      const verb = url.split('?')[0].split('/').pop() || ''
      if (verb !== 'events' && verb !== 'session-list' && verb !== 'item-list') {
        posted.push({ verb, input: body.input ?? {} })
      }
      if (verb === 'session-list') return jsonResponse({ result: { items: [{ id: 's-9' }] } })
      if (verb === 'item-list') {
        return jsonResponse({
          result: {
            turns: [{ id: 't-9', sessionID: 's-9', actor: 'u', status: 'waiting', createdAt: '2026-12-12T00:00:00Z' }],
            items: [
              { id: 'u-9', sessionID: 's-9', seq: 1, turnID: 't-9', type: 'user_message', status: 'completed', content: 'Run audit', createdAt: 'x', updatedAt: 'x' },
              {
                id: 'inq-1',
                sessionID: 's-9',
                seq: 2,
                turnID: 't-9',
                type: 'input',
                status: 'in_progress',
                data: {
                  id: 'req-q',
                  sessionID: 's-9',
                  turnID: 't-9',
                  kind: 'input',
                  prompt: 'Region?',
                  state: 'pending',
                  createdAt: 'x',
                },
                createdAt: 'x',
                updatedAt: 'x',
              },
            ],
            requests: [
              {
                id: 'req-q',
                sessionID: 's-9',
                turnID: 't-9',
                kind: 'input',
                prompt: 'Region?',
                state: 'pending',
                createdAt: 'x',
              },
            ],
            eventSeq: 2,
          },
        })
      }
      if (verb === 'events') return sseResponse([], true)
      if (verb === 'respond') {
        return jsonResponse({
          result: {
            request: {
              id: 'req-q',
              sessionID: 's-9',
              turnID: 't-9',
              kind: 'input',
              state: 'resolved',
              response: { answer: String(body.input?.answer ?? '') },
              createdAt: 'x',
            },
          },
        })
      }
      if (verb === 'steer') {
        return jsonResponse({
          result: { item: { id: 'st-9', sessionID: 's-9', seq: 3, turnID: 't-9', type: 'user_message', status: 'completed', content: 'Prefer APAC', data: { steer: true }, createdAt: 'x', updatedAt: 'x' } },
        })
      }
      if (verb === 'interrupt') return jsonResponse({ result: { turn: { id: 't-9', status: 'interrupted' } } })
      throw new Error(`unexpected verb ${verb}`)
    }))

    const thread = scope.run(() => useAgentThread(ctxRef, {
      agent: 'bi-analyst',
      sessionID: 's-9',
    }))!

    await flushMicrotasks()
    expect(thread.pendingRequest.value?.id).toBe('req-q')
    expect(thread.workingLabel.value).toBe('Waiting for your answer')

    await thread.respond('req-q', { answer: { region: 'APAC', owner: null } })
    expect(thread.pendingRequest.value).toBeUndefined()
    expect(posted.find(p => p.verb === 'respond')?.input.answer).toBe('{"region":"APAC","owner":null}')

    await thread.steer('Prefer APAC')
    expect(posted.find(p => p.verb === 'steer')?.input.turnID).toBe('t-9')

    await thread.interrupt()
    expect(posted.find(p => p.verb === 'interrupt')?.input.turnID).toBe('t-9')

    scope.stop()
  })

  it('stops on fatal 404 error and isolates state when cluster or agent switches', async () => {
    const scope = effectScope()
    const agentRef = ref('missing-agent')
    const ctxRef = ref(makeCtx(async (input) => {
      const url = String(input)
      if (url.endsWith('/session-list')) return jsonResponse({ result: { items: [{ id: 's-404' }] } })
      if (url.endsWith('/item-list')) return jsonResponse({ error: { code: 'not_found', message: 'Session not found' } }, 404)
      throw new Error(`unexpected url ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctxRef, {
      agent: agentRef,
      autoSelectLatest: true,
    }))!

    await flushMicrotasks()
    expect(thread.status.value).toBe('closed')
    expect(thread.error.value).toContain('Session not found')

    agentRef.value = ''
    await nextTick()
    expect(thread.sessionID.value).toBe('')
    expect(thread.messages.value).toEqual([])

    scope.stop()
  })

  it('aborts SSE recovery on scope disposal during in-flight loadSessions, createSession, and sendTurn', async () => {
    let resolveSessions!: (r: Response) => void
    let sessionsAborted = false
    let eventsCalls = 0
    const s1 = effectScope()
    const ctx1 = ref(makeCtx(async (input, init) => {
      const url = String(input)
      if (url.endsWith('/session-list')) {
        init?.signal?.addEventListener('abort', () => { sessionsAborted = true }, { once: true })
        return await new Promise<Response>(resolve => { resolveSessions = resolve })
      }
      if (url.includes('/events')) eventsCalls++
      throw new Error(`unexpected ${url}`)
    }))
    const t1 = s1.run(() => useAgentThread(ctx1, { agent: 'bi-analyst', autoSelectLatest: true }))!
    await nextTick()
    s1.stop()
    expect(sessionsAborted).toBe(true)
    expect(t1.sessionsLoading.value).toBe(false)
    resolveSessions(jsonResponse({ result: { items: [{ id: 's-1' }] } }))
    await flushMicrotasks()
    expect(eventsCalls).toBe(0)

    let resolveCreate!: (r: Response) => void
    let resolveTurn!: (r: Response) => void
    const s2 = effectScope()
    const ctx2 = ref(makeCtx(async (input) => {
      const url = String(input)
      if (url.endsWith('/session-list')) return jsonResponse({ result: { items: [] } })
      if (url.endsWith('/create-session')) return await new Promise<Response>(resolve => { resolveCreate = resolve })
      if (url.endsWith('/turn')) return await new Promise<Response>(resolve => { resolveTurn = resolve })
      if (url.includes('/events')) {
        eventsCalls++
        return sseResponse([], true)
      }
      throw new Error(`unexpected ${url}`)
    }))
    const t2 = s2.run(() => useAgentThread(ctx2, { agent: 'bi-analyst', autoLoadSessions: false }))!
    const pCreate = t2.send('first')
    await nextTick()
    s2.stop()
    resolveCreate(jsonResponse({ result: { id: 's-late' } }))
    await pCreate
    expect(eventsCalls).toBe(0)

    const s3 = effectScope()
    let s3Events = 0
    const ctx3 = ref(makeCtx(async (input) => {
      const url = String(input)
      if (url.endsWith('/item-list')) {
        return jsonResponse({ result: { session: { id: 's-existing' }, turns: [], items: [], requests: [], eventSeq: 0 } })
      }
      if (url.endsWith('/turn')) return await new Promise<Response>(resolve => { resolveTurn = resolve })
      if (url.includes('/events')) {
        s3Events++
        return sseResponse([], false)
      }
      throw new Error(`unexpected ${url}`)
    }))
    const t3 = s3.run(() => useAgentThread(ctx3, { agent: 'bi-analyst', autoLoadSessions: false }))!
    await t3.selectSession('s-existing')
    await flushMicrotasks()
    const prevEvents = s3Events
    const pTurn = t3.send('second')
    await nextTick()
    s3.stop()
    resolveTurn(jsonResponse({ result: { turn: { id: 't-late', sessionID: 's-existing', status: 'running', createdAt: '2026-12-12T00:00:00Z' } } }))
    await pTurn
    expect(s3Events).toBe(prevEvents)
  })

  it('guards concurrent send, session switches during create/send/steer/respond, and agent switches', async () => {
    let createCalls = 0
    let resolveCreate!: (r: Response) => void
    let resolveRespond1!: (r: Response) => void
    let resolveRespond2!: (r: Response) => void
    const scope = effectScope()
    const agentRef = ref('bi-analyst')

    const ctxRef = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const body = init?.body ? JSON.parse(String(init.body)) as { input?: Record<string, unknown> } : {}
      if (url.endsWith('/session-list')) return jsonResponse({ result: { items: [{ id: 's-other' }] } })
      if (url.endsWith('/create-session')) {
        createCalls++
        return await new Promise<Response>(resolve => { resolveCreate = resolve })
      }
      if (url.endsWith('/item-list')) {
        return jsonResponse({
          result: {
            session: { id: String(body.input?.sessionID) },
            turns: [{ id: 't-other', sessionID: String(body.input?.sessionID), status: 'running', createdAt: '2026-12-12T00:00:00Z' }],
            items: [],
            requests: [],
            eventSeq: 0,
          },
        })
      }
      if (url.includes('/events')) return sseResponse([], true)
      if (url.endsWith('/respond')) {
        if (body.input?.requestID === 'req-1') return await new Promise<Response>(resolve => { resolveRespond1 = resolve })
        if (body.input?.requestID === 'req-2') return await new Promise<Response>(resolve => { resolveRespond2 = resolve })
      }
      throw new Error(`unexpected ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctxRef, { agent: agentRef, autoLoadSessions: false }))!

    // Concurrent send() on blank thread must only create one session.
    const p1 = thread.send('msg 1')
    const p2 = thread.send('msg 2')
    expect(createCalls).toBe(1)

    // Switch session while createSession is in flight: stale createSession must not hijack s-other.
    await thread.selectSession('s-other')
    resolveCreate(jsonResponse({ result: { id: 's-stale' } }))
    await Promise.all([p1, p2])
    expect(thread.sessionID.value).toBe('s-other')
    expect(thread.sending.value).toBe(false)

    // Overlapping respond() calls keep responding=true until both settle, and ignore stale session responses.
    const r1 = thread.respond('req-1', { approved: true })
    const r2 = thread.respond('req-2', { approved: false })
    expect(thread.responding.value).toBe(true)
    resolveRespond1(jsonResponse({ result: { request: { id: 'req-1', state: 'resolved', response: { approved: true } } } }))
    await r1
    expect(thread.responding.value).toBe(true)

    // Switching agent resets responding immediately even while r2 is pending.
    agentRef.value = 'other-agent'
    await nextTick()
    expect(thread.responding.value).toBe(false)
    expect(thread.sending.value).toBe(false)
    expect(thread.busy.value).toBe(false)

    resolveRespond2(jsonResponse({ result: { request: { id: 'req-2', state: 'resolved', response: { approved: false } } } }))
    await r2
    expect(thread.error.value).toBe('')

    scope.stop()
  })

  it('recovers SSE after fatal load error and prevents loadSessions from hijacking active sessions', async () => {
    let failItems = true
    let resolveSessions!: (r: Response) => void
    let eventsOpened = 0
    const scope = effectScope()
    const sidRef = ref<string | undefined>(undefined)

    const ctxRef = ref(makeCtx(async (input) => {
      const url = String(input)
      if (url.endsWith('/session-list')) {
        return await new Promise<Response>(resolve => { resolveSessions = resolve })
      }
      if (url.endsWith('/item-list')) {
        if (failItems) return jsonResponse({ error: { code: 'not_found', message: 'Missing' } }, 404)
        return jsonResponse({ result: { session: { id: 's-1' }, turns: [], items: [], requests: [], eventSeq: 0 } })
      }
      if (url.endsWith('/create-session')) {
        return jsonResponse({ result: { id: 's-local', title: 'Local' } })
      }
      if (url.endsWith('/turn')) {
        return jsonResponse({ result: { turn: { id: 't-ok', sessionID: 's-1', status: 'running', createdAt: '2026-12-12T00:00:00Z' } } })
      }
      if (url.includes('/events')) {
        eventsOpened++
        return sseResponse([], true)
      }
      throw new Error(`unexpected ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctxRef, {
      agent: 'bi-analyst',
      sessionID: sidRef,
      autoSelectLatest: true,
    }))!

    // User creates a local session while initial loadSessions is still pending.
    await nextTick()
    await thread.send('Hello local')
    expect(thread.sessionID.value).toBe('s-local')

    // Initial loadSessions resolves later: must preserve s-local and NOT auto-select s-remote.
    resolveSessions(jsonResponse({ result: { items: [{ id: 's-remote', title: 'Remote' }] } }))
    await flushMicrotasks()
    expect(thread.sessionID.value).toBe('s-local')
    expect(thread.sessions.value.map(s => s.id)).toEqual(['s-local', 's-remote'])

    // Fatal 404 on selectSession clears followAbort so a later sendTurn recovers SSE.
    await thread.selectSession('s-1')
    expect(thread.status.value).toBe('closed')
    const eventsBeforeSend = eventsOpened
    failItems = false
    await thread.send('Retry on s-1')
    expect(eventsOpened).toBe(eventsBeforeSend + 1)

    scope.stop()
  })

  it('prevents autoSelectLatest from hijacking in-flight createSession and isolates send/respond epochs across sessions', async () => {
    let resolveSessions!: (r: Response) => void
    let resolveCreate!: (r: Response) => void
    let resolveSendA!: (r: Response) => void
    let resolveSendB!: (r: Response) => void
    let resolveRespondA!: (r: Response) => void
    let sendBCalls = 0
    const sendTurns: string[] = []

    const scope = effectScope()
    const ctxRef = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const body = init?.body ? JSON.parse(String(init.body)) as { input?: Record<string, unknown> } : {}
      if (url.endsWith('/session-list')) {
        return await new Promise<Response>(resolve => { resolveSessions = resolve })
      }
      if (url.endsWith('/create-session')) {
        return await new Promise<Response>(resolve => { resolveCreate = resolve })
      }
      if (url.endsWith('/item-list')) {
        const sid = String(body.input?.sessionID)
        return jsonResponse({
          result: {
            session: { id: sid },
            turns: sid === 's-b'
              ? [{ id: 't-b0', sessionID: 's-b', status: 'interrupted', createdAt: '2026-12-12T00:00:00Z' }]
              : [],
            items: [],
            requests: [],
            eventSeq: 0,
          },
        })
      }
      if (url.includes('/events')) return sseResponse([], true)
      if (url.endsWith('/turn')) {
        const sid = String(body.input?.sessionID)
        sendTurns.push(sid)
        if (sid === 's-a') return await new Promise<Response>(resolve => { resolveSendA = resolve })
        if (sid === 's-b') {
          sendBCalls++
          return await new Promise<Response>(resolve => { resolveSendB = resolve })
        }
        return jsonResponse({ result: { turn: { id: `t-${sid}`, sessionID: sid, status: 'running', createdAt: '2026-12-12T00:00:01Z' } } })
      }
      if (url.endsWith('/respond')) {
        return await new Promise<Response>(resolve => { resolveRespondA = resolve })
      }
      throw new Error(`unexpected ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctxRef, {
      agent: 'bi-analyst',
      autoSelectLatest: true,
    }))!

    // 1. User initiates send() BEFORE initial loadSessions resolves: autoSelectLatest must not hijack.
    await nextTick()
    const sendPromise = thread.send('Important new query')
    resolveSessions(jsonResponse({ result: { items: [{ id: 's-old', title: 'Old' }] } }))
    await flushMicrotasks()
    expect(thread.sessionID.value).toBe('')
    resolveCreate(jsonResponse({ result: { id: 's-a', title: 'New' } }))
    await flushMicrotasks()
    expect(thread.sessionID.value).toBe('s-a')

    // While sendTurn on s-a is in flight, switch to s-b and trigger send/respond isolation checks.
    const rA = thread.respond('req-a', { approved: true })
    expect(thread.sending.value).toBe(true)
    expect(thread.responding.value).toBe(true)

    await thread.selectSession('s-b')
    expect(thread.sending.value).toBe(false)
    expect(thread.responding.value).toBe(false)

    // Abandoned sendTurn / respond from s-a settling must NOT clear s-b's new sending lock.
    const sB1 = thread.send('Go on')
    const sB2 = thread.send('Duplicate')
    expect(sendBCalls).toBe(1)
    expect(thread.sending.value).toBe(true)

    resolveSendA(jsonResponse({ result: { turn: { id: 't-sa', sessionID: 's-a', status: 'running', createdAt: '2026-12-12T00:00:01Z' } } }))
    resolveRespondA(jsonResponse({ result: { request: { id: 'req-a', state: 'resolved', response: { approved: true } } } }))
    await Promise.all([sendPromise, rA])
    expect(sendTurns).toEqual(['s-a', 's-b'])
    expect(thread.sending.value).toBe(true)

    resolveSendB(jsonResponse({ result: { turn: { id: 't-b1', sessionID: 's-b', status: 'running', createdAt: '2026-12-12T00:00:02Z' } } }))
    await Promise.all([sB1, sB2])
    expect(thread.sending.value).toBe(false)

    scope.stop()
  })

  it('handles onSessionCreated errors/session switches safely and keeps citationIndex identity stable across text deltas', async () => {
    let throwInHook = true
    let eventsCalls = 0
    let sendCount = 0
    const sentTo: string[] = []
    let hookThread!: ReturnType<typeof useAgentThread>

    const scope = effectScope()
    const ctxRef = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const body = init?.body ? JSON.parse(String(init.body)) as { input?: Record<string, unknown> } : {}
      if (url.endsWith('/create-session')) {
        return jsonResponse({ result: { id: `s-created-${++sendCount}` } })
      }
      if (url.endsWith('/turn')) {
        sentTo.push(String(body.input?.sessionID))
        return jsonResponse({ result: { turn: { id: `t-${sendCount}`, sessionID: String(body.input?.sessionID), status: 'running', createdAt: '2026-12-12T00:00:01Z' } } })
      }
      if (url.includes('/events')) {
        eventsCalls++
        if (eventsCalls === 1) {
          return jsonResponse({ error: { code: 'not_found', message: 'Not ready yet' } }, 404)
        }
        return sseResponse([
          'id: 1\nevent: item.completed\ndata: ' + JSON.stringify({
            sessionID: 's-2',
            turnID: 't-2',
            data: {
              item: {
                id: 'tc-cite',
                sessionID: 's-2',
                seq: 1,
                turnID: 't-2',
                type: 'tool_call',
                status: 'completed',
                data: {
                  callID: 'c1',
                  name: 'semantic-ai__get',
                  sources: [{ object: { version: 'v1alpha1', resource: 'semanticmodels', name: 'm1', uid: '4921e695-afd4-4a11-b21e-000000000099' } }],
                },
                createdAt: 'x',
                updatedAt: 'x',
              },
            },
          }) + '\n\n',
          'id: 2\nevent: item.started\ndata: ' + JSON.stringify({
            sessionID: 's-2',
            turnID: 't-2',
            data: { item: { id: 'a-cite', sessionID: 's-2', seq: 2, turnID: 't-2', type: 'agent_message', status: 'in_progress', phase: 'final', content: 'A', createdAt: 'x', updatedAt: 'x' } },
          }) + '\n\n',
          'id: 3\nevent: item.delta\ndata: ' + JSON.stringify({ sessionID: 's-2', turnID: 't-2', itemID: 'a-cite', data: { delta: 'B' } }) + '\n\n',
        ], true)
      }
      if (url.endsWith('/item-list')) {
        return jsonResponse({ result: { session: { id: String(body.input?.sessionID) }, turns: [], items: [], requests: [], eventSeq: 0 } })
      }
      throw new Error(`unexpected ${url}`)
    }))

    hookThread = scope.run(() => useAgentThread(ctxRef, {
      agent: 'bi-analyst',
      autoLoadSessions: false,
      onSessionCreated: () => {
        if (throwInHook) {
          throwInHook = false
          hookThread.newSession()
          throw new Error('hook switched session')
        }
      },
    }))!

    // Throwing + switching inside onSessionCreated must not append optimistic message to new blank session or call sendTurn.
    await hookThread.send('Aborted by hook').catch(() => {})
    expect(hookThread.sessionID.value).toBe('')
    expect(hookThread.messages.value).toEqual([])
    expect(sentTo).toEqual([])
    expect(hookThread.sending.value).toBe(false)

    // On subsequent session, SSE streams citation + text deltas: citationIndex identity must stay stable across text deltas.
    await hookThread.selectSession('s-2')
    await flushMicrotasks()
    const indexAfterTool = hookThread.citationIndex.value
    expect(indexAfterTool.get('o_4921e695afd4')?.name).toBe('m1')
    expect(hookThread.messages.value.some(m => m.content === 'AB')).toBe(true)
    expect(hookThread.citationIndex.value).toBe(indexAfterTool)

    scope.stop()
  })

  it('renameSession and deleteSession update sessions, active session, and respect errors/scope switches', async () => {
    const scope = effectScope()
    let failNext = false
    const ctx = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const parsed = init?.body ? JSON.parse(String(init.body)) : {}
      const payload = parsed.input ?? parsed
      if (url.endsWith('/session-list')) {
        return jsonResponse({
          result: {
            items: [
              { id: 's-1', title: 'Initial title', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' },
              { id: 's-2', title: 'Second title', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:01:00Z' },
            ],
          },
        })
      }
      if (url.endsWith('/item-list')) {
        return jsonResponse({
          result: {
            session: { id: payload.sessionID, title: payload.sessionID === 's-1' ? 'Initial title' : 'Second title', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' },
            items: [],
            hasMore: false,
          },
        })
      }
      if (url.includes('/events')) {
        return sseResponse(['event: snapshot\ndata: {"seq":1,"items":[]}\n\n'])
      }
      if (url.endsWith('/edit-session')) {
        if (failNext) return jsonResponse({ error: { message: 'Rename forbidden' } }, 403)
        return jsonResponse({ result: { id: payload.sessionID, title: payload.title, createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:02:00Z' } })
      }
      if (url.endsWith('/discard-session')) {
        if (failNext) return jsonResponse({ error: { message: 'Delete blocked' } }, 500)
        return jsonResponse({ result: {} })
      }
      throw new Error(`unexpected URL ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctx, { agent: 'workspace-assistant' }))!
    await flushMicrotasks()
    await thread.selectSession('s-1')
    await flushMicrotasks()

    const renamed = await thread.renameSession('s-1', 'Updated title')
    expect(renamed?.title).toBe('Updated title')
    expect(thread.session.value?.title).toBe('Updated title')
    expect(thread.sessions.value.find(s => s.id === 's-1')?.title).toBe('Updated title')

    failNext = true
    await expect(thread.renameSession('s-1', 'Ignored')).rejects.toThrow(/Rename forbidden/)
    expect(thread.error.value).toBe('')
    await expect(thread.deleteSession('s-1')).rejects.toThrow(/Delete blocked/)
    expect(thread.error.value).toBe('')
    expect(thread.sessions.value.map(s => s.id)).toEqual(['s-1', 's-2'])
    failNext = false

    const deletedActive = await thread.deleteSession('s-1')
    expect(deletedActive).toBe(true)
    expect(thread.sessionID.value).toBe('')
    expect(thread.sessions.value.map(s => s.id)).toEqual(['s-2'])

    scope.stop()
  })

  it('renameSession and deleteSession reconcile against in-flight loadSessions and concurrent mutations', async () => {
    const scope = effectScope()
    let releaseList!: (res: Response) => void
    let releaseFirstRename!: (res: Response) => void
    let renameCall = 0
    let listCall = 0

    const ctx = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const parsed = init?.body ? JSON.parse(String(init.body)) : {}
      const payload = parsed.input ?? parsed
      if (url.endsWith('/session-list')) {
        listCall++
        if (listCall === 1) {
          return jsonResponse({
            result: {
              items: [
                { id: 's-1', title: 'Orig 1', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' },
                { id: 's-2', title: 'Orig 2', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:01:00Z' },
              ],
            },
          })
        }
        return await new Promise<Response>((resolve) => {
          releaseList = resolve
        })
      }
      if (url.endsWith('/edit-session')) {
        renameCall++
        if (renameCall === 1) {
          return await new Promise<Response>((resolve) => {
            releaseFirstRename = resolve
          })
        }
        return jsonResponse({ result: { id: payload.sessionID, title: payload.title, createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:02:00Z' } })
      }
      if (url.endsWith('/discard-session')) {
        return jsonResponse({ result: {} })
      }
      throw new Error(`unexpected URL ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctx, { agent: 'workspace-assistant' }))!
    await flushMicrotasks()

    const slowList = thread.loadSessions()
    const slowRename = thread.renameSession('s-1', 'Stale Title')
    await expect(thread.renameSession('s-1', 'Newest Title')).resolves.toMatchObject({ title: 'Newest Title' })
    await expect(thread.deleteSession('s-2')).resolves.toBe(true)

    releaseList(jsonResponse({
      result: {
        items: [
          { id: 's-1', title: 'Orig 1', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' },
          { id: 's-2', title: 'Orig 2', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:01:00Z' },
        ],
      },
    }))
    await slowList

    releaseFirstRename(jsonResponse({
      result: { id: 's-1', title: 'Stale Title', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:01:30Z' },
    }))
    await expect(slowRename).resolves.toBeUndefined()

    expect(thread.sessions.value.map(s => ({ id: s.id, title: s.title }))).toEqual([
      { id: 's-1', title: 'Newest Title' },
    ])

    // Test renameStartSeq vs renameCommitSeq: start rename before loadSessions, commit rename before stale loadSessions resolves,
    // then confirm a subsequent fresh loadSessions (e.g., Tab B update) overwrites the local overlay cleanly.
    listCall = 1
    let releaseConcurrentList!: (res: Response) => void
    let releaseCommitRename!: (res: Response) => void
    const prevFetch = ctx.value.fetch
    ctx.value = makeCtx(async (input, init) => {
      const url = String(input)
      if (url.endsWith('/session-list')) {
        listCall++
        if (listCall === 2) {
          return await new Promise<Response>((resolve) => {
            releaseConcurrentList = resolve
          })
        }
        return jsonResponse({
          result: {
            items: [
              { id: 's-1', title: 'Tab B Server Title', createdBy: 'u1', visibility: 'private', eventSeq: 2, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:05:00Z' },
            ],
          },
        })
      }
      if (url.endsWith('/edit-session')) {
        return await new Promise<Response>((resolve) => {
          releaseCommitRename = resolve
        })
      }
      return prevFetch(input, init)
    })

    const committedRename = thread.renameSession('s-1', 'Committed Local Title')
    const concurrentList = thread.loadSessions()
    releaseCommitRename(jsonResponse({
      result: { id: 's-1', title: 'Committed Local Title', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:03:00Z' },
    }))
    await committedRename
    releaseConcurrentList(jsonResponse({
      result: {
        items: [
          { id: 's-1', title: 'Pre-Rename Server Title', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:02:00Z' },
        ],
      },
    }))
    await concurrentList
    expect(thread.sessions.value[0]?.title).toBe('Committed Local Title')

    await thread.loadSessions()
    expect(thread.sessions.value[0]?.title).toBe('Tab B Server Title')

    scope.stop()
  })

  it('syncSessionIntoList clears omitted activeTurnStatus and startFollow compares RFC3339Nano updatedAt safely', async () => {
    const scope = effectScope()
    const enc = new TextEncoder()
    let sseController!: ReadableStreamDefaultController<Uint8Array>
    let releaseStaleList!: (res: Response) => void
    let listNum = 0

    const ctx = ref(makeCtx(async (input) => {
      const url = String(input)
      if (url.endsWith('/session-list')) {
        listNum++
        if (listNum === 1) {
          return jsonResponse({
            result: {
              items: [
                {
                  id: 's-1',
                  title: 'Original',
                  activeTurnID: 't-1',
                  activeTurnStatus: 'waiting',
                  activeRequestKind: 'input',
                  createdBy: 'u1',
                  visibility: 'private',
                  eventSeq: 1,
                  itemSeq: 1,
                  createdAt: '2026-12-12T21:00:00Z',
                  updatedAt: '2026-12-12T21:00:00Z',
                },
              ],
            },
          })
        }
        return await new Promise<Response>((resolve) => {
          releaseStaleList = resolve
        })
      }
      if (url.endsWith('/item-list')) {
        return jsonResponse({
          result: {
            session: {
              id: 's-1',
              title: 'Original',
              activeTurnID: 't-1',
              activeTurnStatus: 'waiting',
              activeRequestKind: 'input',
              createdBy: 'u1',
              visibility: 'private',
              eventSeq: 1,
              itemSeq: 1,
              createdAt: '2026-12-12T21:00:00Z',
              updatedAt: '2026-12-12T21:00:00Z',
            },
            items: [],
            turns: [],
            requests: [],
            eventSeq: 1,
          },
        })
      }
      if (url.includes('/events')) {
        const stream = new ReadableStream<Uint8Array>({
          start(c) {
            sseController = c
          },
        })
        return new Response(stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
      }
      if (url.endsWith('/edit-session')) {
        return jsonResponse({
          result: {
            id: 's-1',
            title: 'Local T1',
            createdBy: 'u1',
            visibility: 'private',
            eventSeq: 2,
            itemSeq: 1,
            createdAt: '2026-12-12T21:00:00Z',
            updatedAt: '2026-12-12T21:00:00.5Z',
          },
        })
      }
      throw new Error(`unexpected URL ${url}`)
    }))

    const thread = scope.run(() => useAgentThread(ctx, { agent: 'workspace-assistant' }))!
    await flushMicrotasks()
    await thread.selectSession('s-1')
    await flushMicrotasks()

    // Start a pre-rename loadSessions(), commit local rename at .5Z, then emit a non-session turn.completed SSE frame
    // followed by a stale pre-rename session.updated frame.
    const staleListPromise = thread.loadSessions()
    await expect(thread.renameSession('s-1', 'Local T1')).resolves.toMatchObject({ title: 'Local T1' })
    sseController.enqueue(enc.encode('event: turn.completed\ndata: {"seq":2,"sessionID":"s-1","type":"turn.completed","createdAt":"2026-12-12T21:00:00.6Z","data":{"turn":{"id":"t-1","sessionID":"s-1","actor":"u1","status":"completed","createdAt":"2026-12-12T21:00:00Z"}}}\n\n'))
    await flushMicrotasks()
    expect(thread.session.value?.title).toBe('Local T1')
    expect(thread.session.value?.updatedAt).toBe('2026-12-12T21:00:00.6Z')
    expect(thread.session.value?.eventSeq).toBe(2)

    sseController.enqueue(enc.encode('event: session.updated\ndata: {"seq":3,"sessionID":"s-1","type":"session.updated","data":{"session":{"id":"s-1","title":"Older Pre-Rename","createdBy":"u1","visibility":"private","eventSeq":3,"itemSeq":1,"createdAt":"2026-12-12T21:00:00Z","updatedAt":"2026-12-12T21:00:00Z"}}}\n\n'))
    await flushMicrotasks()

    // Older frame at 21:00:00Z (< 21:00:00.5Z despite "." < "Z") must NOT revert Local T1,
    // AND omitted activeTurnID/activeTurnStatus/activeRequestKind must clear the waiting state on sessions.value!
    expect(thread.session.value?.title).toBe('Local T1')
    expect(thread.sessions.value[0]?.activeTurnStatus).toBeUndefined()
    expect(thread.sessions.value[0]?.activeTurnID).toBeUndefined()
    expect(thread.sessions.value[0]?.activeRequestKind).toBeUndefined()

    // Stale in-flight list resolving afterward must still preserve Local T1.
    releaseStaleList(jsonResponse({
      result: {
        items: [{ id: 's-1', title: 'Original', createdBy: 'u1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: '2026-12-12T21:00:00Z', updatedAt: '2026-12-12T21:00:00Z' }],
      },
    }))
    await staleListPromise
    expect(thread.sessions.value[0]?.title).toBe('Local T1')

    // Newer server session.updated at .8Z (> .5Z) must replace Local T1 cleanly.
    sseController.enqueue(enc.encode('event: session.updated\ndata: {"seq":4,"sessionID":"s-1","type":"session.updated","data":{"session":{"id":"s-1","title":"Tab B Newer","createdBy":"u1","visibility":"private","eventSeq":4,"itemSeq":1,"createdAt":"2026-12-12T21:00:00Z","updatedAt":"2026-12-12T21:00:00.8Z"}}}\n\n'))
    await flushMicrotasks()
    expect(thread.session.value?.title).toBe('Tab B Newer')
    expect(thread.sessions.value[0]?.title).toBe('Tab B Newer')

    sseController.close()
    scope.stop()
  })

  it('useWorkspaceAgents loads agents, clears stale state across cluster switches/errors, and respects v-model and reactive preferred', async () => {
    const scope = effectScope()
    const abortedUrls: string[] = []
    let releaseCluster4: (() => void) | null = null
    let releaseSlowCluster1!: () => void
    let delayCluster1 = false
    const preferred = ref('zeta-agent')
    const ctx = ref(makeCtx(async (input, init) => {
      const url = String(input)
      init?.signal?.addEventListener('abort', () => abortedUrls.push(url))
      if (url.includes('/clusters/cluster-1/')) {
        if (delayCluster1) {
          await new Promise<void>((resolve) => {
            releaseSlowCluster1 = resolve
          })
        }
        return jsonResponse({
          apiVersion: 'agents.ai.railgrid.ai/v1alpha1',
          kind: 'AgentList',
          items: [
            {
              metadata: { name: 'zeta-agent' },
              spec: { displayName: 'Zeta Analyst', description: 'Backup analyst' },
              status: { conditions: [{ type: 'Ready', status: 'False' }] },
            },
            {
              metadata: { name: 'alpha-agent' },
              spec: { displayName: 'Alpha Copilot', description: 'Primary workspace assistant' },
              status: { conditions: [{ type: 'Ready', status: 'True' }] },
            },
          ],
        })
      }
      if (url.includes('/clusters/cluster-2/')) {
        return jsonResponse({ message: 'Agents unavailable' }, 403)
      }
      if (url.includes('/clusters/cluster-4/')) {
        return await new Promise<Response>((resolve, reject) => {
          releaseCluster4 = () => resolve(jsonResponse({ apiVersion: 'agents.ai.railgrid.ai/v1alpha1', kind: 'AgentList', items: [] }))
          init?.signal?.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')))
        })
      }
      throw new Error(`unexpected URL ${url}`)
    }, 'cluster-1'))

    const controller = scope.run(() => useWorkspaceAgents(ctx, { preferred }))!
    await flushMicrotasks()

    expect(controller.agents.value.map(a => a.name)).toEqual(['alpha-agent', 'zeta-agent'])
    expect(controller.agents.value[0].ready).toBe(true)
    expect(controller.agents.value[1].ready).toBe(false)
    expect(controller.selectedName.value).toBe('zeta-agent')

    // Direct v-model assignment must mark manuallySelected so subsequent preferred changes do not clobber it.
    controller.selectedName.value = 'alpha-agent'
    await controller.refresh()
    preferred.value = 'zeta-agent'
    await nextTick()
    expect(controller.selectedName.value).toBe('alpha-agent')
    expect(controller.selected.value?.displayName).toBe('Alpha Copilot')

    // Reactive preferred change while initial load is in flight resolves to the updated preferred agent.
    delayCluster1 = true
    const flightPref = ref('zeta-agent')
    const flightScope = effectScope()
    const flightCtx = ref(makeCtx(ctx.value.fetch, 'cluster-1'))
    const inFlight = flightScope.run(() => useWorkspaceAgents(flightCtx, { preferred: flightPref }))!
    flightPref.value = 'alpha-agent'
    await nextTick()
    releaseSlowCluster1()
    await flushMicrotasks()
    expect(inFlight.selectedName.value).toBe('alpha-agent')
    flightScope.stop()
    delayCluster1 = false

    // Switch to a slow cluster then quickly switch away: old request aborts and agents stay isolated.
    ctx.value = { ...ctx.value, cluster: 'cluster-4' }
    await nextTick()
    ctx.value = { ...ctx.value, cluster: 'cluster-2' }
    await nextTick()
    expect(abortedUrls.some(u => u.includes('/clusters/cluster-4/'))).toBe(true)
    expect(controller.agents.value).toEqual([])
    await flushMicrotasks()
    expect(controller.agents.value).toEqual([])
    expect(controller.error.value).toContain('Agents unavailable')
    void releaseCluster4

    // autoSelect: false keeps selectedName empty even when preferred is configured.
    const manualScope = effectScope()
    const manualCtx = ref(makeCtx(ctx.value.fetch, 'cluster-1'))
    const manual = manualScope.run(() => useWorkspaceAgents(manualCtx, { preferred: 'zeta-agent', autoSelect: false }))!
    await flushMicrotasks()
    expect(manual.agents.value.length).toBe(2)
    expect(manual.selectedName.value).toBe('')

    manualScope.stop()
    scope.stop()
  })

  it('tracks chat_message_sent with surface embedded only after sendTurn succeeds', async () => {
    const scope = effectScope()
    const events: Array<{ name: string; props?: Record<string, string> }> = []
    let failTurn = false
    const ctxRef = ref<AddonContext>({
      ...makeCtx(async (input) => {
        const url = String(input)
        if (url.endsWith('/session-list')) {
          return jsonResponse({ result: { items: [] } })
        }
        if (url.endsWith('/create-session')) {
          return jsonResponse({
            result: { id: 's-tel', title: 'Hello', visibility: 'private', eventSeq: 0, itemSeq: 0 },
          })
        }
        if (url.endsWith('/turn')) {
          if (failTurn) return jsonResponse({ error: { message: 'boom', code: 'server_error' } }, 500)
          return jsonResponse({
            result: { id: 't-1', sessionID: 's-tel', status: 'running', itemSeq: 1 },
          })
        }
        if (url.endsWith('/events')) {
          return sseResponse([], true)
        }
        throw new Error(`unexpected URL ${url}`)
      }),
      track: (name, props) => {
        events.push({ name, props })
      },
    })

    const thread = scope.run(() => useAgentThread(ctxRef, { agent: 'workspace-assistant', autoLoadSessions: false }))!
    await thread.send('First message')
    expect(events).toEqual([{ name: 'chat_message_sent', props: { surface: 'embedded' } }])

    failTurn = true
    await thread.send('Failed message')
    expect(events).toEqual([
      { name: 'chat_message_sent', props: { surface: 'embedded' } },
      { name: 'chat_send_failed', props: { surface: 'embedded', reason: 'server' } },
    ])

    // If track throws after sendTurn succeeded, the accepted turn is still returned
    // and chat_send_failed must not fire.
    failTurn = false
    const thrownEvents: string[] = []
    ctxRef.value = {
      ...ctxRef.value,
      track: (name) => {
        thrownEvents.push(name)
        if (name === 'chat_message_sent') throw new Error('telemetry failure')
      },
    }
    const accepted = await thread.send('Accepted despite track error')
    expect(accepted?.id).toBe('t-1')
    expect(thrownEvents).toEqual(['chat_message_sent'])

    scope.stop()
  })

  it('recovers from 409 turn_waiting_input in steer() by starting a turn for interactive questions and responding for run-backed questions', async () => {
    for (const mode of ['interactive', 'run'] as const) {
      const scope = effectScope()
      const calls: Array<{ url: string; input?: Record<string, unknown> }> = []
      const turnRecord = {
        id: 't-wait',
        sessionID: 's-race',
        actor: 'user-1',
        status: 'waiting',
        ...(mode === 'run' ? { trigger: 'run-123' } : {}),
        createdAt: '2026-12-12T00:00:00Z',
      }
      const reqRecord = {
        id: 'q-1',
        sessionID: 's-race',
        turnID: 't-wait',
        kind: 'input',
        prompt: 'Which env?',
        state: 'pending',
        createdAt: '2026-12-12T00:00:01Z',
      }
      const ctxRef = ref<AddonContext>(makeCtx(async (input, init) => {
        const url = String(input)
        const body = init?.body ? JSON.parse(String(init.body)) as { input?: Record<string, unknown> } : null
        calls.push({ url, input: body?.input })
        if (url.endsWith('/session-list')) {
          return jsonResponse({ result: { items: [{ id: 's-race', title: 'Race' }] } })
        }
        if (url.endsWith('/item-list')) {
          const afterHydrate = calls.some(c => c.url.endsWith('/steer'))
          return jsonResponse({
            result: {
              session: { id: 's-race', createdBy: 'user-1', visibility: 'private', eventSeq: 1, itemSeq: 1, createdAt: 'x', updatedAt: 'x' },
              turns: afterHydrate ? [turnRecord] : [{ ...turnRecord, status: 'running' }],
              items: [],
              requests: afterHydrate ? [reqRecord] : [],
              eventSeq: 1,
            },
          })
        }
        if (url.includes('/events')) {
          return sseResponse([], true)
        }
        if (url.endsWith('/steer')) {
          return jsonResponse({ error: { code: 'turn_waiting_input', message: 'waiting for input' } }, 409)
        }
        if (url.endsWith('/turn')) {
          return jsonResponse({
            result: {
              id: 't-2',
              sessionID: 's-race',
              actor: 'user-1',
              status: 'running',
              itemSeq: 2,
              createdAt: '2026-12-12T00:00:02Z',
            },
          })
        }
        if (url.endsWith('/respond')) {
          return jsonResponse({ result: { ...reqRecord, state: 'resolved', response: { answer: 'use prod' } } })
        }
        throw new Error(`unexpected URL ${url}`)
      }))

      const thread = scope.run(() => useAgentThread(ctxRef, { agent: 'bi-analyst', autoSelectLatest: true }))!
      await flushMicrotasks()
      await nextTick()

      await thread.steer('use prod')

      if (mode === 'interactive') {
        const turnCall = calls.find(c => c.url.endsWith('/turn'))
        expect(turnCall?.input?.content).toBe('use prod')
        expect(calls.some(c => c.url.endsWith('/respond'))).toBe(false)
      } else {
        const respondCall = calls.find(c => c.url.endsWith('/respond'))
        expect(respondCall?.input).toMatchObject({ sessionID: 's-race', requestID: 'q-1', answer: 'use prod' })
        expect(calls.some(c => c.url.endsWith('/turn'))).toBe(false)
      }
      expect(thread.error.value).toBe('')
      scope.stop()
    }
  })
})
