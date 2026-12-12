import { describe, expect, it } from 'vitest'
import { effectScope, nextTick, ref } from 'vue'
import type { AddonContext } from '@portal/addons/addonContext'
import { useAgentThread } from '@portal/agentkit/thread'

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
      if (url.endsWith('/sessions')) {
        return jsonResponse({ result: { items: [{ id: 's-1', title: 'Bakehouse' }] } })
      }
      if (url.endsWith('/items')) {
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
      if (url.endsWith('/sessions')) {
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

    scope.stop()
  })

  it('resolves approval and multi-question respond verbs and supports steer, interrupt, and continueTurn', async () => {
    const scope = effectScope()
    const posted: Array<{ verb: string; input: Record<string, unknown> }> = []

    const ctxRef = ref(makeCtx(async (input, init) => {
      const url = String(input)
      const body = init?.body ? JSON.parse(String(init.body)) as { input?: Record<string, unknown> } : {}
      const verb = url.split('?')[0].split('/').pop() || ''
      if (verb !== 'events' && verb !== 'sessions' && verb !== 'items') {
        posted.push({ verb, input: body.input ?? {} })
      }
      if (verb === 'sessions') return jsonResponse({ result: { items: [{ id: 's-9' }] } })
      if (verb === 'items') {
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
      if (verb === 'continue') {
        return jsonResponse({
          result: { turn: { id: 't-10', sessionID: 's-9', actor: 'u', status: 'running', createdAt: '2026-12-12T00:01:00Z' } },
        })
      }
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

    await thread.continueTurn('Resume')
    expect(posted.find(p => p.verb === 'continue')?.input.turnID).toBe('t-9')

    scope.stop()
  })

  it('stops on fatal 404 error and isolates state when cluster or agent switches', async () => {
    const scope = effectScope()
    const agentRef = ref('missing-agent')
    const ctxRef = ref(makeCtx(async (input) => {
      const url = String(input)
      if (url.endsWith('/sessions')) return jsonResponse({ result: { items: [{ id: 's-404' }] } })
      if (url.endsWith('/items')) return jsonResponse({ error: { code: 'not_found', message: 'Session not found' } }, 404)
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
})
