import { describe, expect, it } from 'vitest'
import {
  ProjectAPIInitializingError,
  ProjectAPIRequestError,
  parseFailure,
  parseSSEFrame,
  readSSE,
  unwrapEnvelope,
  verb,
  verbPath,
} from './client'
import type { RailgridContext } from '../types'

const env = (body: Record<string, unknown>) => JSON.stringify({ requestID: 'r', addon: 'apps', resourceRef: { apiVersion: 'apps.ai.railgrid.ai/v1alpha1', kind: 'Project', resource: 'projects', name: 'p' }, ...body })

describe('unwrapEnvelope', () => {
  it('answers an App Studio verb envelope (verb) with its result', () => {
    expect(unwrapEnvelope(200, env({ verb: 'view', result: { name: 'p' } }))).toEqual({ name: 'p' })
  })

  it('answers a shared assistant envelope (action) with its result', () => {
    expect(unwrapEnvelope(200, env({ action: 'sessions', result: { items: [] } }))).toEqual({ items: [] })
  })

  it('throws the envelope error with its status and code', () => {
    const run = () => unwrapEnvelope(409, env({ verb: 'files-upload', error: { code: 'Conflict', message: 'file already exists', retryable: true } }))
    expect(run).toThrow(ProjectAPIRequestError)
    try { run() } catch (e) {
      const err = e as ProjectAPIRequestError
      expect(err.status).toBe(409)
      expect(err.reason).toBe('Conflict')
      expect(err.message).toBe('file already exists')
      expect(err.retryable).toBe(true)
    }
  })

  it('throws an error carried in a 200 envelope', () => {
    expect(() => unwrapEnvelope(200, env({ action: 'turn', error: { code: 'BadRequest', message: 'no' } }))).toThrow('no')
  })

  it('passes plain JSON and empty bodies through', () => {
    expect(unwrapEnvelope(200, '{"items":[1]}')).toEqual({ items: [1] })
    expect(unwrapEnvelope(200, '')).toBeUndefined()
  })
})

describe('parseFailure', () => {
  it('reads a kcp Status', () => {
    const err = parseFailure(403, JSON.stringify({ kind: 'Status', message: 'forbidden: nope', reason: 'Forbidden' })) as ProjectAPIRequestError
    expect(err.status).toBe(403)
    expect(err.reason).toBe('Forbidden')
    expect(err.message).toBe('forbidden: nope')
  })

  it('recognises an add-on not serving yet', () => {
    expect(parseFailure(404, JSON.stringify({ message: 'the server could not find the requested resource' }))).toBeInstanceOf(ProjectAPIInitializingError)
  })

  it('keeps plain text', () => {
    expect(parseFailure(502, 'bad gateway').message).toBe('bad gateway')
  })
})

describe('verb', () => {
  const ctx = (fetch: RailgridContext['fetch']) => ({ cluster: 'c1', fetch, addon: 'apps', basePath: '/x/addons/apps', subPath: '' }) as unknown as RailgridContext

  it('posts {"input": …} to the verb path and unwraps the answer', async () => {
    let seen: { url: string; init?: RequestInit } | null = null
    const fetch = (async (url: RequestInfo | URL, init?: RequestInit) => {
      seen = { url: String(url), init }
      return new Response(env({ verb: 'set-template', result: { template: 't' } }), { status: 200 })
    }) as RailgridContext['fetch']
    const result = await verb<{ template: string }>(ctx(fetch), 'projects', 'my app', 'set-template', { method: 'POST', input: { template: 't' } })
    expect(result).toEqual({ template: 't' })
    expect(seen!.url).toBe('/clusters/c1/apis/apps.ai.railgrid.ai/v1alpha1/projects/my%20app/set-template')
    expect(JSON.parse(String(seen!.init?.body))).toEqual({ input: { template: 't' } })
    expect((seen!.init?.headers as Record<string, string>)['Content-Type']).toBe('application/json')
  })

  it('sends a GET with no body and the query', async () => {
    let seen: { url: string; init?: RequestInit } | null = null
    const fetch = (async (url: RequestInfo | URL, init?: RequestInit) => {
      seen = { url: String(url), init }
      return new Response(env({ verb: 'skill-detail', result: {} }), { status: 200 })
    }) as RailgridContext['fetch']
    await verb(ctx(fetch), 'projects', 'p', 'skill-detail', { query: { id: 'project:a b' } })
    expect(seen!.init?.method).toBe('GET')
    expect(seen!.init?.body).toBeUndefined()
    expect(seen!.url).toContain('skill-detail?id=project%3Aa+b')
  })

  it('addresses a tail inside the object', () => {
    const path = verbPath({ cluster: 'c1' } as RailgridContext, 'projects', 'p', 'skill', { tail: 'my-skill' })
    expect(path).toBe('/clusters/c1/apis/apps.ai.railgrid.ai/v1alpha1/projects/p/skill/my-skill')
  })
})

describe('server-sent events', () => {
  it('parses a frame and ignores a keepalive', () => {
    expect(parseSSEFrame('event: status\ndata: {"message":"a"}')).toEqual({ event: 'status', data: '{"message":"a"}', id: undefined })
    expect(parseSSEFrame(': keepalive')).toBeNull()
  })

  it('reads frames split across chunks', async () => {
    const chunks = ['event: status\nda', 'ta: {"message":"one"}\n\nevent: created\ndata: {"name":"p"}\n', '\n']
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        for (const chunk of chunks) controller.enqueue(new TextEncoder().encode(chunk))
        controller.close()
      },
    })
    const frames = []
    for await (const frame of readSSE(body)) frames.push(frame)
    expect(frames.map((frame) => frame.event)).toEqual(['status', 'created'])
    expect(frames[1].data).toBe('{"name":"p"}')
  })
})
