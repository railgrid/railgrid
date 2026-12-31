import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import {
  TYPING_EXPIRY_MS,
  formatTypingSummary,
  getActiveTypists,
  normalizeTypistNames,
  parseTypingFocus,
} from './typingIndicator.ts'

const __dirname = path.dirname(fileURLToPath(import.meta.url))

test('normalizeTypistNames trims, drops blanks, and deduplicates case-insensitively', () => {
  assert.deepEqual(
    normalizeTypistNames(['  Alex Chen ', '', '   ', 'alex chen', 'Sam Rivera']),
    ['Alex Chen', 'Sam Rivera'],
  )
})

test('formatTypingSummary matches zero-slop plain-name copy and aria labels', () => {
  assert.deepEqual(formatTypingSummary([]), { names: [], label: '', ariaLabel: '' })

  assert.deepEqual(formatTypingSummary(['Alex Chen']), {
    names: ['Alex Chen'],
    label: 'Alex Chen',
    ariaLabel: 'Alex Chen is typing',
  })

  assert.deepEqual(formatTypingSummary(['Alex Chen', 'Sam Rivera']), {
    names: ['Alex Chen', 'Sam Rivera'],
    label: 'Alex Chen, Sam Rivera',
    ariaLabel: 'Alex Chen and Sam Rivera are typing',
  })

  assert.deepEqual(formatTypingSummary(['Alex Chen', 'Sam Rivera', 'Jordan Lee']), {
    names: ['Alex Chen', 'Sam Rivera', 'Jordan Lee'],
    label: 'Alex Chen, Sam Rivera +1',
    ariaLabel: 'Alex Chen, Sam Rivera and 1 more are typing',
  })

  assert.deepEqual(formatTypingSummary(['Alex Chen', 'Sam Rivera', 'Jordan Lee', 'Pat Kim']), {
    names: ['Alex Chen', 'Sam Rivera', 'Jordan Lee', 'Pat Kim'],
    label: 'Alex Chen, Sam Rivera +2',
    ariaLabel: 'Alex Chen, Sam Rivera and 2 more are typing',
  })
})

test('parseTypingFocus accepts only { typing: true } and strips idle/unknown values', () => {
  assert.deepEqual(parseTypingFocus({ typing: true }), { typing: true })
  assert.deepEqual(parseTypingFocus({ typing: true, extra: 'ignored', at: 123 }), { typing: true })
  assert.equal(parseTypingFocus({ typing: false }), null)
  assert.equal(parseTypingFocus({}), null)
  assert.equal(parseTypingFocus(null), null)
  assert.equal(parseTypingFocus('typing'), null)
})

test('getActiveTypists expires stale typing peers after 6s and tracks nextExpiryMs', () => {
  const receipts = new Map()
  const t0 = Date.parse('2026-12-30T18:00:00.000Z')
  const peers = [
    {
      peerId: 'p1',
      actor: 'alex@example.com',
      displayName: 'Alex',
      focus: { typing: true },
      updatedAt: '2026-12-30T18:00:00.000Z',
    },
    {
      peerId: 'p2',
      actor: 'sam@example.com',
      displayName: 'Sam Rivera',
      focus: null,
      updatedAt: '2026-12-30T18:00:00.000Z',
    },
    {
      peerId: 'p3',
      actor: 'old@example.com',
      displayName: 'Old Typist',
      focus: { typing: true },
      updatedAt: '2026-12-30T17:59:50.000Z',
    },
  ]

  const first = getActiveTypists(peers, {
    nowMs: t0 + 1000,
    receipts,
    resolveDisplayName: (actor, fallback) => actor === 'alex@example.com' ? 'Alex Chen' : fallback,
  })
  assert.deepEqual(first.names, ['Alex Chen'])
  assert.equal(first.nextExpiryMs, t0 + TYPING_EXPIRY_MS)

  const expired = getActiveTypists(peers, {
    nowMs: t0 + TYPING_EXPIRY_MS + 1,
    receipts,
    resolveDisplayName: (actor, fallback) => actor === 'alex@example.com' ? 'Alex Chen' : fallback,
  })
  assert.deepEqual(expired.names, [])
  assert.equal(expired.nextExpiryMs, null)

  // A refreshed timestamp revives the typist.
  const refreshedPeers = [
    {
      ...peers[0],
      updatedAt: new Date(t0 + TYPING_EXPIRY_MS + 200).toISOString(),
    },
  ]
  const revived = getActiveTypists(refreshedPeers, {
    nowMs: t0 + TYPING_EXPIRY_MS + 200,
    receipts,
    resolveDisplayName: () => 'Alex Chen',
  })
  assert.deepEqual(revived.names, ['Alex Chen'])
  assert.equal(revived.nextExpiryMs, t0 + TYPING_EXPIRY_MS + 200 + TYPING_EXPIRY_MS)
  assert.equal(receipts.has('p3'), false)
})

test('AITypingIndicator.vue and agent-ui.css match zero-slop contract and reduced-motion rule', () => {
  const vue = fs.readFileSync(path.join(__dirname, 'AITypingIndicator.vue'), 'utf8')
  assert.match(vue, /class="k-ai-sr-only" role="status" aria-live="polite" aria-atomic="true">\{\{ summary\.ariaLabel \}\}<\/span>/)
  assert.match(vue, /class="k-ai-message k-ai-message--user k-ai-typing-entry"/)
  assert.match(vue, /aria-hidden="true"/)
  assert.match(vue, /k-ai-message__content--bubble k-ai-typing-bubble/)
  assert.equal((vue.match(/<span \/>/g) ?? []).length, 3)
  assert.match(vue, /k-ai-message-metadata k-ai-message-author/)
  const template = vue.slice(vue.indexOf('<template>'))
  assert.doesNotMatch(template, /steer/i)

  const css = fs.readFileSync(path.join(__dirname, 'agent-ui.css'), 'utf8')
  assert.match(css, /@keyframes k-ai-typing-fade/)
  assert.match(css, /@keyframes k-ai-typing-wave/)
  assert.match(css, /\.k-ai-typing-entry\s*\{/)
  assert.match(css, /\.k-ai-message\.k-ai-typing-entry\s+\.k-ai-message-author\s*\{\s*opacity:\s*1;\s*margin-inline-end:\s*0;\s*\}/)
  assert.match(css, /\.k-ai-typing-bubble\s*\{/)
  assert.match(css, /prefers-reduced-motion:\s*reduce/)
  assert.match(css, /opacity:\s*0\.72/)
})

test('getActiveTypists keeps live updates visible across forward and backward browser clock skew', () => {
  const t0 = Date.parse('2026-12-30T18:00:00.000Z')

  // Viewer clock 30s ahead of server: live delta must NOT be dropped or truncated.
  const aheadReceipts = new Map()
  const aheadPeer = {
    peerId: 'p-ahead',
    actor: 'sam@example.com',
    displayName: 'Sam Rivera',
    focus: { typing: true },
    updatedAt: new Date(t0 - 30_000).toISOString(),
    isLive: true,
  }
  const aheadFirst = getActiveTypists([aheadPeer], { nowMs: t0, receipts: aheadReceipts })
  assert.deepEqual(aheadFirst.names, ['Sam Rivera'])
  assert.equal(aheadFirst.nextExpiryMs, t0 + TYPING_EXPIRY_MS)
  assert.deepEqual(getActiveTypists([aheadPeer], { nowMs: t0 + TYPING_EXPIRY_MS - 1, receipts: aheadReceipts }).names, ['Sam Rivera'])
  assert.deepEqual(getActiveTypists([aheadPeer], { nowMs: t0 + TYPING_EXPIRY_MS, receipts: aheadReceipts }).names, [])

  // Viewer clock 30s behind server: live delta still expires locally after expiryMs.
  const behindReceipts = new Map()
  const behindPeer = {
    peerId: 'p-behind',
    actor: 'jordan@example.com',
    displayName: 'Jordan Lee',
    focus: { typing: true },
    updatedAt: new Date(t0 + 30_000).toISOString(),
    isLive: true,
  }
  const behindFirst = getActiveTypists([behindPeer], { nowMs: t0, receipts: behindReceipts })
  assert.deepEqual(behindFirst.names, ['Jordan Lee'])
  assert.equal(behindFirst.nextExpiryMs, t0 + TYPING_EXPIRY_MS)

  // Initial snapshot with clockOffsetMs = -30s (viewer 30s ahead): fresh peer stays, stale peer drops.
  const snapReceipts = new Map()
  const snapResult = getActiveTypists(
    [
      {
        peerId: 'p-fresh',
        actor: 'alex@example.com',
        displayName: 'Alex Chen',
        focus: { typing: true },
        updatedAt: new Date(t0 - 30_000).toISOString(),
      },
      {
        peerId: 'p-stale',
        actor: 'old@example.com',
        displayName: 'Old Typist',
        focus: { typing: true },
        updatedAt: new Date(t0 - 40_000).toISOString(),
      },
    ],
    { nowMs: t0, receipts: snapReceipts, clockOffsetMs: -30_000 },
  )
  assert.deepEqual(snapResult.names, ['Alex Chen'])
  assert.equal(snapResult.nextExpiryMs, t0 + TYPING_EXPIRY_MS)

  // Recomputing mid-interval (expiryMs / 2 later) must NOT double-count elapsed time on skewed snapshots.
  const midReceipts = new Map()
  const skewedPeer = {
    peerId: 'p-skewed-2s',
    actor: 'alex@example.com',
    displayName: 'Alex Chen',
    focus: { typing: true },
    updatedAt: new Date(t0 - 32_000).toISOString(), // 2s old on server clock when offset is -30s (4s remaining)
  }
  const initial = getActiveTypists([skewedPeer], { nowMs: t0, receipts: midReceipts, clockOffsetMs: -30_000 })
  assert.deepEqual(initial.names, ['Alex Chen'])
  assert.deepEqual(Array.from(initial.activePeerIds), ['p-skewed-2s'])
  assert.equal(initial.nextExpiryMs, t0 + 4_000)

  const mid = getActiveTypists([skewedPeer], { nowMs: t0 + TYPING_EXPIRY_MS / 2, receipts: midReceipts, clockOffsetMs: -30_000 })
  assert.deepEqual(mid.names, ['Alex Chen'])
  assert.deepEqual(Array.from(mid.activePeerIds), ['p-skewed-2s'])
  assert.equal(mid.nextExpiryMs, t0 + 4_000)

  const expired = getActiveTypists([skewedPeer], { nowMs: t0 + 4_000, receipts: midReceipts, clockOffsetMs: -30_000 })
  assert.deepEqual(expired.names, [])
  assert.equal(expired.activePeerIds.size, 0)
  assert.equal(expired.activeActorKeys.size, 0)

  // Explicit isLive: false snapshot peer for an already-tracked peer must NOT be promoted to live.
  const snapPromoteReceipts = new Map()
  const initialSnap = {
    peerId: 'p-snap',
    actor: 'railgrid:Bob@example.com',
    displayName: 'Bob',
    focus: { typing: true },
    updatedAt: new Date(t0 - 30_000).toISOString(),
    isLive: false,
  }
  assert.deepEqual(getActiveTypists([initialSnap], { nowMs: t0, receipts: snapPromoteReceipts, clockOffsetMs: -30_000 }).names, ['Bob'])
  assert.deepEqual(Array.from(getActiveTypists([initialSnap], { nowMs: t0, receipts: snapPromoteReceipts, clockOffsetMs: -30_000 }).activeActorKeys), ['bob@example.com'])
  const staleSnap = {
    ...initialSnap,
    updatedAt: new Date(t0 - 45_000).toISOString(), // 15s stale on server clock
    isLive: false,
  }
  assert.deepEqual(getActiveTypists([staleSnap], { nowMs: t0, receipts: snapPromoteReceipts, clockOffsetMs: -30_000 }).names, [])
})
