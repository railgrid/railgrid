import assert from 'node:assert/strict'
import test from 'node:test'
import { normalizeThreadEntry, normalizeThreadsResponse } from '../../../provider-sdk/portalkit/threads.ts'

test('normalizeThreadEntry validates and bounds decision and conversation entries', () => {
  const validDecision = normalizeThreadEntry({
    version: 1,
    id: 'inbox-1',
    kind: 'decision',
    title: 'Approve tool call',
    agent: { name: 'media-watch', displayName: 'Media Watch' },
    origin: 'pending approval',
    lastActivityAt: '2026-12-01T08:00:00Z',
    openSubPath: 'agents/media-watch/chat/s1',
    decision: {
      summary: 'Restart jellyfin?',
      quick: [
        { id: 'approve', label: 'Approve', tone: 'primary', body: { decision: 'approve' } },
      ],
    },
  })
  assert.ok(validDecision)
  assert.equal(validDecision.kind, 'decision')
  assert.equal(validDecision.decision?.quick?.length, 1)

  const validConv = normalizeThreadEntry({
    version: 1,
    id: 'session:s1',
    kind: 'conversation',
    title: '  Overnight\ncheck  ',
    agent: { name: 'media-watch' },
    origin: 'schedule',
    lastActivityAt: '2026-12-01T06:12:00Z',
    openSubPath: 'agents/media-watch/chat/s1',
    unread: true,
    preview: 'x'.repeat(200),
  })
  assert.ok(validConv)
  assert.equal(validConv.title, 'Overnight check')
  assert.equal(validConv.preview?.length, 160)

  // Rejects path traversal, scheme URLs, and bad timestamps.
  assert.equal(normalizeThreadEntry({
    version: 1, id: 'bad', kind: 'conversation', title: 't', agent: { name: 'a' },
    origin: 'chat', lastActivityAt: '2026-12-01T00:00:00Z', openSubPath: '../escape',
  }), null)
  assert.equal(normalizeThreadEntry({
    version: 1, id: 'bad2', kind: 'conversation', title: 't', agent: { name: 'a' },
    origin: 'chat', lastActivityAt: '2026-12-01T00:00:00Z', openSubPath: 'https://evil.example',
  }), null)
  assert.equal(normalizeThreadEntry({
    version: 1, id: 'bad3', kind: 'conversation', title: 't', agent: { name: 'a' },
    origin: 'chat', lastActivityAt: 'not-a-date', openSubPath: 'agents/a/chat/s1',
  }), null)
})

test('normalizeThreadsResponse counts dropped invalid entries', () => {
  const res = normalizeThreadsResponse({
    items: [
      {
        version: 1, id: 'ok', kind: 'conversation', title: 'Digest',
        agent: { name: 'news' }, origin: 'schedule', lastActivityAt: '2026-12-01T08:00:00Z',
        openSubPath: 'agents/news/chat/s1', unread: true,
      },
      { version: 2, id: 'bad-ver' },
      null,
    ],
  })
  assert.equal(res.items.length, 1)
  assert.equal(res.dropped, 2)
})
