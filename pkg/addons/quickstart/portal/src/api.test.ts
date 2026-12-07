import { describe, expect, it } from 'vitest'
import { greetingsAPI, verbResult } from './api'

// fakeFetch records what the pages would send through ctx.fetch.
function fakeFetch(answer: (url: string, init?: RequestInit) => Response) {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    calls.push({ url, init })
    return answer(url, init)
  }
  return { fetch, calls }
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

describe('greetingsAPI', () => {
  it('reads the workspace through ctx.fetch', async () => {
    const { fetch, calls } = fakeFetch(() => json({ kind: 'GreetingList', metadata: {}, items: [{ metadata: { name: 'a' } }] }))
    const api = greetingsAPI({ fetch, cluster: 'team1' })
    const items = await api.list()
    expect(items.map(g => g.metadata.name)).toEqual(['a'])
    expect(calls[0].url).toMatch(/^\/clusters\/team1\/apis\/quickstart\.railgrid\.ai\/v1alpha1\/greetings(\?|$)/)
  })

  it('calls the greet verb and reads its result', async () => {
    const { fetch, calls } = fakeFetch(() => json({ result: { message: 'Hello, World!', to: 'alice' } }))
    const api = greetingsAPI({ fetch, cluster: 'team1' })
    expect(await api.greet('hi')).toEqual({ message: 'Hello, World!', to: 'alice' })
    expect(calls[0].url).toBe('/clusters/team1/apis/quickstart.railgrid.ai/v1alpha1/greetings/hi/greet')
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ input: {} })
  })

  it('deletes only the Greeting it was shown', async () => {
    const { fetch, calls } = fakeFetch(() => json({ kind: 'Status', status: 'Success' }))
    await greetingsAPI({ fetch, cluster: 'team1' }).remove('hi', 'uid-1')
    expect(calls[0].init?.method).toBe('DELETE')
    expect(JSON.parse(String(calls[0].init?.body))).toMatchObject({ preconditions: { uid: 'uid-1' } })
  })
})

describe('verbResult', () => {
  it('throws the add-on\'s error', async () => {
    await expect(verbResult(json({ error: { code: 'NotFound', message: 'no Greeting x' } }, 404))).rejects.toThrow('no Greeting x')
  })
  it('throws kcp\'s refusal', async () => {
    await expect(verbResult(json({ kind: 'Status', message: 'forbidden: greetings/greet' }, 403))).rejects.toThrow('forbidden')
  })
  it('throws on a body that is not JSON', async () => {
    await expect(verbResult(new Response('bad gateway', { status: 502, statusText: 'Bad Gateway' }))).rejects.toThrow('502')
  })
})
