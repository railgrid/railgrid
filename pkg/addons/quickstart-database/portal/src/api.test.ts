import { describe, expect, it } from 'vitest'
import { guestbooksAPI, verbResult } from './api'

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
const base = '/clusters/team1/apis/guestbook.railgrid.ai/v1alpha1/guestbooks'

describe('guestbooksAPI', () => {
  it('reads the books through ctx.fetch', async () => {
    const { fetch, calls } = fakeFetch(() => json({ kind: 'GuestbookList', metadata: {}, items: [{ metadata: { name: 'a' } }] }))
    const items = await guestbooksAPI({ fetch, cluster: 'team1' }).list()
    expect(items.map(b => b.metadata.name)).toEqual(['a'])
    expect(calls[0].url).toMatch(new RegExp(`^${base.replace(/\./g, '\\.')}(\\?|$)`))
  })

  it('signs with the sign verb', async () => {
    const { fetch, calls } = fakeFetch(() => json({ result: { id: 7, author: 'alice', message: 'hi', createdAt: '2026-12-07T09:00:00Z' } }))
    const entry = await guestbooksAPI({ fetch, cluster: 'team1' }).sign('offsite', 'hi')
    expect(entry.id).toBe(7)
    expect(calls[0].url).toBe(`${base}/offsite/sign`)
    expect(calls[0].init?.method).toBe('POST')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ input: { message: 'hi' } })
  })

  it('reads a page of entries with the entries verb', async () => {
    const { fetch, calls } = fakeFetch(() => json({ result: { entries: [], total: 3, before: 5 } }))
    const api = guestbooksAPI({ fetch, cluster: 'team1' })
    expect(await api.entries('offsite')).toEqual({ entries: [], total: 3, before: 5 })
    expect(calls[0].url).toBe(`${base}/offsite/entries`)
    expect(calls[0].init?.method).toBe('GET')
    await api.entries('offsite', { before: 5, limit: 20 })
    expect(calls[1].url).toBe(`${base}/offsite/entries?before=5&limit=20`)
  })

  it('closes a book with a merge patch of its spec', async () => {
    const { fetch, calls } = fakeFetch(() => json({ metadata: { name: 'offsite' }, spec: { closed: true } }))
    await guestbooksAPI({ fetch, cluster: 'team1' }).setClosed('offsite', true)
    expect(calls[0].init?.method).toBe('PATCH')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ spec: { closed: true } })
  })
})

describe('verbResult', () => {
  it('throws the add-on\'s error', async () => {
    await expect(verbResult(json({ error: { code: 'Closed', message: 'the Guestbook x takes no more signatures' } }, 409))).rejects.toThrow('no more signatures')
  })
  it('throws kcp\'s refusal', async () => {
    await expect(verbResult(json({ kind: 'Status', message: 'forbidden: guestbooks/sign' }, 403))).rejects.toThrow('forbidden')
  })
})
