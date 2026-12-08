import { describe, expect, it } from 'vitest'
import { endpointResult, oncallAPI } from './api'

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
const api = '/clusters/team1/apis/oncall.railgrid.ai/v1alpha1'

describe('oncallAPI', () => {
  it('reads the rotas through ctx.fetch', async () => {
    const { fetch, calls } = fakeFetch(() => json({ kind: 'RotaList', metadata: {}, items: [{ metadata: { name: 'a' } }] }))
    const items = await oncallAPI({ fetch, cluster: 'team1' }).list()
    expect(items.map(r => r.metadata.name)).toEqual(['a'])
    expect(calls[0].url.startsWith(`${api}/rotas`)).toBe(true)
  })

  it('asks the backend for shifts: a GET of the shifts endpoint, the window in the query', async () => {
    const { fetch, calls } = fakeFetch(() => json({ result: { from: 'f', to: 't', shifts: [{ rota: 'a', person: 'alice', start: 's', end: 'e' }] } }))
    const out = await oncallAPI({ fetch, cluster: 'team1' }).shifts({ rota: 'a', from: new Date('2026-12-07T09:00:00.000Z'), to: new Date('2026-12-08T09:00:00.000Z') })
    expect(out.shifts[0].person).toBe('alice')
    expect(calls[0].init?.method).toBe('GET')
    expect(calls[0].url).toBe(`${api}/shifts?from=2026-12-07T09%3A00%3A00Z&to=2026-12-08T09%3A00%3A00Z&rota=a`)
  })

  it('asks who is on call: the on-call endpoint, or one rota of it', async () => {
    const { fetch, calls } = fakeFetch(() => json({ result: { at: 'now', onCall: [] } }))
    const a = oncallAPI({ fetch, cluster: 'team1' })
    await a.onCall()
    await a.onCall('platform')
    expect(calls.map(c => c.url)).toEqual([`${api}/on-call`, `${api}/on-call/platform`])
  })
})

describe('endpointResult', () => {
  it('throws the add-on\'s error', async () => {
    await expect(endpointResult(json({ error: { code: 'Forbidden', message: 'you may not list rotas' } }, 403))).rejects.toThrow('you may not list rotas')
  })
  it('throws kcp\'s refusal', async () => {
    await expect(endpointResult(json({ kind: 'Status', message: 'shifts is forbidden' }, 403))).rejects.toThrow('forbidden')
  })
})
