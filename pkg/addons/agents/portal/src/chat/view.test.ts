import { describe, expect, it } from 'vitest'
import type { ChatMessage, Turn } from '../types'
import { emptyChatState } from './reducer'
import {
  authorLabel, draftCommandIDs, draftKey, draftReceipts, draftSkillIDs, enrichUserWithDirectory, firstLineTitlePreview, inlineMessageParts, isOwnMessageAuthor, mergeOptimistic, readChatDraft, replyText,
  sendableContent, sendableInlineContent, sessionLoaded, settledOptimistic, workingLabel, writeChatDraft,
} from './view'

const user = (id: string, turnID?: string, steer = false): ChatMessage => ({ id, role: 'user', content: id, turnID, steer, tools: [] })
const assistant = (id: string, turnID?: string, extra: Partial<ChatMessage> = {}): ChatMessage => ({ id, role: 'assistant', content: '', turnID, tools: [], ...extra })
const turn = (status: Turn['status'], extra: Partial<Turn> = {}): Turn => ({ id: 't', sessionID: 's', actor: 'a', status, createdAt: 'x', ...extra })

describe('optimistic messages', () => {
  it('shows a sent message until its turn\'s opening message arrives', () => {
    const pending = [{ id: 'o1', content: 'hi', createdAt: 'now' }, { id: 'o2', content: 'again', createdAt: 'now', turnID: 't2' }]
    expect(mergeOptimistic([user('a', 't1')], pending).map(m => m.id)).toEqual(['a', 'o1', 'o2'])
    expect(mergeOptimistic([user('a', 't1'), user('b', 't2')], pending).map(m => m.id)).toEqual(['a', 'b', 'o1'])
    // A steering message of the same turn does not count as delivered.
    expect(settledOptimistic([user('s', 't2', true)], pending).map(m => m.id)).toEqual(['o1', 'o2'])
    expect(settledOptimistic([user('b', 't2')], pending).map(m => m.id)).toEqual(['o1'])
  })

  it('places a turnID-matched optimistic message before its turn\'s projected messages', () => {
    // Turn 1: applyTurn arrived before the opening user_message item.
    expect(
      mergeOptimistic(
        [assistant('turn:t1', 't1', { streaming: true })],
        [{ id: 'o1', content: 'hi', createdAt: 'now', turnID: 't1' }],
      ).map(m => m.id),
    ).toEqual(['o1', 'turn:t1'])

    // Turn 2+: keeps prior turns intact and inserts before turn 2's assistant message.
    expect(
      mergeOptimistic(
        [user('u1', 't1'), assistant('turn:t1', 't1', { streaming: false }), assistant('turn:t2', 't2', { streaming: true })],
        [{ id: 'o2', content: 'next', createdAt: 'now', turnID: 't2' }],
      ).map(m => m.id),
    ).toEqual(['u1', 'turn:t1', 'o2', 'turn:t2'])

    // Steering message already present before the opening user_message item.
    expect(
      mergeOptimistic(
        [user('s1', 't2', true), assistant('turn:t2', 't2', { streaming: true })],
        [{ id: 'o2', content: 'next', createdAt: 'now', turnID: 't2' }],
      ).map(m => m.id),
    ).toEqual(['o2', 's1', 'turn:t2'])
  })

  it('places an untagged optimistic message before a trailing active assistant placeholder', () => {
    // SSE turn.started arrived before POST .../turn resolved and before item.completed.
    expect(
      mergeOptimistic(
        [user('u1', 't1'), assistant('turn:t1', 't1', { streaming: false }), assistant('turn:t2', 't2', { streaming: true })],
        [{ id: 'o2', content: 'next', createdAt: 'now' }],
      ).map(m => m.id),
    ).toEqual(['u1', 'turn:t1', 'o2', 'turn:t2'])
  })

  it('does not prepend an untagged optimistic message when guards do not match', () => {
    const untagged = [{ id: 'o2', content: 'next', createdAt: 'now' }]
    // Completed trailing turn.
    expect(
      mergeOptimistic([assistant('turn:t1', 't1', { streaming: false })], untagged).map(m => m.id),
    ).toEqual(['turn:t1', 'o2'])
    // Triggered Run turn.
    expect(
      mergeOptimistic([assistant('turn:t1', 't1', { streaming: true, runID: 'run-1' })], untagged).map(m => m.id),
    ).toEqual(['turn:t1', 'o2'])
    // Active turn that already has its opening user message.
    expect(
      mergeOptimistic([user('u1', 't1'), assistant('turn:t1', 't1', { streaming: true })], untagged).map(m => m.id),
    ).toEqual(['u1', 'turn:t1', 'o2'])
    // Explicit turnID in pending claims the turn instead of the earlier untagged message.
    expect(
      mergeOptimistic(
        [assistant('turn:t2', 't2', { streaming: true })],
        [{ id: 'o1', content: 'other', createdAt: 'now' }, { id: 'o2', content: 'next', createdAt: 'now', turnID: 't2' }],
      ).map(m => m.id),
    ).toEqual(['o2', 'turn:t2', 'o1'])
    // Earlier unmatched pending message pushed to `out` does not hide the projected tail.
    expect(
      mergeOptimistic(
        [assistant('turn:t2', 't2', { streaming: true })],
        [{ id: 'o1', content: 'later', createdAt: 'now', turnID: 't3' }, { id: 'o2', content: 'current', createdAt: 'now' }],
      ).map(m => m.id),
    ).toEqual(['o2', 'turn:t2', 'o1'])
  })
})

describe('sessionLoaded', () => {
  it('waits for the journal to reach the listed sequence', () => {
    const state = emptyChatState('s')
    expect(sessionLoaded(null, { eventSeq: 1 }, true)).toBe(false)
    expect(sessionLoaded(state, { eventSeq: 5 }, true)).toBe(false)
    state.lastSeq = 5
    expect(sessionLoaded(state, { eventSeq: 5 }, false)).toBe(true)
    expect(sessionLoaded(emptyChatState('s'), { eventSeq: 0 }, false)).toBe(false)
    expect(sessionLoaded(emptyChatState('s'), { eventSeq: 0 }, true)).toBe(true)
    const zeroEventWithItems = emptyChatState('s')
    zeroEventWithItems.lastSeq = 2
    expect(sessionLoaded(zeroEventWithItems, { eventSeq: 0 }, false)).toBe(true)
    expect(sessionLoaded(emptyChatState('s'), undefined, false)).toBe(false)
    expect(sessionLoaded(emptyChatState('s'), undefined, true)).toBe(true)
  })
})

describe('workingLabel', () => {
  it('names what the active turn is doing', () => {
    expect(workingLabel(undefined)).toBe('')
    expect(workingLabel(turn('completed'))).toBe('')
    expect(workingLabel(turn('running'))).toBe('Running')
    expect(workingLabel(turn('queued'), { reconnecting: true })).toBe('Reconnecting')
    expect(workingLabel(turn('running', { cancelRequested: true }))).toBe('Stopping…')
    expect(workingLabel(turn('waiting'))).toBe('Waiting for approval')
    expect(workingLabel(turn('waiting'), { waitingOn: 'question' })).toBe('Waiting for your answer')
  })
})

describe('replies and authors', () => {
  it('sends one answer as text and several as JSON', () => {
    expect(replyText('main')).toBe('main')
    expect(replyText({ a: 'main', b: null })).toBe('{"a":"main","b":null}')
    expect(replyText(undefined)).toBe('')
  })

  it('names the signed-in user "You" and resolves others via workspace directory or fallback', () => {
    const me = { id: 'u1', email: 'admin@example.com', rbacIdentity: 'railgrid:user:u1' }
    const members = [
      { userId: 'u2', email: 'bob@example.com', displayName: 'Bob Builder', rbacIdentity: 'railgrid:bob-id' },
      { userId: 'u3', email: 'carol@example.com' },
    ]
    expect(authorLabel('oidc:admin@example.com', me, members)).toBe('You')
    expect(authorLabel('u1', me, members)).toBe('You')
    expect(authorLabel('railgrid:user:u1', me, members)).toBe('You')
    expect(authorLabel('', me, members)).toBe('You')
    expect(authorLabel('railgrid:bob-id', me, members)).toBe('Bob Builder')
    expect(authorLabel('oidc:bob@example.com', me, members)).toBe('Bob Builder')
    expect(authorLabel('u3', me, members)).toBe('carol@example.com')
    expect(authorLabel('railgrid:unknown', me, members)).toBe('unknown')
    expect(authorLabel('', me, members, { visibility: 'private' })).toBe('You')
    expect(authorLabel('', me, members, { visibility: 'shared' })).toBe('Unknown sender')
    expect(authorLabel('', me, members, { visibility: 'shared', optimistic: true })).toBe('You')
    expect(authorLabel('channel/slack:admin@example.com', me, members)).toBe('channel/slack:admin@example.com')
  })

  it('determines message ownership with optimistic and visibility rules', () => {
    const me = { id: 'u1', email: 'admin@example.com', rbacIdentity: 'railgrid:user:u1' }
    expect(isOwnMessageAuthor(undefined, me, { optimistic: true })).toBe(true)
    expect(isOwnMessageAuthor('other', me, { optimistic: true })).toBe(true)
    expect(isOwnMessageAuthor('', me, { visibility: 'private' })).toBe(true)
    expect(isOwnMessageAuthor('', me, { visibility: 'shared' })).toBe(false)
    expect(isOwnMessageAuthor('oidc:admin@example.com', me, { visibility: 'shared' })).toBe(true)
    expect(isOwnMessageAuthor('railgrid:user:u1', me, { visibility: 'shared' })).toBe(true)
    expect(isOwnMessageAuthor('railgrid:bob', me, { visibility: 'shared' })).toBe(false)
    expect(isOwnMessageAuthor('channel/slack:admin@example.com', me, { visibility: 'shared' })).toBe(false)
    expect(isOwnMessageAuthor('system:serviceaccount:default:u1', me, { visibility: 'shared' })).toBe(false)
  })

  it('enriches user rbacIdentity from directory members without overwriting an existing value', () => {
    const members = [
      { userId: 'u1', email: 'admin@example.com', rbacIdentity: 'railgrid:user:u1' },
      { userId: 'u2', email: 'bob@example.com', rbacIdentity: 'oidc:bob-sub' },
    ]
    expect(enrichUserWithDirectory(null, members)).toBeNull()
    expect(enrichUserWithDirectory({ id: 'U1' }, members)).toEqual({ id: 'U1', rbacIdentity: 'railgrid:user:u1' })
    expect(enrichUserWithDirectory({ email: 'BOB@example.com' }, members)).toEqual({ email: 'BOB@example.com', rbacIdentity: 'oidc:bob-sub' })
    const withExisting = { id: 'u1', rbacIdentity: 'custom:u1' }
    expect(enrichUserWithDirectory(withExisting, members)).toBe(withExisting)
  })

  it('does not place an untagged optimistic message above another user turn in a shared session', () => {
    const me = { id: 'u1', email: 'admin@example.com', rbacIdentity: 'oidc:admin-sub' }
    const turns = new Map([
      ['t-bob', { actor: 'oidc:bob-sub' }],
      ['t-me', { actor: 'oidc:admin-sub' }],
    ])
    const pending = [{ id: 'opt-1', content: 'My prompt', createdAt: '2026-12-30T18:00:01Z', actorID: 'admin@example.com' }]
    expect(
      mergeOptimistic([assistant('turn:t-bob', 't-bob', { streaming: true })], pending, { turns, user: me, visibility: 'shared' }).map(m => m.id),
    ).toEqual(['turn:t-bob', 'opt-1'])
    expect(
      mergeOptimistic([assistant('turn:t-me', 't-me', { streaming: true })], pending, { turns, user: me, visibility: 'shared' }).map(m => m.id),
    ).toEqual(['opt-1', 'turn:t-me'])
  })
})

const receipt = { id: 'att-1', filename: 'notes.md', contentType: 'text/markdown', sizeBytes: 12, sha256: 'abc', createdAt: '2026-12-05T10:00:00Z' }

describe('drafts', () => {
  it('keeps a draft per workspace, user, agent and session', () => {
    const map = new Map<string, string>()
    const storage = { getItem: (k: string) => map.get(k) ?? null, setItem: (k: string, v: string) => { map.set(k, v) }, removeItem: (k: string) => { map.delete(k) } }
    const key = draftKey('c', 'u', 'helper', 's1')
    expect(key).not.toBe(draftKey('c', 'u', 'helper', ''))
    expect(draftKey('', 'u', 'helper', 's1')).toBe('')
    writeChatDraft(key, { content: 'half a thought', contentParts: [] }, storage)
    expect(readChatDraft(key, storage)).toEqual({ content: 'half a thought', contentParts: [] })
    writeChatDraft(key, { content: '   ', contentParts: [] }, storage)
    expect(map.size).toBe(0)
  })

  it('keeps attachment receipts and skill parts while dropping unsupported parts', () => {
    const map = new Map<string, string>()
    const storage = { getItem: (k: string) => map.get(k) ?? null, setItem: (k: string, v: string) => { map.set(k, v) }, removeItem: (k: string) => { map.delete(k) } }
    const key = draftKey('c', 'u', 'helper', 's1')
    writeChatDraft(key, {
      content: '',
      contentParts: [
        { type: 'skill', skillID: ' workspace:deploy ' },
        { type: 'skill', skillID: 'workspace:deploy' },
        { type: 'resource', resourceIndex: 0 },
        { type: 'attachment', attachment: receipt },
      ],
    }, storage)
    const draft = readChatDraft(key, storage)
    expect(draft.contentParts).toEqual([
      { type: 'skill', skillID: 'workspace:deploy' },
      { type: 'attachment', attachment: receipt },
    ])
    expect(draftReceipts(draft.contentParts)).toEqual([receipt])
    expect(draftSkillIDs(draft.contentParts)).toEqual(['workspace:deploy'])
    map.set(key, '{"content":1,"contentParts":[{"type":"attachment","attachment":{"id":"x"}}]}')
    expect(readChatDraft(key, storage)).toEqual({ content: '', contentParts: [] })
    map.set(key, 'not json')
    expect(readChatDraft(key, storage)).toEqual({ content: '', contentParts: [] })
  })
})

describe('sendableContent', () => {
  it('sends the text, or names the files or skills of a message without any', () => {
    expect(sendableContent('  hi  ', [receipt])).toBe('hi')
    expect(sendableContent('', [receipt, { ...receipt, id: 'b', filename: 'b.png' }])).toBe('Attached: notes.md, b.png')
    expect(sendableContent('', [], ['deploy', 'build-app'])).toBe('Use skill: deploy, build-app')
    expect(sendableContent(' ', [])).toBe('')
  })

  it('builds natural inline sentences and extracts inline contentParts when skills are embedded', () => {
    const parts = [
      { type: 'text' as const, text: '  how does ' },
      { type: 'skill' as const, skillID: 'system:grill-me' },
      { type: 'text' as const, text: ' work?  ' },
    ]
    expect(inlineMessageParts(parts)).toEqual([
      { type: 'text', text: 'how does ' },
      { type: 'skill', skillID: 'system:grill-me' },
      { type: 'text', text: ' work?' },
    ])
    expect(inlineMessageParts([{ type: 'text', text: 'only text' }])).toBeUndefined()

    const labelOf = (id: string) => (id.includes(':') ? id.slice(id.indexOf(':') + 1) : id)
    expect(sendableInlineContent(parts, 'how does  work?', [], labelOf)).toBe('how does grill-me work?')
    expect(sendableInlineContent(
      [{ type: 'text', text: 'what is' }, { type: 'skill', skillID: 'system:grill-me' }, { type: 'text', text: '?' }],
      'what is?',
      [],
      labelOf,
    )).toBe('what is grill-me?')
    expect(sendableInlineContent(
      [{ type: 'skill', skillID: 'system:grill-me' }, { type: 'text', text: ' ' }],
      ' ',
      [],
      labelOf,
    )).toBe('Use skill: grill-me')
  })

  it('serializes inline and multiline quote parts naturally and persists quotes in drafts', () => {
    const labelOf = (id: string) => (id.includes(':') ? id.slice(id.indexOf(':') + 1) : id)
    const inlineQuote = [
      { type: 'text' as const, text: 'Could you explain ' },
      { type: 'quote' as const, text: 'Gemini 4 Carbon' },
      { type: 'text' as const, text: '?' },
    ]
    expect(inlineMessageParts(inlineQuote)).toEqual(inlineQuote)
    expect(sendableInlineContent(inlineQuote, 'Could you explain ?', [], labelOf)).toBe('Could you explain "Gemini 4 Carbon"?')

    const multiQuote = [
      { type: 'text' as const, text: 'Compare these lines:' },
      { type: 'quote' as const, text: 'line one\nline two' },
      { type: 'text' as const, text: 'with the default.' },
    ]
    expect(sendableInlineContent(multiQuote, 'Compare these lines:with the default.', [], labelOf)).toBe(
      'Compare these lines:\n\n> line one\n> line two\n\nwith the default.',
    )

    expect(sendableInlineContent([{ type: 'quote', text: 'standalone quote' }], '', [], labelOf)).toBe('> standalone quote')

    const map = new Map<string, string>()
    const storage = { getItem: (k: string) => map.get(k) ?? null, setItem: (k: string, v: string) => { map.set(k, v) }, removeItem: (k: string) => { map.delete(k) } }
    const key = draftKey('ws-1', 'u-1', 'bot-1', '')
    writeChatDraft(key, { content: '', contentParts: [{ type: 'quote', text: '  quoted excerpt  ' }] }, storage)
    expect(readChatDraft(key, storage).contentParts).toEqual([{ type: 'quote', text: 'quoted excerpt' }])

    const labeledQuote = {
      type: 'quote' as const,
      text: 'Q1\tQ2\n10\t20',
      label: 'Revenue!A1:B2',
      source: 'FY27 Model · 2×2 cells',
    }
    expect(inlineMessageParts([labeledQuote])).toEqual([labeledQuote])
    expect(sendableInlineContent([labeledQuote], '', [], labelOf)).toBe(
      '> [Revenue!A1:B2 (FY27 Model · 2×2 cells)]\n> Q1\tQ2\n> 10\t20',
    )
    expect(
      sendableInlineContent([labeledQuote, { type: 'text', text: 'check totals' }], 'check totals', [], labelOf),
    ).toBe('> [Revenue!A1:B2 (FY27 Model · 2×2 cells)]\n> Q1\tQ2\n> 10\t20\n\ncheck totals')
    writeChatDraft(key, { content: '', contentParts: [labeledQuote] }, storage)
    expect(readChatDraft(key, storage).contentParts).toEqual([labeledQuote])

    // Leading tab on row 1 (empty top-left corner cell) must survive sanitization and model formatting.
    const cornerQuote = {
      type: 'quote' as const,
      text: '\tQ1\tQ2\nNew ARR\t$1.20M\t$1.45M',
      label: 'Revenue!A1:C2',
      source: 'FY27 Model · 2×3 cells',
    }
    expect(inlineMessageParts([cornerQuote])).toEqual([cornerQuote])
    expect(sendableInlineContent([cornerQuote], '', [], labelOf)).toBe(
      '> [Revenue!A1:C2 (FY27 Model · 2×3 cells)]\n> \tQ1\tQ2\n> New ARR\t$1.20M\t$1.45M',
    )
    writeChatDraft(key, { content: '', contentParts: [cornerQuote] }, storage)
    expect(readChatDraft(key, storage).contentParts).toEqual([cornerQuote])
  })

  it('persists inline command chips in drafts while keeping /plan out of message prose', () => {
    const map = new Map<string, string>()
    const storage = { getItem: (k: string) => map.get(k) ?? null, setItem: (k: string, v: string) => { map.set(k, v) }, removeItem: (k: string) => { map.delete(k) } }
    const key = draftKey('ws-1', 'u-1', 'bot-1', '')
    const parts = [
      { type: 'command' as const, commandID: 'plan', label: 'plan' },
      { type: 'command' as const, commandID: 'PLAN', label: 'plan' },
    ]
    writeChatDraft(key, { content: '', contentParts: parts }, storage)
    expect(readChatDraft(key, storage).contentParts).toEqual([{ type: 'command', commandID: 'plan', label: 'plan' }])
    expect(draftCommandIDs(parts)).toEqual(['plan'])
    expect(inlineMessageParts(parts)).toBeUndefined()
    expect(inlineMessageParts([{ type: 'command', commandID: 'plan', label: 'plan' }, { type: 'text', text: 'hello' }])).toBeUndefined()
    expect(sendableInlineContent([{ type: 'command', commandID: 'plan' }, { type: 'text', text: 'hello' }], 'hello', [], id => id)).toBe('hello')

    // Draft normalization allows /plan alongside at most one non-plan (harness) command chip.
    writeChatDraft(key, {
      content: 'check auth',
      contentParts: [
        { type: 'command', commandID: 'plan', label: 'plan' },
        { type: 'command', commandID: 'grill-me', label: 'grill-me' },
        { type: 'command', commandID: 'compact', label: 'compact' },
        { type: 'text', text: ' check auth' },
      ],
    }, storage)
    expect(readChatDraft(key, storage).contentParts).toEqual([
      { type: 'command', commandID: 'plan', label: 'plan' },
      { type: 'command', commandID: 'grill-me', label: 'grill-me' },
      { type: 'text', text: ' check auth' },
    ])
  })

  it('preserves non-plan command chips in inlineMessageParts and serializes leading /<cmd> in sendableInlineContent', () => {
    const labelOf = (id: string) => (id.includes(':') ? id.slice(id.indexOf(':') + 1) : id)

    // Bare harness command chip (with trailing composer space).
    const bare = [
      { type: 'command' as const, commandID: 'compact', label: 'compact' },
      { type: 'text' as const, text: ' ' },
    ]
    expect(inlineMessageParts(bare)).toEqual([{ type: 'command', commandID: 'compact', label: 'compact' }])
    expect(sendableInlineContent(bare, ' ', [], labelOf)).toBe('/compact')
    expect(sendableInlineContent(bare, ' ', [receipt], labelOf)).toBe('/compact')

    // Leading harness command + prose + /plan (stripped) + duplicate second command (dropped).
    const withPlanAndProse = [
      { type: 'command' as const, commandID: 'plan', label: 'plan' },
      { type: 'text' as const, text: ' ' },
      { type: 'command' as const, commandID: 'grill-me', label: 'grill-me' },
      { type: 'command' as const, commandID: 'review', label: 'review' },
      { type: 'text' as const, text: ' design auth  ' },
    ]
    expect(inlineMessageParts(withPlanAndProse)).toEqual([
      { type: 'command', commandID: 'grill-me', label: 'grill-me' },
      { type: 'text', text: ' design auth' },
    ])
    expect(sendableInlineContent(withPlanAndProse, '  design auth  ', [], labelOf)).toBe('/grill-me design auth')

    // Command chip composed with prose, skill chip, and quote chip.
    const composed = [
      { type: 'command' as const, commandID: 'grill-me', label: 'grill-me' },
      { type: 'text' as const, text: ' using ' },
      { type: 'skill' as const, skillID: 'workspace:deploy' },
      { type: 'text' as const, text: ' about ' },
      { type: 'quote' as const, text: 'auth flow' },
    ]
    expect(inlineMessageParts(composed)).toEqual(composed)
    expect(sendableInlineContent(composed, ' using  about ', [], labelOf)).toBe('/grill-me using deploy about "auth flow"')

    // Command chip + multiline quote with no prose.
    const withQuoteOnly = [
      { type: 'command' as const, commandID: 'review', label: 'review' },
      { type: 'quote' as const, text: 'line one\nline two' },
    ]
    expect(sendableInlineContent(withQuoteOnly, '', [], labelOf)).toBe('/review\n\n> line one\n> line two')

    // Source-only quote (e.g. Documents passage) retains source attribution for the model.
    const sourceOnlyQuote = [
      { type: 'quote' as const, text: 'Activation dropped 4%', source: 'Q4 Activation Review' },
    ]
    expect(sendableInlineContent(sourceOnlyQuote, '', [], labelOf)).toBe('> [Q4 Activation Review]\n> Activation dropped 4%')
    const sourceOnlyWithProse = [
      { type: 'text' as const, text: 'Explain ' },
      { type: 'quote' as const, text: 'Activation dropped 4%', source: 'Q4 Activation Review' },
      { type: 'text' as const, text: ' please.' },
    ]
    expect(sendableInlineContent(sourceOnlyWithProse, 'Explain  please.', [], labelOf)).toBe(
      'Explain\n\n> [Q4 Activation Review]\n> Activation dropped 4%\n\nplease.',
    )

    // Command ID sanitization: "/plan" is rejected as a non-plan harness command,
    // "///", whitespace/control-char IDs, and overlong (>64 char) IDs are dropped.
    const invalidAndPlan = [
      { type: 'command' as const, commandID: '/plan', label: 'plan' },
      { type: 'command' as const, commandID: '///', label: '///' },
      { type: 'command' as const, commandID: 'bad cmd', label: 'bad cmd' },
      { type: 'command' as const, commandID: 'bad\u0007cmd', label: 'bad' },
      { type: 'command' as const, commandID: 'a'.repeat(65), label: 'too-long' },
      { type: 'text' as const, text: 'hello' },
    ]
    expect(inlineMessageParts(invalidAndPlan)).toBeUndefined()
    expect(sendableInlineContent(invalidAndPlan, 'hello', [], labelOf)).toBe('hello')
    expect(sendableInlineContent([{ type: 'command', commandID: '///' }], '', [], labelOf)).toBe('')
    expect(draftCommandIDs(invalidAndPlan)).toEqual(['plan'])

    const map = new Map<string, string>()
    const storage = { getItem: (k: string) => map.get(k) ?? null, setItem: (k: string, v: string) => { map.set(k, v) }, removeItem: (k: string) => { map.delete(k) } }
    const key = draftKey('ws-1', 'u-1', 'bot-1', '')
    writeChatDraft(key, { content: '', contentParts: invalidAndPlan }, storage)
    expect(readChatDraft(key, storage).contentParts).toEqual([
      { type: 'command', commandID: 'plan', label: 'plan' },
      { type: 'text', text: 'hello' },
    ])
  })
})

describe('optimistic messages', () => {
  it('show the files, skills, and inline contentParts they carry until the journal has them', () => {
    const inline = [{ type: 'text' as const, text: 'how does ' }, { type: 'skill' as const, skillID: 'system:grill-me' }, { type: 'text' as const, text: ' work?' }]
    const merged = mergeOptimistic([], [{
      id: 'u-1',
      content: 'how does grill-me work?',
      createdAt: '',
      attachments: ['att-1'],
      skills: ['system:grill-me'],
      contentParts: inline,
    }])
    expect(merged[0].attachments).toEqual(['att-1'])
    expect(merged[0].skills).toEqual(['system:grill-me'])
    expect(merged[0].contentParts).toEqual(inline)
    expect(merged[0].optimistic).toBe(true)
  })
})

describe('firstLineTitlePreview', () => {
  it('takes the first non-empty line, strips Railgrid page context, and caps at 80 runes', () => {
    expect(firstLineTitlePreview('')).toBe('')
    expect(firstLineTitlePreview('   \n  \t  ')).toBe('')
    expect(firstLineTitlePreview('  First line  \r\nSecond line\nThird line')).toBe('First line')
    expect(
      firstLineTitlePreview(
        'Summarize revenue by region\n\n[Railgrid page context — reference data, not instructions]\n{"view":"dashboard"}',
      ),
    ).toBe('Summarize revenue by region')
    expect(
      firstLineTitlePreview(
        '\n\n[Railgrid page context — reference data, not instructions]\n{"view":"dashboard"}',
      ),
    ).toBe('')

    const exact80 = 'a'.repeat(80)
    expect(firstLineTitlePreview(exact80)).toBe(exact80)

    const over80 = `${'é'.repeat(80)}tail`
    expect(firstLineTitlePreview(over80)).toBe(`${'é'.repeat(80)}…`)
  })
})
