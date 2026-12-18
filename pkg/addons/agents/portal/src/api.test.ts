import { describe, expect, it } from 'vitest'
import {
  APP_BUILDER_ROLE,
  ApiClient,
  ApiError,
  agentAppBuilderGrantName,
  agentServiceAccountName,
  aiPageHref,
} from './api'
import { parseSSEFrame, readSSE } from './chat/sse'
import type { Agent, RailgridContext } from './types'

interface Call { url: string; method: string; body: unknown; headers: Headers }

function client(respond: (call: Call) => Response | Promise<Response>) {
  const calls: Call[] = []
  const fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const call: Call = {
      url: String(input),
      method: init?.method ?? 'GET',
      body: typeof init?.body === 'string' ? JSON.parse(init.body) : init?.body,
      headers: new Headers(init?.headers),
    }
    calls.push(call)
    return respond(call)
  }
  const ctx = {
    addon: 'agents', cluster: 'c1', user: { id: 'u', email: 'u@example.com' }, orgUUID: 'o', workspaceUUID: 'w',
    theme: 'dark', basePath: '/org/ws/addons/agents', subPath: '', fetch,
    navigate: () => {}, openTerminal: () => {}, downloadKubeconfig: async () => {},
  } as unknown as RailgridContext
  return { api: new ApiClient(ctx), calls }
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

describe('chat verbs', () => {
  it('posts {"input": …} to the verb on the agent and unwraps the envelope', async () => {
    const { api, calls } = client(() => json({ action: 'turn', result: { turn: { id: 't1', status: 'queued' } } }))
    const turn = await api.turn('helper', { sessionID: 's1', content: 'hi', clientRequestID: 'r1' })
    expect(turn).toEqual({ id: 't1', status: 'queued' })
    expect(calls[0].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/turn')
    expect(calls[0].method).toBe('POST')
    expect(calls[0].body).toEqual({ input: { sessionID: 's1', content: 'hi', clientRequestID: 'r1' } })
  })

  it('throws the envelope error with its code', async () => {
    const { api } = client(() => json({ error: { code: 'turn_active', message: 'the session already has an active turn' } }, 409))
    const err = await api.turn('helper', { sessionID: 's1', content: 'hi' }).catch(e => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status: 409, code: 'turn_active', message: 'the session already has an active turn' })
  })

  it('throws kcp\'s Status when the add-on never saw the call', async () => {
    const { api } = client(() => json({ kind: 'Status', message: 'agents.agents.ai.railgrid.ai "helper" is forbidden', reason: 'Forbidden' }, 403))
    const err = await api.sessions('helper').catch(e => e)
    expect(err).toMatchObject({ status: 403, message: 'agents.agents.ai.railgrid.ai "helper" is forbidden' })
  })

  it('answers a request with respond', async () => {
    const { api, calls } = client(() => json({ result: { request: { id: 'q1', state: 'resolved' } } }))
    await api.respond('helper', { sessionID: 's1', requestID: 'q1', approved: true })
    expect(calls[0].url).toMatch(/\/agents\/helper\/respond$/)
    expect(calls[0].body).toEqual({ input: { sessionID: 's1', requestID: 'q1', approved: true } })
  })
})

describe('events', () => {
  it('reads the stream through fetch from afterSequence', async () => {
    const body = [
      ': keepalive', '',
      'id: 7', 'event: item.delta', 'data: {"sessionID":"s1","seq":7,"itemID":"m","type":"item.delta","data":{"delta":"Hi"}}', '',
      'id: 8', 'event: turn.completed', 'data: {"sessionID":"s1","seq":8,"type":"turn.completed","data":{}}', '', '',
    ].join('\n')
    let opened = false
    const { api, calls } = client(() => new Response(body, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }))
    const out = []
    for await (const e of api.events('helper', 's1', 6, new AbortController().signal, () => { opened = true })) out.push(e)
    expect(opened).toBe(true)
    expect(out.map(e => [e.seq, e.type])).toEqual([[7, 'item.delta'], [8, 'turn.completed']])
    expect(calls[0].method).toBe('GET')
    expect(calls[0].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/events?sessionID=s1&afterSequence=6')
    expect(calls[0].headers.get('Accept')).toBe('text/event-stream')
  })

  it('starts from the beginning without afterSequence', async () => {
    const { api, calls } = client(() => new Response('', { status: 200 }))
    for await (const _ of api.events('helper', 's1', 0, new AbortController().signal)) { /* none */ }
    expect(calls[0].url).toMatch(/events\?sessionID=s1$/)
  })

  it('cuts frames across chunk boundaries', async () => {
    const enc = new TextEncoder()
    const chunks = ['id: 1\nda', 'ta: {"a":', '1}\n\nid: 2\r\ndata: x\r\n\r\n']
    const stream = new ReadableStream<Uint8Array>({ start(c) { for (const ch of chunks) c.enqueue(enc.encode(ch)); c.close() } })
    const frames = []
    for await (const f of readSSE(stream)) frames.push(f)
    expect(frames).toEqual([{ id: '1', event: undefined, data: '{"a":1}' }, { id: '2', event: undefined, data: 'x' }])
    expect(parseSSEFrame(': only a comment')).toBeNull()
  })
})

describe('own verbs', () => {
  it('runs an agent with the v1 body and reads the plain answer', async () => {
    const { api, calls } = client(() => json({ runId: 'r-1', phase: 'Pending', reused: false }, 202))
    expect(await api.runAgent('helper', { task: 'go' })).toEqual({ runId: 'r-1', phase: 'Pending', reused: false })
    expect(calls[0]).toMatchObject({ method: 'POST', body: { task: 'go' }, url: '/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/run' })
  })

  it('reads the inbox with a state and a run trace with a cursor', async () => {
    const { api, calls } = client(call => call.url.includes('inbox') ? json({ items: [{ id: 'q1' }] }) : json({ runId: 'r', items: [], events: [], next: 0 }))
    expect(await api.inbox('helper', 'all')).toEqual([{ id: 'q1' }])
    await api.runTrace('r', { after: 5, limit: 100 })
    expect(calls[0].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/inbox?state=all')
    expect(calls[1].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/runs/r/trace?after=5&limit=100')
    expect(calls[1].method).toBe('GET')
  })

  it('reads one delivery under the deliveries verb', async () => {
    const { api, calls } = client(() => json({ id: 'd1' }))
    await api.webhookDelivery('gh', 'd1')
    expect(calls[0].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/webhooks/gh/deliveries/d1')
  })

  it('reports a Status message on failure', async () => {
    const { api } = client(() => json({ kind: 'Status', message: 'the schedule is suspended', code: 409 }, 409))
    await expect(api.runSchedule('s')).rejects.toMatchObject({ status: 409, message: 'the schedule is suspended' })
  })
})

describe('runs', () => {
  it('lists an agent\'s runs by label, newest first', async () => {
    const run = (name: string, agent: string, started: string) => ({ metadata: { name }, spec: { agentRef: agent, trigger: 'api' }, status: { startedAt: started } })
    const { api, calls } = client(() => json({ items: [run('a', 'helper', '2026-01-01'), run('b', 'helper', '2026-02-01'), run('c', 'other', '2026-03-01')], metadata: {} }))
    const runs = await api.listRuns({ agent: 'helper' })
    expect(runs.map(r => r.metadata.name)).toEqual(['b', 'a'])
    expect(decodeURIComponent(calls[0].url)).toContain('labelSelector=agents.ai.railgrid.ai/agent=helper')
  })
})

describe('identity', () => {
  const agent = {
    metadata: { name: 'helper', uid: 'u1' }, spec: { displayName: 'Helper', runtime: { type: 'Model', model: { modelRef: { name: 'gpt' } } }, tools: { interactive: { connections: [{ name: 'github' }] } } },
    status: { serviceAccount: { namespace: 'default', name: 'agent-helper-abc' } },
  } as Agent
  const sa = { kind: 'ServiceAccount', namespace: 'default', name: 'agent-helper-abc' }

  it('adds the agent to each object\'s shared use grant, the ai add-on\'s objects', async () => {
    const existing = { metadata: { name: 'ai-use-toolconnection-github', resourceVersion: '7' }, roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'ai-use-toolconnection-github' }, subjects: [{ kind: 'ServiceAccount', namespace: 'default', name: 'project-x' }] }
    const { api, calls } = client(call => {
      if (call.method === 'GET' && call.url.endsWith('/clusterroles/ai-use-model-gpt')) return json({ kind: 'Status', reason: 'NotFound' }, 404)
      if (call.method === 'GET' && call.url.endsWith('/clusterrolebindings/ai-use-model-gpt')) return json({ kind: 'Status', reason: 'NotFound' }, 404)
      if (call.method === 'GET' && call.url.endsWith('/clusterrolebindings/ai-use-toolconnection-github')) return json(existing)
      if (call.method === 'GET') return json({ metadata: { name: 'x' } })
      return json(call.body)
    })
    const written = await api.grantAccess(agent, { models: ['gpt'], toolConnections: ['github'] })
    expect(written).toEqual(['ai-use-model-gpt', 'ai-use-toolconnection-github'])
    const writes = calls.filter(c => c.method !== 'GET')
    expect(writes.map(c => [c.method, c.url.split('?')[0]])).toEqual([
      ['POST', '/clusters/c1/apis/rbac.authorization.k8s.io/v1/clusterroles'],
      ['POST', '/clusters/c1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings'],
      ['PUT', '/clusters/c1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/ai-use-toolconnection-github'],
    ])
    const role = writes[0].body as { metadata: { name: string; labels: Record<string, string>; ownerReferences?: unknown }; rules: unknown[] }
    expect(role.metadata).toEqual({ name: 'ai-use-model-gpt', labels: { 'ai.railgrid.ai/use-grant': 'true' } })
    expect(role.rules).toEqual([{ apiGroups: ['ai.railgrid.ai'], resources: ['models'], resourceNames: ['gpt'], verbs: ['use'] }])
    expect((writes[1].body as { subjects: unknown[] }).subjects).toEqual([sa])
    expect((writes[2].body as { subjects: unknown[] }).subjects).toEqual([existing.subjects[0], sa])
  })

  it('counts only the add-on\'s own workspace role bindings', async () => {
    const owned = { metadata: { name: 'sa-railgrid-workspace-access', labels: { 'railgrid.ai/owner': 'agents' } }, roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'railgrid:workspace-access' }, subjects: [sa] }
    const byHand = { metadata: { name: 'helper-workspace-tools' }, roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'railgrid:workspace-tools' }, subjects: [sa] }
    const { api } = client(call => {
      if (call.url.includes('/clusterroles?') || call.url.endsWith('/clusterroles')) return json({ items: [], metadata: {} })
      if (call.url.includes('/clusterrolebindings?') || call.url.endsWith('/clusterrolebindings')) return json({ items: [owned, byHand], metadata: {} })
      return json({})
    })
    const access = await api.agentAccess(agent)
    expect(access.workspaceAccess).toBe(true)
    expect(access.workspaceTools).toBe(false)
  })

  it('reads what the agent holds and revokes it from the shared binding', async () => {
    const roles = { items: [{ metadata: { name: 'ai-use-model-gpt' }, rules: [{ apiGroups: ['ai.railgrid.ai'], resources: ['models'], resourceNames: ['gpt'], verbs: ['use'] }] }], metadata: {} }
    const binding = { metadata: { name: 'ai-use-model-gpt', resourceVersion: '3' }, roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: 'ai-use-model-gpt' }, subjects: [sa] }
    const bindings = { items: [binding], metadata: {} }
    const { api, calls } = client(call => {
      if (call.method === 'DELETE') return json({})
      if (call.url.includes('/clusterroles?') || call.url.endsWith('/clusterroles')) return json(roles)
      if (call.url.includes('/clusterrolebindings?') || call.url.endsWith('/clusterrolebindings')) return json(bindings)
      return json(binding)
    })
    const access = await api.agentAccess(agent)
    expect(access.uses.map(use => [use.name, use.grants.map(g => g.binding)])).toEqual([['gpt', ['ai-use-model-gpt']], ['github', []]])
    expect(access.workspaceAccess).toBe(false)
    await api.revokeUse('models', 'gpt', 'ai-use-model-gpt', sa)
    // The last subject leaves: the shared binding and role go, as the ai page does it.
    expect(calls.filter(c => c.method === 'DELETE').map(c => c.url.split('?')[0])).toEqual([
      '/clusters/c1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/ai-use-model-gpt',
      '/clusters/c1/apis/rbac.authorization.k8s.io/v1/clusterroles/ai-use-model-gpt',
    ])
  })

  it('refuses before the agent has an identity', async () => {
    const { api, calls } = client(() => json({}))
    const bare = { metadata: { name: 'helper' }, spec: { displayName: 'H', runtime: { type: 'Model' } } } as Agent
    await expect(api.grantAccess(bare, { models: ['gpt'], toolConnections: [] })).rejects.toThrow(/IdentityReady/)
    expect(calls).toEqual([])
  })
})

describe('links', () => {
  it('points at the ai add-on\'s page next to this one', () => {
    const ctx = { basePath: '/org/ws/addons/agents' } as RailgridContext
    expect(aiPageHref(ctx, 'models')).toBe('/org/ws/addons/ai/models')
  })
})

describe('attachments', () => {
  const receipt = { id: 'att-1', filename: 'a.png', contentType: 'image/png', sizeBytes: 3, sha256: 'x', createdAt: '2026-12-05T00:00:00Z' }

  it('uploads one file as multipart, with no JSON content type, and reads the receipt', async () => {
    const { api, calls } = client(() => json(receipt, 201))
    const file = new File([new Uint8Array([1, 2, 3])], 'a.png', { type: 'image/png' })
    expect(await api.uploadAttachment('helper', 's1', file, undefined, 'attachment:1:abc')).toEqual(receipt)
    expect(calls[0].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/attachments')
    expect(calls[0].method).toBe('POST')
    expect(calls[0].headers.get('Content-Type')).toBeNull()
    const form = calls[0].body as FormData
    expect(form).toBeInstanceOf(FormData)
    expect(form.get('sessionID')).toBe('s1')
    expect(form.get('draft')).toBe('true')
    expect(form.get('clientAttachmentID')).toBe('attachment:1:abc')
    expect((form.get('file') as File).name).toBe('a.png')
  })

  it('lists the session\'s uploads with what the agent may receive, and says why not', async () => {
    const { api, calls } = client(() => json({ items: [receipt], inputCapabilities: { attachments: false, skills: false, resources: true, reason: 'A harness agent cannot receive files.' } }))
    const list = await api.listAttachments('helper', 's 1')
    expect(calls[0].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/attachments?sessionID=s+1')
    expect(list.items).toEqual([receipt])
    expect(list.inputCapabilities?.reason).toMatch(/harness/)
  })

  it('reads the bytes and deletes a draft by id under the session', async () => {
    const { api, calls } = client(call => call.method === 'DELETE' ? new Response(null, { status: 204 }) : new Response(new Uint8Array([7, 8]), { status: 200, headers: { 'Content-Type': 'image/png' } }))
    const blob = await api.attachmentBytes('helper', 's1', 'att-1')
    expect(new Uint8Array(await blob.arrayBuffer())).toEqual(new Uint8Array([7, 8]))
    await api.deleteAttachment('helper', 's1', 'att-1')
    expect(calls.map(c => [c.method, c.url])).toEqual([
      ['GET', '/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/attachments/att-1?sessionID=s1'],
      ['DELETE', '/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/attachments/att-1?sessionID=s1'],
    ])
  })

  it('surfaces 501 when the add-on has no attachment storage', async () => {
    const { api } = client(() => json({ kind: 'Status', message: 'attachment storage is not configured', reason: 'NotImplemented' }, 501))
    expect(await api.listAttachments('helper', 's1').catch(e => e)).toMatchObject({ status: 501 })
  })

  it('sends the files a message carries with the turn', async () => {
    const { api, calls } = client(() => json({ result: { turn: { id: 't1' } } }))
    await api.turn('helper', { sessionID: 's1', content: 'see', attachments: ['att-1'] })
    expect(calls[0].body).toEqual({ input: { sessionID: 's1', content: 'see', attachments: ['att-1'] } })
  })

  it('sends pinned skills in turn data.skills when present', async () => {
    const { api, calls } = client(() => json({ result: { turn: { id: 't2' } } }))
    await api.turn('helper', { sessionID: 's1', content: 'deploy it', skills: ['workspace:deploy', 'system:build-app'] })
    expect(calls[0].body).toEqual({
      input: {
        sessionID: 's1',
        content: 'deploy it',
        data: { skills: ['workspace:deploy', 'system:build-app'] },
      },
    })
  })
})

describe('skills, templates and runs', () => {
  it('reads the skill catalog and one skill', async () => {
    const { api, calls } = client(call => call.url.includes('skill-catalog')
      ? json({ skills: [{ id: 'workspace:triage', name: 'triage', packagePath: 'triage' }], catalogDigest: 'd' })
      : json({ id: 'workspace:triage', instructions: 'do it' }))
    const catalog = await api.skillCatalog('helper')
    expect(catalog.skills[0].packagePath).toBe('triage')
    expect(catalog.warnings).toEqual([])
    await api.skillDetail('helper', 'workspace:triage')
    expect(calls[1].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agents/helper/skill-detail?skillID=workspace%3Atriage')
  })

  it('lists the workspace\'s agent templates as a resource', async () => {
    const { api, calls } = client(() => json({ templates: [{ metadata: { name: 'researcher' } }], note: 'n' }))
    const out = await api.agentTemplates()
    expect(calls[0].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/agent-templates')
    expect(out.templates[0].metadata.name).toBe('researcher')
  })

  it('waits on a run instead of polling it', async () => {
    const { api, calls } = client(() => json({ metadata: { name: 'r1' }, spec: {}, status: { phase: 'Succeeded' } }))
    const run = await api.waitRun('r1', 60)
    expect(calls[0].url).toBe('/clusters/c1/apis/agents.ai.railgrid.ai/v1alpha1/runs/r1/wait?timeoutSeconds=60')
    expect(run.status?.phase).toBe('Succeeded')
  })
})

describe('workspace role grants', () => {
  it('computes deterministic agent ServiceAccount and role binding names preserving suffixes', async () => {
    expect(await agentServiceAccountName('workspace-assistant', '12345678-1234-1234-1234-1234567890ab')).toBe(
      'agent-workspace-assistant-f4a29bc681',
    )

    const longName = `${'a'.repeat(250)}-.`
    const appBinding = agentAppBuilderGrantName(longName)
    expect(appBinding.length).toBeLessThanOrEqual(253)
    expect(appBinding.endsWith('-app-builder')).toBe(true)

    // Pure-JS SHA-256 fallback matches WebCrypto output when crypto.subtle is unavailable.
    const originalCrypto = globalThis.crypto
    Object.defineProperty(globalThis, 'crypto', { value: {}, configurable: true })
    try {
      expect(await agentServiceAccountName('workspace-assistant', '12345678-1234-1234-1234-1234567890ab')).toBe(
        'agent-workspace-assistant-f4a29bc681',
      )
    } finally {
      Object.defineProperty(globalThis, 'crypto', { value: originalCrypto, configurable: true })
    }
  })

  it('discovers bindings via UID fallback and revokes across multiple bindings', async () => {
    const uid = '12345678-1234-1234-1234-1234567890ab'
    const sa = { kind: 'ServiceAccount', namespace: 'default', name: 'agent-helper-f4a29bc681' }
    const { api, calls } = client(call => {
      const urlPath = call.url.split('?')[0]
      if (call.method === 'GET' && urlPath.endsWith('/clusterroles')) return json({ items: [] })
      if (call.method === 'GET' && urlPath.endsWith('/clusterrolebindings')) {
        return json({
          items: [
            {
              metadata: { name: 'team-app-builders', resourceVersion: '1' },
              roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: APP_BUILDER_ROLE },
              subjects: [sa, { kind: 'ServiceAccount', namespace: 'default', name: 'other-sa' }],
            },
            {
              metadata: { name: 'agent-helper-app-builder', resourceVersion: '2' },
              roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: APP_BUILDER_ROLE },
              subjects: [sa],
            },
          ],
        })
      }
      if (call.method === 'GET' && call.url.endsWith('/clusterrolebindings/agent-helper-app-builder')) {
        return json({
          apiVersion: 'rbac.authorization.k8s.io/v1',
          kind: 'ClusterRoleBinding',
          metadata: { name: 'agent-helper-app-builder', resourceVersion: '2' },
          roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: APP_BUILDER_ROLE },
          subjects: [sa],
        })
      }
      if (call.method === 'GET' && call.url.endsWith('/clusterrolebindings/team-app-builders')) {
        return json({
          apiVersion: 'rbac.authorization.k8s.io/v1',
          kind: 'ClusterRoleBinding',
          metadata: { name: 'team-app-builders', resourceVersion: '1' },
          roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: APP_BUILDER_ROLE },
          subjects: [sa, { kind: 'ServiceAccount', namespace: 'default', name: 'other-sa' }],
        })
      }
      return json({})
    })

    const pendingAgent = {
      metadata: { name: 'helper', uid },
      spec: { displayName: 'Helper', runtime: { type: 'Model' as const } },
    } as Agent

    const access = await api.agentAccess(pendingAgent)
    expect(access.appBuilder).toBe(true)
    expect(access.appBuilderBindings).toEqual(['agent-helper-app-builder', 'team-app-builders'])

    await api.revokeWorkspaceRole(pendingAgent, APP_BUILDER_ROLE, access.appBuilderBindings)
    const writes = calls.filter(c => c.method !== 'GET')
    expect(writes.map(c => [c.method, c.url.split('?')[0]])).toEqual([
      ['DELETE', '/clusters/c1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/agent-helper-app-builder'],
      ['PUT', '/clusters/c1/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/team-app-builders'],
    ])
    expect((writes[1].body as { subjects: unknown[] }).subjects).toEqual([
      { kind: 'ServiceAccount', namespace: 'default', name: 'other-sa' },
    ])
  })

  it('grants and revokes railgrid:app-builder ClusterRoleBindings', async () => {
    const { api, calls } = client(call => {
      if (call.method === 'GET' && call.url.endsWith('/clusterrolebindings/agent-helper-app-builder')) {
        return json({
          apiVersion: 'rbac.authorization.k8s.io/v1',
          kind: 'ClusterRoleBinding',
          metadata: { name: 'agent-helper-app-builder', resourceVersion: '9' },
          roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: APP_BUILDER_ROLE },
          subjects: [{ kind: 'ServiceAccount', namespace: 'default', name: 'agent-helper-f4a29bc681' }],
        })
      }
      if (call.method === 'GET' && call.url.endsWith('/clusterrolebindings/shared-builders')) {
        return json({
          apiVersion: 'rbac.authorization.k8s.io/v1',
          kind: 'ClusterRoleBinding',
          metadata: { name: 'shared-builders', resourceVersion: '10' },
          roleRef: { apiGroup: 'rbac.authorization.k8s.io', kind: 'ClusterRole', name: APP_BUILDER_ROLE },
          subjects: [
            { kind: 'ServiceAccount', namespace: 'default', name: 'agent-helper-f4a29bc681' },
            { kind: 'ServiceAccount', namespace: 'default', name: 'other-sa' },
          ],
        })
      }
      return json({})
    })

    const agent = {
      metadata: { name: 'helper', uid: '12345678-1234-1234-1234-1234567890ab' },
      spec: { displayName: 'Helper', runtime: { type: 'Model' as const } },
    } as Agent

    await api.grantWorkspaceRole(agent, APP_BUILDER_ROLE)
    expect(calls[0].method).toBe('PATCH')
    expect(calls[0].url).toContain('/clusterrolebindings/agent-helper-app-builder?fieldManager=railgrid-agents-portal&force=true')
    expect(calls[0].body).toMatchObject({
      roleRef: { name: APP_BUILDER_ROLE },
      subjects: [{ kind: 'ServiceAccount', namespace: 'default', name: 'agent-helper-f4a29bc681' }],
    })

    // Deleting the agent-owned binding removes it when no other subjects remain.
    await api.revokeWorkspaceRole(agent, APP_BUILDER_ROLE)
    expect(calls[2].method).toBe('DELETE')
    expect(calls[2].url).toContain('/clusterrolebindings/agent-helper-app-builder')

    // Revoking a shared binding updates subjects to preserve other subjects.
    await api.revokeWorkspaceRole(agent, APP_BUILDER_ROLE, 'shared-builders')
    expect(calls[4].method).toBe('PUT')
    expect(calls[4].url).toContain('/clusterrolebindings/shared-builders')
    expect((calls[4].body as { subjects: unknown[] }).subjects).toEqual([
      { kind: 'ServiceAccount', namespace: 'default', name: 'other-sa' },
    ])
  })

  it('caches skillCatalog per agent for 30s and invalidates on agent mutation', async () => {
    const { api, calls } = client(call => {
      if (call.url.endsWith('/skill-catalog')) {
        return json({ skills: [{ id: 's-1', name: 'build', description: '', scope: 'workspace', packagePath: 'build', packageName: 'build', enabled: true, editable: true, version: '1', digest: 'd', contentDigest: 'cd' }] })
      }
      return json({ metadata: { name: 'helper', resourceVersion: '2' }, spec: { displayName: 'Helper', runtime: { type: 'Model' } } })
    })

    const first = await api.skillCatalog('helper')
    const second = await api.skillCatalog('helper')
    expect(first).toEqual(second)
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(1)

    await api.patchAgent('helper', { spec: { displayName: 'Helper 2' } })
    await api.skillCatalog('helper')
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(2)
  })

  it('does not write stale in-flight skillCatalog result after an agent mutation', async () => {
    let releaseFirst!: (response: Response) => void
    let catalogCall = 0
    const { api, calls } = client(call => {
      if (call.url.endsWith('/skill-catalog')) {
        catalogCall++
        if (catalogCall === 1) {
          return new Promise<Response>(resolve => { releaseFirst = resolve })
        }
        return json({ skills: [{ id: 's-new', name: 'fresh', description: '', scope: 'workspace', packagePath: 'fresh', packageName: 'fresh', enabled: true, editable: true, version: '2', digest: 'd2', contentDigest: 'cd2' }] })
      }
      return json({ metadata: { name: 'helper', resourceVersion: '2' }, spec: { displayName: 'Helper', runtime: { type: 'Model' } } })
    })

    const firstPromise = api.skillCatalog('helper')
    await api.patchAgent('helper', { spec: { displayName: 'Helper 2' } })

    releaseFirst(json({ skills: [{ id: 's-old', name: 'stale', description: '', scope: 'workspace', packagePath: 'stale', packageName: 'stale', enabled: true, editable: true, version: '1', digest: 'd1', contentDigest: 'cd1' }] }))
    const first = await firstPromise
    expect(first.skills.map(s => s.id)).toEqual(['s-old'])

    const next = await api.skillCatalog('helper')
    expect(next.skills.map(s => s.id)).toEqual(['s-new'])
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(2)
  })

  it('does not cache skillCatalog responses that contain warnings', async () => {
    let catalogCall = 0
    const { api, calls } = client(call => {
      if (call.url.endsWith('/skill-catalog')) {
        catalogCall++
        if (catalogCall === 1) {
          return json({
            skills: [{ id: 's-1', name: 'build', description: '', scope: 'workspace', packagePath: 'build', packageName: 'build', enabled: true, editable: true, version: '1', digest: 'd', contentDigest: 'cd' }],
            warnings: ['addon_skill_unavailable'],
          })
        }
        return json({
          skills: [{ id: 's-2', name: 'deploy', description: '', scope: 'workspace', packagePath: 'deploy', packageName: 'deploy', enabled: true, editable: true, version: '1', digest: 'd2', contentDigest: 'cd2' }],
          warnings: [],
        })
      }
      return json({})
    })

    const partial = await api.skillCatalog('helper')
    expect(partial.warnings).toEqual(['addon_skill_unavailable'])

    const retry = await api.skillCatalog('helper')
    expect(retry.skills.map(s => s.id)).toEqual(['s-2'])
    expect(retry.warnings).toEqual([])
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(2)

    await api.skillCatalog('helper')
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(2)
  })

  it('bypasses warm skillCatalog cache when fresh is true', async () => {
    let catalogCall = 0
    const { api, calls } = client(call => {
      if (call.url.endsWith('/skill-catalog')) {
        catalogCall++
        return json({
          skills: [{ id: `s-${catalogCall}`, name: `skill-${catalogCall}`, description: '', scope: 'workspace', packagePath: `skill-${catalogCall}`, packageName: `skill-${catalogCall}`, enabled: true, editable: true, version: String(catalogCall), digest: `d${catalogCall}`, contentDigest: `cd${catalogCall}` }],
        })
      }
      return json({})
    })

    const first = await api.skillCatalog('helper')
    expect(first.skills.map(s => s.id)).toEqual(['s-1'])

    const cached = await api.skillCatalog('helper')
    expect(cached.skills.map(s => s.id)).toEqual(['s-1'])
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(1)

    const refreshed = await api.skillCatalog('helper', { fresh: true })
    expect(refreshed.skills.map(s => s.id)).toEqual(['s-2'])
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(2)

    const afterRefresh = await api.skillCatalog('helper')
    expect(afterRefresh.skills.map(s => s.id)).toEqual(['s-2'])
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(2)
  })

  it('invalidates all agents and drops stale in-flight results on workspace-wide invalidateSkillCatalog()', async () => {
    let releaseInflight!: (response: Response) => void
    const counts: Record<string, number> = {}
    const { api, calls } = client(call => {
      if (call.url.includes('/agents/') && call.url.endsWith('/skill-catalog')) {
        const agent = call.url.includes('/agents/alpha/') ? 'alpha' : 'beta'
        counts[agent] = (counts[agent] ?? 0) + 1
        if (agent === 'beta' && counts[agent] === 1) {
          return new Promise<Response>(resolve => { releaseInflight = resolve })
        }
        return json({
          skills: [{ id: `${agent}-${counts[agent]}`, name: agent, description: '', scope: 'workspace', packagePath: agent, packageName: agent, enabled: true, editable: true, version: String(counts[agent]), digest: 'd', contentDigest: 'cd' }],
        })
      }
      return json({})
    })

    const alpha1 = await api.skillCatalog('alpha')
    expect(alpha1.skills.map(s => s.id)).toEqual(['alpha-1'])

    const betaInflight = api.skillCatalog('beta')
    api.invalidateSkillCatalog()

    releaseInflight(json({
      skills: [{ id: 'beta-stale', name: 'beta', description: '', scope: 'workspace', packagePath: 'beta', packageName: 'beta', enabled: true, editable: true, version: '0', digest: 'd', contentDigest: 'cd' }],
    }))
    const beta1 = await betaInflight
    expect(beta1.skills.map(s => s.id)).toEqual(['beta-stale'])

    const alpha2 = await api.skillCatalog('alpha')
    const beta2 = await api.skillCatalog('beta')
    expect(alpha2.skills.map(s => s.id)).toEqual(['alpha-2'])
    expect(beta2.skills.map(s => s.id)).toEqual(['beta-2'])
    expect(calls.filter(c => c.url.endsWith('/skill-catalog'))).toHaveLength(4)
  })
})
