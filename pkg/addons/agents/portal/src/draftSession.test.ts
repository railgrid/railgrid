import { describe, expect, it, vi } from 'vitest'
import { ApiError } from './api'
import { createSessionForDraft } from './draftSession'

describe('createSessionForDraft', () => {
  it('creates the session under the draft id', async () => {
    const create = vi.fn(async (id: string) => ({ id }))
    const mint = vi.fn(() => 'fresh')
    const res = await createSessionForDraft(create, 'draft-1', { mint, canRetry: () => true })
    expect(res).toEqual({ created: { id: 'draft-1' }, retried: false })
    expect(mint).not.toHaveBeenCalled()
  })

  it('mints a fresh id and retries once when the draft id already names a session (409 conflict)', async () => {
    const create = vi.fn(async (id: string) => {
      if (id === 'spent') throw new ApiError(409, 'conflict', 'conflict')
      return { id }
    })
    const mint = vi.fn(() => 'fresh')
    const res = await createSessionForDraft(create, 'spent', { mint, canRetry: () => true })
    expect(res).toEqual({ created: { id: 'fresh' }, retried: true })
    expect(create.mock.calls.map(c => c[0])).toEqual(['spent', 'fresh'])
    expect(mint).toHaveBeenCalledTimes(1)
  })

  it('still mints (so the composer is not stuck) but rethrows when it cannot retry, e.g. files bound to the old id', async () => {
    const conflict = new ApiError(409, 'conflict', 'conflict')
    const create = vi.fn(async () => { throw conflict })
    const mint = vi.fn(() => 'fresh')
    await expect(createSessionForDraft(create, 'spent', { mint, canRetry: () => false })).rejects.toBe(conflict)
    expect(create).toHaveBeenCalledTimes(1)
    expect(mint).toHaveBeenCalledTimes(1)
  })

  it('does not treat other 409s (turn_active, not_ready) or other errors as an id conflict', async () => {
    for (const err of [new ApiError(409, 'not ready', 'not_ready'), new ApiError(409, 'busy', 'turn_active'), new ApiError(500, 'internal', 'internal')]) {
      const mint = vi.fn(() => 'fresh')
      await expect(createSessionForDraft(async () => { throw err }, 'd', { mint, canRetry: () => true })).rejects.toBe(err)
      expect(mint).not.toHaveBeenCalled()
    }
  })
})
