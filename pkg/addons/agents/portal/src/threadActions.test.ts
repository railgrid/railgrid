import { describe, expect, it, vi } from 'vitest'
import {
  buildMoveSessionSettings,
  buildThreadHref,
  formatHoverUpdatedTime,
  formatTranscriptMarkdown,
  isSessionCreator,
  loadFullTranscriptSnapshot,
  threadKey,
} from './threadActions'
import type { Item, Session, SessionSnapshot } from './types'

function makeItem(seq: number, overrides: Partial<Item> = {}): Item {
  return {
    sessionID: 's-1',
    seq,
    id: `i-${seq}`,
    type: 'user_message',
    status: 'completed',
    content: `msg ${seq}`,
    createdAt: '',
    updatedAt: '',
    ...overrides,
  }
}

function makeSnapshot(
  items: Item[],
  overrides: Partial<SessionSnapshot> = {},
): SessionSnapshot {
  return {
    items,
    turns: [],
    requests: [],
    events: [],
    eventSeq: 0,
    ...overrides,
  }
}

function makeSession(title: string): Session {
  return {
    id: 's-1',
    title,
    createdAt: '',
    updatedAt: '',
  } as Session
}

describe('threadActions helpers', () => {
  it('formats hover timestamps and thread keys cleanly', () => {
    expect(threadKey('general-assistant', 's-1')).toBe('general-assistant:s-1')
    expect(formatHoverUpdatedTime(undefined)).toBe('')
    expect(formatHoverUpdatedTime('not-a-date')).toBe('')
    const sameYear = formatHoverUpdatedTime('2026-12-09T17:35:00Z', new Date('2026-12-10T10:00:00Z'))
    expect(sameYear).toMatch(/^Updated Dec 9/)
    const prevYear = formatHoverUpdatedTime('2025-11-02T17:35:00Z', new Date('2026-12-10T10:00:00Z'))
    expect(prevYear).toMatch(/2025/)
  })

  it('builds thread deep links from hrefFor or basePath', () => {
    expect(
      buildThreadHref(
        { basePath: '/org/ws/addons/agents', hrefFor: target => ('addon' in target ? `/org/ws/addons/${target.addon}/${target.path}` : null) },
        'agent a',
        's/1',
      ),
    ).toContain('/org/ws/addons/agents/threads/agent%20a/s%2F1')

    expect(
      buildThreadHref(
        { basePath: '/org/ws/addons/agents/' },
        'general-assistant',
        's-2',
      ),
    ).toContain('/org/ws/addons/agents/threads/general-assistant/s-2')
  })

  it('formats transcript markdown with user and final assistant turns while skipping commentary', () => {
    const md = formatTranscriptMarkdown(
      { id: 's-1', title: 'Deploy Tilt' },
      [
        { sessionID: 's-1', seq: 1, id: 'i-1', type: 'user_message', status: 'completed', content: 'Check status', createdAt: '', updatedAt: '' },
        { sessionID: 's-1', seq: 2, id: 'i-2', type: 'agent_message', phase: 'commentary', status: 'completed', content: 'Thinking...', createdAt: '', updatedAt: '' },
        { sessionID: 's-1', seq: 3, id: 'i-3', type: 'tool_call', status: 'completed', content: '{}', createdAt: '', updatedAt: '' },
        { sessionID: 's-1', seq: 4, id: 'i-4', type: 'agent_message', phase: 'final', status: 'completed', content: 'All healthy.', createdAt: '', updatedAt: '' },
      ],
    )
    expect(md).toBe('# Deploy Tilt\n\n## User\n\nCheck status\n\n## Assistant\n\nAll healthy.')
  })

  it('computes move settings cleanly across projects, folders, and unfiled state while preserving effort overrides', () => {
    const base = {
      settings: {
        project: 'cat-club',
        reasoningEffortByModel: { 'gpt-6-luna': 'high' },
      },
    }

    expect(buildMoveSessionSettings(base, 'cat-club', { kind: 'folder', name: 'Work' })).toEqual({
      folder: 'Work',
      projectUnlinked: true,
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })

    expect(buildMoveSessionSettings(
      { settings: { folder: 'Work', projectUnlinked: true, reasoningEffortByModel: { 'gpt-6-luna': 'high' } } },
      null,
      { kind: 'project', name: 'dog-club' },
    )).toEqual({
      project: 'dog-club',
      projects: ['dog-club'],
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })

    expect(buildMoveSessionSettings(base, 'cat-club', { kind: 'none' })).toEqual({
      projectUnlinked: true,
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })
  })

  it('clears hidden when explicitly placing a session into a project or folder, while leaving unfiled state intact', () => {
    const hiddenSession = {
      settings: {
        hidden: true,
        reasoningEffortByModel: { 'gpt-6-luna': 'high' },
      },
    }

    expect(buildMoveSessionSettings(hiddenSession, null, { kind: 'project', name: 'todo-app' })).toEqual({
      project: 'todo-app',
      projects: ['todo-app'],
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })

    expect(buildMoveSessionSettings(hiddenSession, null, { kind: 'folder', name: 'Work' })).toEqual({
      folder: 'Work',
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })

    expect(buildMoveSessionSettings(hiddenSession, null, { kind: 'none' })).toEqual({
      hidden: true,
      reasoningEffortByModel: { 'gpt-6-luna': 'high' },
    })
  })

  it('matches session creator case-insensitively across rbacIdentity, email, and id while ignoring channel/ and system: prefixes', () => {
    const me = { id: 'U-1', email: 'Alice@Example.com', rbacIdentity: 'railgrid:user:u-1' }
    expect(isSessionCreator('RAILGRID:USER:U-1', me)).toBe(true)
    expect(isSessionCreator('oidc:alice@example.com', me)).toBe(true)
    expect(isSessionCreator('dex:u-1', me)).toBe(true)
    expect(isSessionCreator('channel/slack:alice@example.com', me)).toBe(false)
    expect(isSessionCreator('channel/slack:u-1', me)).toBe(false)
    expect(isSessionCreator('system:serviceaccount:default:alice', { id: 'alice' })).toBe(false)
    expect(isSessionCreator('system:serviceaccount:default:u-1', me)).toBe(false)
    expect(isSessionCreator('', me)).toBe(false)
  })
})

describe('loadFullTranscriptSnapshot', () => {
  it('returns a single-page complete transcript without truncation', async () => {
    const session = makeSession('Single page')
    const fetchPage = vi.fn().mockResolvedValueOnce(
      makeSnapshot([makeItem(1), makeItem(2)], { session, hasEarlier: false, truncated: false }),
    )

    const result = await loadFullTranscriptSnapshot(fetchPage, 's-1', { pageLimit: 10 })

    expect(fetchPage).toHaveBeenCalledTimes(1)
    expect(fetchPage).toHaveBeenCalledWith({ sessionID: 's-1', limit: 10 })
    expect(result).toEqual({
      session,
      items: [makeItem(1), makeItem(2)],
      truncated: false,
    })
  })

  it('pages backwards when earlier items were dropped for byte budget and dedupes in order', async () => {
    const newestSession = makeSession('Newest title')
    const olderSession = makeSession('Older title')
    const fetchPage = vi.fn()
      .mockResolvedValueOnce(
        makeSnapshot([makeItem(3, { content: 'newest-3' }), makeItem(4)], {
          session: newestSession,
          hasEarlier: true,
          truncated: true,
        }),
      )
      .mockResolvedValueOnce(
        makeSnapshot([makeItem(1), makeItem(2), makeItem(3, { content: 'older-3' })], {
          session: olderSession,
          hasEarlier: false,
          truncated: false,
        }),
      )

    const result = await loadFullTranscriptSnapshot(fetchPage, 's-1', { pageLimit: 10 })

    expect(fetchPage).toHaveBeenCalledTimes(2)
    expect(fetchPage).toHaveBeenNthCalledWith(1, { sessionID: 's-1', limit: 10 })
    expect(fetchPage).toHaveBeenNthCalledWith(2, { sessionID: 's-1', before: 3, limit: 10 })
    expect(result?.session).toEqual(newestSession)
    expect(result?.items.map(i => i.seq)).toEqual([1, 2, 3, 4])
    expect(result?.items.find(i => i.seq === 3)?.content).toBe('newest-3')
    expect(result?.truncated).toBe(false)
  })

  it('falls back to pageLimit heuristic when server omits hasEarlier', async () => {
    const fetchPage = vi.fn()
      .mockResolvedValueOnce(makeSnapshot([makeItem(3), makeItem(4)]))
      .mockResolvedValueOnce(makeSnapshot([makeItem(2)]))

    const result = await loadFullTranscriptSnapshot(fetchPage, 's-1', { pageLimit: 2 })

    expect(fetchPage).toHaveBeenCalledTimes(2)
    expect(fetchPage).toHaveBeenNthCalledWith(2, { sessionID: 's-1', before: 3, limit: 2 })
    expect(result?.items.map(i => i.seq)).toEqual([2, 3, 4])
    expect(result?.truncated).toBe(false)
  })

  it('continues paging backwards and flags truncation for an oversized message marker', async () => {
    const fetchPage = vi.fn()
      .mockResolvedValueOnce(
        makeSnapshot(
          [makeItem(2, { type: 'agent_message', phase: 'final', content: 'huge reply\n… [truncated: exceeded snapshot size limit]' })],
          { hasEarlier: true, truncated: true },
        ),
      )
      .mockResolvedValueOnce(
        makeSnapshot([makeItem(1, { type: 'user_message', content: 'question' })], {
          hasEarlier: false,
          truncated: false,
        }),
      )

    const result = await loadFullTranscriptSnapshot(fetchPage, 's-1', { pageLimit: 10 })

    expect(fetchPage).toHaveBeenCalledTimes(2)
    expect(result?.items.map(i => i.seq)).toEqual([1, 2])
    expect(result?.truncated).toBe(true)
  })

  it('flags truncation on a single-page truncated response with hasEarlier false', async () => {
    const fetchPage = vi.fn().mockResolvedValueOnce(
      makeSnapshot([makeItem(1)], { hasEarlier: false, truncated: true }),
    )

    const result = await loadFullTranscriptSnapshot(fetchPage, 's-1', { pageLimit: 10 })

    expect(result?.truncated).toBe(true)
  })

  it('does not flag truncation when only an intermediate tool_call item was truncated', async () => {
    const fetchPage = vi.fn()
      .mockResolvedValueOnce(
        makeSnapshot(
          [makeItem(2, { type: 'tool_call', content: '', data: { _truncated: true } })],
          { hasEarlier: true, truncated: true },
        ),
      )
      .mockResolvedValueOnce(
        makeSnapshot([makeItem(1, { type: 'user_message', content: 'hello' })], {
          hasEarlier: false,
          truncated: false,
        }),
      )

    const result = await loadFullTranscriptSnapshot(fetchPage, 's-1', { pageLimit: 10 })

    expect(fetchPage).toHaveBeenCalledTimes(2)
    expect(result?.items.map(i => i.seq)).toEqual([1, 2])
    expect(result?.truncated).toBe(false)
  })

  it('stops at maxPages and flags truncation when hasEarlier remains true', async () => {
    const fetchPage = vi.fn()
      .mockResolvedValueOnce(makeSnapshot([makeItem(5), makeItem(6)], { hasEarlier: true }))
      .mockResolvedValueOnce(makeSnapshot([makeItem(3), makeItem(4)], { hasEarlier: true }))

    const result = await loadFullTranscriptSnapshot(fetchPage, 's-1', { pageLimit: 2, maxPages: 2 })

    expect(fetchPage).toHaveBeenCalledTimes(2)
    expect(result?.items.map(i => i.seq)).toEqual([3, 4, 5, 6])
    expect(result?.truncated).toBe(true)
  })

  it('terminates safely on non-progressing before or empty page with hasEarlier true', async () => {
    const nonProgressingFetch = vi.fn()
      .mockResolvedValueOnce(makeSnapshot([makeItem(5)], { hasEarlier: true }))
      .mockResolvedValueOnce(makeSnapshot([makeItem(5)], { hasEarlier: true }))

    const nonProgressing = await loadFullTranscriptSnapshot(nonProgressingFetch, 's-1', { pageLimit: 10, maxPages: 5 })
    expect(nonProgressingFetch).toHaveBeenCalledTimes(2)
    expect(nonProgressing?.truncated).toBe(true)

    const emptyPageFetch = vi.fn()
      .mockResolvedValueOnce(makeSnapshot([], { hasEarlier: true }))

    const emptyPage = await loadFullTranscriptSnapshot(emptyPageFetch, 's-1', { pageLimit: 10, maxPages: 5 })
    expect(emptyPageFetch).toHaveBeenCalledTimes(1)
    expect(emptyPage?.items).toEqual([])
    expect(emptyPage?.truncated).toBe(true)
  })

  it('returns null and stops fetching when shouldAbort turns true mid-pagination', async () => {
    let aborted = false
    const fetchPage = vi.fn().mockImplementationOnce(async () => {
      aborted = true
      return makeSnapshot([makeItem(3)], { hasEarlier: true })
    })

    const result = await loadFullTranscriptSnapshot(fetchPage, 's-1', {
      pageLimit: 10,
      shouldAbort: () => aborted,
    })

    expect(fetchPage).toHaveBeenCalledTimes(1)
    expect(result).toBeNull()
  })
})
