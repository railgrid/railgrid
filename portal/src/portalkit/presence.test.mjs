import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import test from 'node:test'
import ts from 'typescript'
import { computed, effectScope, nextTick, ref, shallowRef, watch } from 'vue'

const here = path.dirname(new URL(import.meta.url).pathname)

function transpile(src) {
  return ts.transpileModule(src, {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  }).outputText
}

const [presenceColorSrc, sseStreamSrc, useResourcePresenceSrc, presenceStackSrc, uiCSS] = await Promise.all([
  readFile(path.join(here, 'presenceColor.ts'), 'utf8'),
  readFile(path.join(here, 'sseStream.ts'), 'utf8'),
  readFile(path.join(here, 'useResourcePresence.ts'), 'utf8'),
  readFile(path.join(here, 'PresenceStack.vue'), 'utf8'),
  readFile(path.join(here, '../assets/railgrid-ui.css'), 'utf8'),
])

const presenceColorMod = { exports: {} }
new Function('module', 'exports', 'require', transpile(presenceColorSrc))(
  presenceColorMod,
  presenceColorMod.exports,
  name => { throw new Error(`unexpected import ${name}`) },
)

const sseStreamMod = { exports: {} }
new Function('module', 'exports', 'require', transpile(sseStreamSrc))(
  sseStreamMod,
  sseStreamMod.exports,
  name => { throw new Error(`unexpected import ${name}`) },
)

const useResourcePresenceMod = { exports: {} }
new Function('module', 'exports', 'require', transpile(useResourcePresenceSrc))(
  useResourcePresenceMod,
  useResourcePresenceMod.exports,
  name => {
    const clean = name.replace(/\.ts$/, '')
    if (clean === 'vue') return { computed, onBeforeUnmount: () => {}, ref, shallowRef, watch }
    if (clean === './presenceColor') return presenceColorMod.exports
    if (clean === './sseStream') return sseStreamMod.exports
    throw new Error(`unexpected import ${name}`)
  },
)

const { PRESENCE_PALETTE, pickPeerColor, sanitizePeerColor } = presenceColorMod.exports
const { openSSEStream } = sseStreamMod.exports
const {
  buildRemoteViewers,
  createResourcePresenceCore,
  dedupeRemotePeersByActor,
  formatPeerDisplayName,
  normalizeActorKey,
  useResourcePresence,
} = useResourcePresenceMod.exports

function makeSSEStream() {
  let controller
  let closed = false
  const encoder = new TextEncoder()
  const stream = new ReadableStream({
    start(c) {
      controller = c
    },
    cancel() {
      closed = true
    },
  })
  return {
    stream,
    push(event, data) {
      controller.enqueue(encoder.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`))
    },
    close() {
      if (closed) return
      closed = true
      try {
        controller.close()
      } catch {
        // Already closed by abort/cancel.
      }
    },
  }
}

async function tick(ms = 15) {
  await new Promise(resolve => setTimeout(resolve, ms))
}

test('presenceColor picks deterministic palette colors and validates hex colors strictly', () => {
  const a = pickPeerColor('alice@example.com')
  const b = pickPeerColor('alice@example.com')
  assert.equal(a, b)
  assert.ok(PRESENCE_PALETTE.includes(a))
  assert.equal(pickPeerColor(''), PRESENCE_PALETTE[0])
  assert.equal(sanitizePeerColor(' #2563EB ', 'bob'), '#2563EB')
  assert.equal(sanitizePeerColor('#ffffff', 'alice@example.com'), a)
  assert.equal(sanitizePeerColor('red; background:url(x)', 'alice@example.com'), a)
})

test('createResourcePresenceCore filters selfActor tabs, dedupes viewers, hides when alone, and handles hide/resume', async () => {
  let activeSSE = makeSSEStream()
  const streamBodies = []
  const postCalls = []

  const mockFetch = async (url, init) => {
    const parsed = init?.body ? JSON.parse(String(init.body)) : null
    if (url.endsWith('/presence-stream')) {
      streamBodies.push(parsed)
      activeSSE = makeSSEStream()
      return new Response(activeSSE.stream, {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    }
    postCalls.push({ url, body: parsed, keepalive: init?.keepalive })
    return new Response(JSON.stringify({ result: { ok: true } }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }

  let desired = { sheetId: 'sheet-1', range: 'A1' }
  const core = createResourcePresenceCore(
    {
      fetch: mockFetch,
      getStreamUrl: () => '/workbooks/budget/presence-stream',
      getUpdateUrl: () => '/workbooks/budget/presence',
      getSelfUser: () => ({ email: 'alice@example.com' }),
      getInitialFocus: () => desired,
      parseFocus: (raw) => {
        if (!raw || typeof raw !== 'object') return null
        return {
          sheetId: typeof raw.sheetId === 'string' ? raw.sheetId : undefined,
          range: typeof raw.range === 'string' ? raw.range : undefined,
        }
      },
      formatLocation: (focus) => (focus?.range ? `${focus.sheetId}:${focus.range}` : undefined),
      debounceMs: 25,
    },
    () => {},
  )

  core.connect('/workbooks/budget/presence-stream', '/workbooks/budget/presence')
  await tick()
  assert.equal(streamBodies.length, 1)

  activeSSE.push('snapshot', {
    resourceUid: 'wb-1',
    selfActor: 'alice@example.com',
    peers: [
      { peerId: core.localPeerId, actor: 'alice@example.com', displayName: 'Alice', focus: desired, updatedAt: '2026-12-16T00:00:01Z' },
      { peerId: 'alice-second-tab', actor: 'alice@example.com', displayName: 'Alice', focus: { sheetId: 'sheet-2', range: 'B2' }, updatedAt: '2026-12-16T00:00:02Z' },
      { peerId: 'bob-tab-1', actor: 'bob@example.com', displayName: 'Bob', focus: { sheetId: 'sheet-1', range: 'C3' }, updatedAt: '2026-12-16T00:00:01Z' },
      { peerId: 'bob-tab-2', actor: 'bob@example.com', displayName: 'Bob', focus: { sheetId: 'sheet-2', range: 'D4' }, updatedAt: '2026-12-16T00:00:03Z' },
    ],
  })
  await tick()

  assert.equal(core.getSelfActor(), 'alice@example.com')
  assert.equal(core.getRemotePeers().length, 2)
  const viewers = core.getViewers()
  assert.equal(viewers.length, 2)
  assert.equal(viewers[0].isSelf, true)
  assert.equal(viewers[0].name, 'You')
  assert.equal(viewers[1].name, 'Bob')
  assert.equal(viewers[1].location, 'sheet-2:D4')
  assert.equal(viewers[1].jumpable, true)

  activeSSE.push('presence', { action: 'remove', peerId: 'bob-tab-1' })
  await tick()
  assert.equal(core.getViewers().length, 2)
  activeSSE.push('presence', { action: 'remove', peerId: 'bob-tab-2' })
  await tick()
  assert.equal(core.getViewers().length, 0)

  activeSSE.push('presence', {
    action: 'upsert',
    peerId: 'carol-tab-1',
    peer: {
      peerId: 'carol-tab-1',
      actor: 'carol@example.com',
      displayName: 'Carol',
      focus: { sheetId: 'sheet-1', range: 'E5' },
      updatedAt: '2026-12-16T00:00:04Z',
    },
  })
  await tick()
  assert.equal(core.getViewers().length, 2)
  assert.equal(core.getViewers()[1].name, 'Carol')

  desired = { sheetId: 'sheet-1', range: 'F6' }
  core.pushFocus({ sheetId: 'sheet-1', range: 'F6' })
  core.pushFocus({ sheetId: 'sheet-1', range: 'F6' })
  await tick(45)
  assert.equal(postCalls.length, 1)
  assert.deepEqual(postCalls[0].body, {
    input: {
      peerId: core.localPeerId,
      color: pickPeerColor('alice@example.com'),
      focus: { sheetId: 'sheet-1', range: 'F6' },
    },
  })

  core.setVisible(false)
  await tick()
  assert.equal(postCalls.length, 2)
  assert.deepEqual(postCalls[1].body, {
    input: {
      peerId: core.localPeerId,
      remove: true,
    },
  })
  assert.equal(core.getViewers().length, 0)

  core.setVisible(true)
  await tick()
  assert.equal(streamBodies.length, 2)
  assert.deepEqual(streamBodies[1], {
    input: {
      peerId: core.localPeerId,
      color: pickPeerColor('alice@example.com'),
      focus: { sheetId: 'sheet-1', range: 'F6' },
    },
  })

  core.close()
  await tick()
  activeSSE.close()
})

test('useResourcePresence reconciles startup focus and updates metadata and display names reactively', async () => {
  let activeSSE = makeSSEStream()
  const posts = []
  const mockFetch = async (url, init) => {
    const parsed = init?.body ? JSON.parse(String(init.body)) : null
    if (url.endsWith('/presence-stream')) {
      activeSSE = makeSSEStream()
      return new Response(activeSSE.stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    posts.push(parsed)
    return new Response(JSON.stringify({ result: { ok: true } }), { status: 200 })
  }

  const sheets = ref([])
  const directory = ref({})
  const scope = effectScope()
  const presence = scope.run(() =>
    useResourcePresence({
      fetch: mockFetch,
      resourceKey: () => 'wb-budget',
      getStreamUrl: () => '/workbooks/budget/presence-stream',
      getUpdateUrl: () => '/workbooks/budget/presence',
      getSelfUser: () => ({ email: 'admin@example.com' }),
      formatLocation: (focus) => {
        const sh = sheets.value.find(s => s.id === focus?.sheetId)?.name
        return sh && focus?.range ? `${sh} · ${focus.range}` : focus?.range
      },
      isJumpable: (focus) => Boolean(focus?.sheetId && sheets.value.some(s => s.id === focus.sheetId)),
      resolveDisplayName: (actor, fallback) => directory.value[actor] || fallback,
    }),
  )

  presence.pushFocus({ sheetId: 's-1', range: 'A1' })
  activeSSE.push('snapshot', {
    resourceUid: 'wb-1',
    selfActor: 'railgrid:admin@example.com',
    peers: [
      { peerId: presence.localPeerId, actor: 'railgrid:admin@example.com', updatedAt: '2026-12-16T00:00:00Z' },
      { peerId: 'bob-tab', actor: 'railgrid:bob@example.com', displayName: 'railgrid:bob@example.com', focus: { sheetId: 's-2', range: 'C4:D5' }, updatedAt: '2026-12-16T00:00:01Z' },
    ],
  })
  await tick()

  assert.equal(posts.length, 1)
  assert.deepEqual(posts[0].input.focus, { sheetId: 's-1', range: 'A1' })
  assert.equal(presence.viewers.value[1].name, 'bob')
  assert.equal(presence.viewers.value[1].location, 'C4:D5')
  assert.equal(presence.viewers.value[1].jumpable, false)

  sheets.value = [{ id: 's-1', name: 'Sheet1' }, { id: 's-2', name: 'Sheet2' }]
  directory.value = { 'railgrid:bob@example.com': 'Bob Builder' }
  assert.equal(presence.viewers.value[1].name, 'Bob Builder')
  assert.equal(presence.viewers.value[1].location, 'Sheet2 · C4:D5')
  assert.equal(presence.viewers.value[1].jumpable, true)

  scope.stop()
  activeSSE.close()
})

test('extraPayload enriches stream, focus update, and leave payloads and serverTime sets clock offset', async () => {
  let activeSSE = makeSSEStream()
  const streamBodies = []
  const postBodies = []

  const mockFetch = async (url, init) => {
    const parsed = init?.body ? JSON.parse(String(init.body)) : null
    if (url.endsWith('/stream')) {
      streamBodies.push(parsed)
      activeSSE = makeSSEStream()
      return new Response(activeSSE.stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    postBodies.push(parsed)
    return new Response(JSON.stringify({ ok: true }), { status: 200 })
  }

  const core = createResourcePresenceCore(
    {
      fetch: mockFetch,
      getStreamUrl: () => '/agents/presence/stream',
      getUpdateUrl: () => '/agents/presence/update',
      getSelfUser: () => ({ email: 'alice@example.com' }),
      extraPayload: () => ({ sessionID: 'sess-42' }),
      debounceMs: 10,
    },
    () => {},
  )

  core.connect('/agents/presence/stream', '/agents/presence/update')
  await tick()

  assert.equal(streamBodies.length, 1)
  assert.deepEqual(streamBodies[0], {
    input: {
      sessionID: 'sess-42',
      peerId: core.localPeerId,
      color: pickPeerColor('alice@example.com'),
    },
  })

  const serverTime = new Date(Date.now() + 30_000).toISOString()
  activeSSE.push('snapshot', {
    selfActor: 'alice@example.com',
    serverTime,
    peers: [{ peerId: core.localPeerId, actor: 'alice@example.com', color: pickPeerColor('alice@example.com') }],
  })
  await tick()
  assert.ok(core.getServerClockOffsetMs() > 25_000 && core.getServerClockOffsetMs() < 35_000)

  core.pushFocus({ tab: 'chat' })
  await tick(25)
  assert.equal(postBodies.length, 1)
  assert.deepEqual(postBodies[0], {
    input: {
      sessionID: 'sess-42',
      peerId: core.localPeerId,
      color: pickPeerColor('alice@example.com'),
      focus: { tab: 'chat' },
    },
  })

  core.leave(true)
  await tick()
  assert.equal(postBodies.length, 2)
  assert.deepEqual(postBodies[1], {
    input: {
      sessionID: 'sess-42',
      peerId: core.localPeerId,
      remove: true,
    },
  })

  core.close()
  activeSSE.close()
})

test('formatPeerDisplayName, buildRemoteViewers resolveDisplayName, dedupeRemotePeersByActor, and openSSEStream close guard', async () => {
  assert.equal(formatPeerDisplayName('Bob Example', 'railgrid:bob@example.com', 'p1'), 'Bob Example')
  assert.equal(formatPeerDisplayName('railgrid:bob@example.com', 'railgrid:bob@example.com', 'p1'), 'bob')
  assert.equal(formatPeerDisplayName(undefined, 'alice@example.com', 'p2'), 'alice')

  const enriched = buildRemoteViewers(
    [
      { peerId: 'p1', actor: 'railgrid:z@example.com', displayName: 'z', color: '#2563eb', focus: null, updatedAt: '' },
      { peerId: 'p2', actor: 'railgrid:a@example.com', displayName: 'a', color: '#7c3aed', focus: null, updatedAt: '' },
    ],
    undefined,
    undefined,
    (actor, fallback) => (actor === 'railgrid:z@example.com' ? 'Aaron Zebra' : actor === 'railgrid:a@example.com' ? '   ' : fallback),
  )
  assert.deepEqual(enriched.map(v => v.name), ['a', 'Aaron Zebra'])

  const deduped = dedupeRemotePeersByActor([
    {
      peerId: 'bob-tab-1',
      actor: 'bob@example.com',
      displayName: 'Bob',
      color: '#2563eb',
      focus: { sheetId: 'sheet-1', range: 'B2' },
      updatedAt: '2026-12-16T00:00:01Z',
    },
    {
      peerId: 'bob-tab-2',
      actor: 'bob@example.com',
      displayName: 'Bob',
      color: '#2563eb',
      focus: null,
      updatedAt: '2026-12-16T00:00:09Z',
    },
  ])
  assert.equal(deduped.length, 1)
  assert.equal(deduped[0].peerId, 'bob-tab-1')

  const states = []
  let resolveFetch
  const pendingFetch = () => new Promise(resolve => { resolveFetch = resolve })
  const handle = openSSEStream({
    fetch: pendingFetch,
    url: '/presence-stream',
    body: () => ({}),
    onEvent: () => {},
    onStateChange: s => states.push(s),
    onError: () => {
      assert.fail('onError must not fire after close()')
    },
  })
  handle.close()
  resolveFetch(new Response('{"error":{"code":"denied","message":"denied"}}', { status: 403 }))
  await tick()
  assert.deepEqual(states, ['connecting'])
})

test('useResourcePresence stops POSTing after permanent 4xx onError and defers pre-snapshot pushFocus', async () => {
  const posts = []
  let activeSSE = makeSSEStream()
  let fail403 = false
  const core = createResourcePresenceCore(
    {
      fetch: async (url, init) => {
        if (url.endsWith('/stream')) {
          if (fail403) {
            return new Response('{"error":{"code":"forbidden","message":"forbidden"}}', { status: 403 })
          }
          activeSSE = makeSSEStream()
          return new Response(activeSSE.stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
        }
        posts.push(JSON.parse(String(init?.body || '{}')))
        return new Response('{"ok":true}', { status: 200 })
      },
      getStreamUrl: () => '/stream',
      getUpdateUrl: () => '/presence',
      getSelfUser: () => ({ email: 'alice@example.com' }),
      debounceMs: 0,
    },
    () => {},
  )

  // Pre-snapshot pushFocus must NOT POST before snapshot arrives.
  core.connect('/stream', '/presence')
  core.pushFocus({ typing: true })
  await tick(20)
  assert.equal(posts.length, 0)

  // Once snapshot arrives (with null focus), deferred desiredFocus reconciles.
  activeSSE.push('snapshot', {
    selfActor: 'alice@example.com',
    peers: [{ peerId: core.localPeerId, actor: 'alice@example.com', color: pickPeerColor('alice@example.com') }],
  })
  await tick(20)
  assert.equal(posts.length, 1)
  assert.deepEqual(posts[0].input.focus, { typing: true })

  // When server strips extra fields (e.g. `at`) and echoes normalized focus in snapshot,
  // no redundant POST /presence fires immediately after snapshot.
  posts.length = 0
  const normCore = createResourcePresenceCore(
    {
      fetch: async (url, init) => {
        if (url.endsWith('/stream')) {
          activeSSE = makeSSEStream()
          return new Response(activeSSE.stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
        }
        posts.push(JSON.parse(String(init?.body || '{}')))
        return new Response('{"ok":true}', { status: 200 })
      },
      getStreamUrl: () => '/stream',
      getUpdateUrl: () => '/presence',
      getSelfUser: () => ({ email: 'alice@example.com' }),
      parseFocus: (raw) => (raw && typeof raw === 'object' && raw.typing === true ? { typing: true } : null),
      debounceMs: 0,
    },
    () => {},
  )
  normCore.connect('/stream', '/presence')
  normCore.pushFocus({ typing: true, at: 12345 })
  await tick(20)
  activeSSE.push('snapshot', {
    selfActor: 'alice@example.com',
    peers: [{ peerId: normCore.localPeerId, actor: 'alice@example.com', color: pickPeerColor('alice@example.com'), focus: { typing: true } }],
  })
  await tick(20)
  assert.equal(posts.length, 0)
  normCore.close()
  activeSSE.close()

  // Switch to a resource returning non-retryable 403: subsequent pushFocus and leave must NOT POST.
  posts.length = 0
  fail403 = true
  core.connect('/stream', '/presence')
  await tick(20)
  assert.equal(core.getState(), 'unavailable')
  core.pushFocus({ typing: true })
  core.leave(true)
  await tick(20)
  assert.equal(posts.length, 0)
  core.close()
  activeSSE.close()
})

test('openSSEStream handles 4xx terminal errors, retryable/5xx reconnects, reconnectNow, and multi-line data', async () => {
  // 1. Non-retryable 4xx fires onError once and never retries.
  let calls404 = 0
  const errors404 = []
  const h404 = openSSEStream({
    fetch: async () => {
      calls404 += 1
      return new Response('{"error":{"code":"not_found","message":"missing"}}', { status: 404 })
    },
    url: '/stream',
    body: () => ({}),
    onEvent: () => {},
    onError: err => errors404.push(err),
  })
  await tick(30)
  assert.equal(calls404, 1)
  assert.equal(errors404.length, 1)
  assert.equal(errors404[0].status, 404)
  assert.equal(errors404[0].retryable, false)
  h404.close()

  // 2. 4xx with retryable:true schedules reconnect; multi-line data is forwarded and empty data skipped.
  let attempt = 0
  const received = []
  const states = []
  let active = makeSSEStream()
  const hRetry = openSSEStream({
    fetch: async () => {
      attempt += 1
      if (attempt === 1) {
        return new Response('{"error":{"code":"busy","message":"retry me","retryable":true}}', { status: 429 })
      }
      active = makeSSEStream()
      return new Response(active.stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    },
    url: '/stream',
    body: () => ({}),
    onStateChange: s => states.push(s),
    onEvent: (ev, data) => received.push({ ev, data }),
  })
  await tick(20)
  assert.equal(attempt, 1)
  assert.ok(states.includes('reconnecting'))

  // reconnectNow connects immediately without waiting for backoff timer.
  hRetry.reconnectNow()
  await tick(20)
  assert.equal(attempt, 2)
  active.push('presence', { ok: true })
  await tick(20)
  assert.equal(received.length, 1)
  assert.equal(received[0].ev, 'presence')
  hRetry.close()
  active.close()

  const dedupedNano = dedupeRemotePeersByActor([
    { peerId: 'bob-tab-1', actor: 'bob@example.com', displayName: 'Bob', color: '#2563eb', focus: { typing: true }, updatedAt: '2026-12-30T21:00:00Z' },
    { peerId: 'bob-tab-2', actor: 'bob@example.com', displayName: 'Bob', color: '#2563eb', focus: { typing: true }, updatedAt: '2026-12-30T21:00:00.5Z' },
  ])
  assert.equal(dedupedNano.length, 1)
  assert.equal(dedupedNano[0].peerId, 'bob-tab-2')

  // Multi-line data framing via raw stream + skipping empty-data event.
  const rawEvents = []
  const multiStream = new ReadableStream({
    start(c) {
      c.enqueue(new TextEncoder().encode('event: empty\n\nevent: note\ndata: line1\ndata: line2\n\n'))
      c.close()
    },
  })
  const hMulti = openSSEStream({
    fetch: async () => new Response(multiStream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } }),
    url: '/stream',
    body: () => ({}),
    onEvent: (ev, data) => rawEvents.push({ ev, data }),
  })
  await tick(20)
  assert.deepEqual(rawEvents, [{ ev: 'note', data: 'line1\nline2' }])
  hMulti.close()

  // Empty immediate-EOF 200 responses must keep backing off (NOT reset retryAttempt to 0).
  let emptyAttempts = 0
  const hEmpty = openSSEStream({
    fetch: async () => {
      emptyAttempts += 1
      return new Response(new ReadableStream({ start(c) { c.close() } }), {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    },
    url: '/stream',
    body: () => ({}),
    onEvent: () => {},
  })
  await tick(1200)
  hEmpty.close()
  assert.ok(emptyAttempts <= 2, `expected backoff to throttle empty-EOF 200 streams, got ${emptyAttempts} attempts`)

  // Comment-only : ping keepalive streams MUST reset retryAttempt so healthy idle
  // disconnects reconnect at base delay rather than staying stuck at 15s backoff.
  let pingAttempts = 0
  const hPing = openSSEStream({
    fetch: async () => {
      pingAttempts += 1
      return new Response(new ReadableStream({
        start(c) {
          c.enqueue(new TextEncoder().encode(': ping\n\n'))
          c.close()
        },
      }), {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    },
    url: '/stream',
    body: () => ({}),
    onEvent: () => {},
  })
  await tick(1800)
  hPing.close()
  assert.ok(pingAttempts >= 3, `expected : ping activity to reset backoff, got ${pingAttempts} attempts`)

  // Non-SSE HTTP 200 (e.g. SSO HTML fallback) must NOT emit 'connected' and must back off.
  let htmlAttempts = 0
  const htmlStates = []
  const hHtml = openSSEStream({
    fetch: async () => {
      htmlAttempts += 1
      return new Response('<!doctype html><html><body>Login</body></html>', {
        status: 200,
        headers: { 'Content-Type': 'text/html' },
      })
    },
    url: '/stream',
    body: () => ({}),
    onStateChange: s => htmlStates.push(s),
    onEvent: () => {},
  })
  await tick(1200)
  hHtml.close()
  assert.equal(htmlStates.includes('connected'), false)
  assert.ok(htmlAttempts <= 2, `expected backoff on non-SSE 200 HTML response, got ${htmlAttempts} attempts`)

  // HTTP 200 text/event-stream containing only non-SSE garbage must NOT reset backoff or emit events.
  let garbageAttempts = 0
  const garbageEvents = []
  const hGarbage = openSSEStream({
    fetch: async () => {
      garbageAttempts += 1
      return new Response(new ReadableStream({
        start(c) {
          c.enqueue(new TextEncoder().encode('<html>not-an-sse-field</html>\n\ntrailing-garbage'))
          c.close()
        },
      }), {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    },
    url: '/stream',
    body: () => ({}),
    onEvent: (ev, data) => garbageEvents.push({ ev, data }),
  })
  await tick(1200)
  hGarbage.close()
  assert.deepEqual(garbageEvents, [])
  assert.ok(garbageAttempts <= 2, `expected backoff on non-SSE garbage stream, got ${garbageAttempts} attempts`)
})

test('createResourcePresenceCore reconciles selfActor color drift and clears focus on resource switch', async () => {
  let activeSSE = makeSSEStream()
  const streamBodies = []
  const posts = []

  const mockFetch = async (url, init) => {
    const parsed = init?.body ? JSON.parse(String(init.body)) : null
    if (url.endsWith('/presence-stream')) {
      streamBodies.push(parsed)
      activeSSE = makeSSEStream()
      return new Response(activeSSE.stream, {
        status: 200,
        headers: { 'Content-Type': 'text/event-stream' },
      })
    }
    posts.push({ url, body: parsed })
    return new Response(JSON.stringify({ result: { ok: true } }), { status: 200 })
  }

  let initialFocus = { sheetId: 's-1', range: 'A1' }
  const core = createResourcePresenceCore(
    {
      fetch: mockFetch,
      getStreamUrl: () => '/workbooks/wb-a/presence-stream',
      getUpdateUrl: () => '/workbooks/wb-a/presence',
      getSelfUser: () => ({ email: 'admin@example.com' }),
      getInitialFocus: () => initialFocus,
    },
    () => {},
  )

  core.connect('/workbooks/wb-a/presence-stream', '/workbooks/wb-a/presence')
  await tick()

  core.pushFocus(null)
  activeSSE.push('snapshot', {
    resourceUid: 'wb-a',
    selfActor: 'railgrid:admin@example.com',
    peers: [
      {
        peerId: core.localPeerId,
        actor: 'railgrid:admin@example.com',
        color: pickPeerColor('admin@example.com'),
        focus: { sheetId: 's-1', range: 'A1' },
        updatedAt: '2026-12-16T00:00:00Z',
      },
    ],
  })
  await tick()

  assert.equal(posts.length, 1)
  assert.deepEqual(posts[0].body, {
    input: {
      peerId: core.localPeerId,
      color: pickPeerColor('admin@example.com'),
      focus: {},
    },
  })

  core.pushFocus({ sheetId: 's-2', range: 'Z9' })
  await tick()
  initialFocus = null
  core.connect('/workbooks/wb-b/presence-stream', '/workbooks/wb-b/presence')
  await tick()

  assert.equal(streamBodies[1].input.focus, undefined)

  core.close()
  activeSSE.close()
})

test('createResourcePresenceCore resets focus and sends remove with previous extraPayload on same-URL session switch and close', async () => {
  let activeSSE = makeSSEStream()
  const streamBodies = []
  const posts = []

  const mockFetch = async (url, init) => {
    const parsed = init?.body ? JSON.parse(String(init.body)) : null
    if (url.endsWith('/presence-stream')) {
      streamBodies.push(parsed)
      activeSSE = makeSSEStream()
      return new Response(activeSSE.stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    posts.push(parsed)
    return new Response(JSON.stringify({ ok: true }), { status: 200 })
  }

  let sessionID = 'session-A'
  const core = createResourcePresenceCore(
    {
      fetch: mockFetch,
      getStreamUrl: () => '/agents/coder/presence-stream',
      getUpdateUrl: () => '/agents/coder/presence',
      getSelfUser: () => ({ email: 'alice@example.com' }),
      extraPayload: () => ({ sessionID }),
      debounceMs: 10,
    },
    () => {},
  )

  core.connect('/agents/coder/presence-stream', '/agents/coder/presence')
  await tick()
  activeSSE.push('snapshot', {
    selfActor: 'alice@example.com',
    peers: [{ peerId: core.localPeerId, actor: 'alice@example.com', color: pickPeerColor('alice@example.com') }],
  })
  await tick()

  // User types in session A.
  core.pushFocus({ typing: true })
  await tick(25)
  assert.equal(posts.length, 1)
  assert.deepEqual(posts[0], {
    input: {
      sessionID: 'session-A',
      peerId: core.localPeerId,
      color: pickPeerColor('alice@example.com'),
      focus: { typing: true },
    },
  })

  // Switch to session B on the exact same agent URLs:
  // 1) Must send remove: true for session-A (NOT session-B).
  // 2) Must NOT leak { typing: true } into session-B's opening stream.
  sessionID = 'session-B'
  core.connect('/agents/coder/presence-stream', '/agents/coder/presence')
  await tick()
  assert.equal(posts.length, 2)
  assert.deepEqual(posts[1], {
    input: {
      sessionID: 'session-A',
      peerId: core.localPeerId,
      remove: true,
    },
  })
  assert.equal(streamBodies.length, 2)
  assert.equal(streamBodies[1].input.sessionID, 'session-B')
  assert.equal(streamBodies[1].input.focus, undefined)

  // Now reactive sessionID empties (e.g. switched to private/new chat) before close():
  // close() must still send remove: true with snapshotted session-B (NOT '').
  sessionID = ''
  core.close()
  await tick()
  assert.equal(posts.length, 3)
  assert.deepEqual(posts[2], {
    input: {
      sessionID: 'session-B',
      peerId: core.localPeerId,
      remove: true,
    },
  })

  activeSSE.close()
})

test('normalizeActorKey prevents self-echo across casing/railgrid prefix, avoids redundant open POST, and clears stale peers on unavailable/bfcache', async () => {
  assert.equal(normalizeActorKey('  Railgrid:Alice@Example.COM '), 'alice@example.com')
  assert.equal(normalizeActorKey('system:agent'), 'system:agent')

  let activeSSE = makeSSEStream()
  const streamBodies = []
  const posts = []
  const mockFetch = async (url, init) => {
    const parsed = init?.body ? JSON.parse(String(init.body)) : null
    if (url.endsWith('/presence-stream')) {
      streamBodies.push(parsed)
      activeSSE = makeSSEStream()
      return new Response(activeSSE.stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
    }
    posts.push(parsed)
    return new Response(JSON.stringify({ ok: true }), { status: 200 })
  }

  const core = createResourcePresenceCore(
    {
      fetch: mockFetch,
      getStreamUrl: () => '/agents/coder/presence-stream',
      getUpdateUrl: () => '/agents/coder/presence',
      getSelfUser: () => ({ id: 'uid-1', email: 'Alice@Example.com', rbacIdentity: 'railgrid:Alice@Example.com' }),
    },
    () => {},
  )

  core.connect('/agents/coder/presence-stream', '/agents/coder/presence')
  await tick()
  assert.equal(core.getSelfSeed(), 'alice@example.com')

  activeSSE.push('snapshot', {
    selfActor: 'railgrid:alice@example.com',
    peers: [
      { peerId: core.localPeerId, actor: 'railgrid:alice@example.com', color: pickPeerColor('alice@example.com'), updatedAt: new Date().toISOString() },
      { peerId: 'alice-tab-2', actor: 'ALICE@EXAMPLE.COM', displayName: 'Alice', focus: { typing: true }, updatedAt: new Date().toISOString() },
      { peerId: 'bob-tab-1', actor: 'railgrid:Bob@Example.com', displayName: 'Bob', focus: null, updatedAt: '2026-12-30T18:00:01Z' },
      { peerId: 'bob-tab-2', actor: 'bob@example.com', displayName: 'Bob', focus: { typing: true }, updatedAt: '2026-12-30T18:00:02Z' },
    ],
  })
  await tick()

  // No redundant POST /presence when snapshot returns prefixed/lowercased selfActor.
  assert.equal(posts.length, 0)
  // Self second tab filtered out; Bob deduped case-insensitively and across railgrid: prefix.
  const remotes = core.getRemotePeers()
  assert.equal(remotes.length, 2)
  const dedupedRemotes = dedupeRemotePeersByActor(remotes)
  assert.equal(dedupedRemotes.length, 1)
  assert.equal(dedupedRemotes[0].peerId, 'bob-tab-2')
  assert.equal(core.getRemoteViewers().length, 1)

  // Live delta marks peer.isLive = true.
  activeSSE.push('presence', {
    action: 'upsert',
    peerId: 'carol-1',
    peer: { peerId: 'carol-1', actor: 'carol@example.com', displayName: 'Carol', focus: { typing: true }, updatedAt: new Date().toISOString() },
  })
  await tick()
  assert.equal(core.getRemotePeers().find(p => p.peerId === 'carol-1')?.isLive, true)

  // Closing the SSE stream transitions state to unavailable and clears stale peers.
  activeSSE.close()
  await tick(30)
  assert.equal(core.getState(), 'unavailable')
  assert.equal(core.getRemotePeers().length, 0)

  // bfcache leave(true) followed by setVisible(true) reconnects the stream.
  const streamsBefore = streamBodies.length
  core.leave(true)
  await tick()
  core.setVisible(true)
  await tick()
  assert.equal(streamBodies.length, streamsBefore + 1)

  core.close()
  activeSSE.close()
})

function mountPresenceStack(propOverrides = {}) {
  const script = presenceStackSrc.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)?.[1] ?? ''
  const stripped = script
    .replace(/^import[\s\S]*?from ['"][^'"]+['"];?$/gm, '')
    .replace(/^export\s+/gm, '')
  const runnable = transpile(stripped)
  const props = {
    viewers: [],
    state: 'ready',
    maxVisible: 3,
    label: 'Active viewers',
    compact: false,
    heading: undefined,
    hideWhenEmpty: false,
    touchTarget: false,
    ...propOverrides,
  }
  const open = ref(false)
  const triggerRef = ref(null)
  const panelRef = ref(null)
  const panelStyle = ref({})
  const emitted = []
  let seq = 0
  const api = new Function(
    'computed', 'nextTick', 'onBeforeUnmount', 'onMounted', 'ref', 'useId', 'watch',
    'LoaderCircle', 'UsersRound',
    'resolveModalPanelClasses', 'useInjectedModalPanelClass',
    'useAnchoredPopover', 'usePopupHosting',
    'withDefaults', 'defineProps', 'defineEmits',
    `${runnable}
    return { open, isHidden, headingText, accessibleLabel, visibleViewers, overflowCount, viewerInitials, triggerText, portalTheme, popoverClasses, onSelectViewer, toggle, close }`,
  )(
    computed, nextTick, () => {}, () => {}, ref, () => `id-${++seq}`, watch,
    {}, {},
    (injected) => injected ?? [], () => ['railgrid-addon-agents'],
    () => ({
      open,
      triggerRef,
      panelRef,
      panelStyle,
      toggle: () => { open.value = !open.value },
      close: () => { open.value = false },
      updatePosition: () => {},
    }),
    () => ({ host: ref('body'), modalPopover: ref(false), reset: () => {}, promote: () => true }),
    () => props,
    () => props,
    () => (event, payload) => emitted.push({ event, payload }),
  )
  return { api, emitted, props }
}

test('PresenceStack preserves worksuite props and supports heading, hideWhenEmpty, touchTarget, and compact circles', async () => {
  const viewers = [
    { id: '1', name: 'Alice Admin', color: '#2563eb' },
    { id: '2', name: 'Bob', color: '#7c3aed', location: 'Sheet1 · A1', jumpable: true },
    { id: '3', name: 'Carol Chen', color: '#047857' },
    { id: '4', name: 'Dan', color: '#b45309' },
  ]
  const full = mountPresenceStack({ viewers, maxVisible: 3, heading: '  Also viewing  ' })
  assert.equal(full.api.isHidden.value, false)
  assert.equal(full.api.headingText.value, 'Also viewing')
  assert.equal(full.api.visibleViewers.value.length, 3)
  assert.equal(full.api.overflowCount.value, 1)
  assert.equal(full.api.viewerInitials(viewers[0]), 'AA')
  assert.equal(full.api.viewerInitials(viewers[1]), 'BO')
  assert.equal(full.api.triggerText.value, 'Viewing (4)')
  assert.deepEqual(full.api.popoverClasses.value, ['railgrid-addon-agents'])

  full.api.onSelectViewer(viewers[1])
  assert.deepEqual(full.emitted, [{ event: 'select', payload: viewers[1] }])

  const hidden = mountPresenceStack({ viewers: [], hideWhenEmpty: true })
  assert.equal(hidden.api.isHidden.value, true)

  const shownWhenEmpty = mountPresenceStack({ viewers: [], hideWhenEmpty: false })
  assert.equal(shownWhenEmpty.api.isHidden.value, false)

  const compactCount = mountPresenceStack({ viewers, compact: true, heading: 'Also viewing' })
  assert.equal(compactCount.api.accessibleLabel.value, 'Also viewing (4)')

  // Verify template contract: relative imports, teleport theme/scope inheritance, quiet heading, blank idle rows.
  assert.doesNotMatch(presenceStackSrc, /<style\b/i)
  assert.doesNotMatch(presenceStackSrc, /from ['"]@\//)
  assert.match(presenceStackSrc, /v-if="!isHidden"/)
  assert.match(presenceStackSrc, /'k-presence--touch':\s*touchTarget/)
  assert.match(presenceStackSrc, /'k-presence__trigger--compact':\s*compact/)
  assert.match(presenceStackSrc, /<span v-if="!compact">\{\{ triggerText \}\}<\/span>/)
  assert.match(presenceStackSrc, /:aria-label="accessibleLabel"/)
  assert.match(presenceStackSrc, /tabindex="-1"/)
  assert.match(presenceStackSrc, /document\.addEventListener\('keydown',\s*onKeydown,\s*true\)/)
  assert.match(presenceStackSrc, /:data-theme="portalTheme"/)
  assert.match(presenceStackSrc, /v-if="headingText" class="k-presence__heading"/)
  assert.match(presenceStackSrc, /v-if="viewer\.location" class="k-presence__meta"/)
  assert.match(presenceStackSrc, /v-if="viewer\.isSelf && viewer\.name\.trim\(\)\.toLowerCase\(\) !== 'you'"/)

  // Verify shared railgrid-ui.css recipes for both host console and custom-element add-ons.
  assert.match(uiCSS, /\.k-popover\s*\{[\s\S]*?box-sizing:\s*border-box;[\s\S]*?overflow-y:\s*auto;/)
  assert.match(uiCSS, /html\.light \.k-popover:not\(\[data-theme="dark"\]\),\s*\.k-popover\[data-theme="light"\][\s\S]*?--color-surface-raised:\s*#ffffff;/)
  assert.match(uiCSS, /\.k-popover\[data-theme="dark"\][\s\S]*?--color-surface-raised:\s*#111320;/)
  assert.doesNotMatch(uiCSS.slice(uiCSS.indexOf('/* ── Presence Stack')), /any-pointer:\s*coarse/)
  assert.match(uiCSS, /@media \(pointer: coarse\) \{\s*\.k-presence__trigger/)
  assert.match(uiCSS, /\.k-presence__avatar\s*\{[\s\S]*?width:\s*22px;[\s\S]*?height:\s*22px;[\s\S]*?border:\s*2px solid var\(--color-surface-raised/)
  assert.match(uiCSS, /\.k-presence__avatar \+ \.k-presence__avatar,\s*\.k-presence__avatar \+ \.k-presence__overflow\s*\{\s*margin-inline-start:\s*-6px;/)
  assert.match(uiCSS, /\.k-presence__overflow\s*\{[\s\S]*?min-inline-size:\s*22px;[\s\S]*?block-size:\s*22px;[\s\S]*?border-radius:\s*9999px;/)
  assert.match(uiCSS, /\.k-presence__popover\s*\{\s*inline-size:\s*240px;/)
  assert.match(uiCSS, /\.k-presence__heading\s*\{[\s\S]*?font-size:\s*11px;/)
  assert.match(uiCSS, /\.k-presence__dot\s*\{[\s\S]*?width:\s*8px;[\s\S]*?height:\s*8px;/)
  assert.match(uiCSS, /\.k-presence--touch \.k-presence__trigger\s*\{[\s\S]*?min-inline-size:\s*44px;[\s\S]*?min-block-size:\s*44px;/)
  assert.doesNotMatch(uiCSS.slice(uiCSS.indexOf('/* ── Presence Stack')), /box-shadow:.*glow|filter:/)
})

test('setVisible(false) sends keepalive:true leave so visibilitychange before pagehide survives unload', async () => {
  let activeSSE = makeSSEStream()
  const posts = []
  const core = createResourcePresenceCore(
    {
      fetch: async (url, init) => {
        if (url.endsWith('/stream')) {
          activeSSE = makeSSEStream()
          return new Response(activeSSE.stream, { status: 200, headers: { 'Content-Type': 'text/event-stream' } })
        }
        posts.push({ body: JSON.parse(String(init?.body || '{}')), keepalive: Boolean(init?.keepalive) })
        return new Response('{"ok":true}', { status: 200 })
      },
      getStreamUrl: () => '/stream',
      getUpdateUrl: () => '/presence',
      getSelfUser: () => ({ email: 'alice@example.com' }),
    },
    () => {},
  )

  core.connect('/stream', '/presence')
  await tick(20)
  // Simulate tab close/navigation: visibilitychange(hidden) immediately followed by pagehide.
  core.setVisible(false)
  core.leave(true)
  await tick(20)

  assert.equal(posts.length, 1)
  assert.equal(posts[0].keepalive, true)
  assert.equal(posts[0].body.input.remove, true)
  core.close()
  activeSSE.close()
})
