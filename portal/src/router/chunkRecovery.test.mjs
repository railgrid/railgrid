import assert from 'node:assert/strict'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { createServer } from 'vite'

const vite = await createServer({
  appType: 'custom',
  cacheDir: join(tmpdir(), 'railgrid-vite-chunk-recovery'),
  configFile: false,
  optimizeDeps: { noDiscovery: true },
  root: new URL('../../', import.meta.url).pathname,
  resolve: { alias: { '@': new URL('../', import.meta.url).pathname } },
  server: { middlewareMode: true, hmr: false, ws: false },
})

const {
  CHUNK_RELOAD_STORAGE_KEY,
  CHUNK_RELOAD_WINDOW_MS,
  chunkRecoveryAttemptCount,
  isChunkLoadError,
  recoverFromChunkError,
  resetChunkRecoveryState,
} = await vite.ssrLoadModule('/src/router/chunkRecovery.ts')

test.after(() => vite.close())

function memoryStorage() {
  const map = new Map()
  return {
    getItem: key => map.get(key) ?? null,
    setItem: (key, value) => map.set(key, String(value)),
    removeItem: key => map.delete(key),
    clear: () => map.clear(),
  }
}

test('isChunkLoadError matches browser/bundler dynamic import errors and rejects ordinary errors', () => {
  assert.equal(isChunkLoadError(new TypeError('Failed to fetch dynamically imported module: https://app/assets/LoginPage.js')), true)
  assert.equal(isChunkLoadError(new Error('Importing a module script failed.')), true)
  assert.equal(isChunkLoadError(new Error('error loading dynamically imported module: /assets/x.js')), true)
  assert.equal(isChunkLoadError(new Error('Unable to preload CSS for /assets/x.css')), true)
  assert.equal(isChunkLoadError({ message: 'Loading chunk 42-abc failed.' }), true)
  assert.equal(isChunkLoadError(new Error('Network request failed')), false)
  assert.equal(isChunkLoadError(new Error('Session expired')), false)
  assert.equal(isChunkLoadError(null), false)
})

test('recoverFromChunkError uses assign/replace, guards reload loops per URL within window, and allows retry after window', () => {
  resetChunkRecoveryState()
  const storage = memoryStorage()
  const calls = []
  const location = {
    assign(url) { calls.push(['assign', url]) },
    replace(url) { calls.push(['replace', url]) },
  }
  let now = 1_000_000

  assert.equal(chunkRecoveryAttemptCount(), 0)
  assert.equal(recoverFromChunkError('/login?returnTo=/ws', { replace: true, storage, location, now: () => now }), true)
  assert.equal(chunkRecoveryAttemptCount(), 1)
  assert.deepEqual(calls, [['replace', '/login?returnTo=/ws']])
  assert.deepEqual(JSON.parse(storage.getItem(CHUNK_RELOAD_STORAGE_KEY)), { url: '/login?returnTo=/ws', at: now })

  // Duplicate attempt for the same URL within the window is suppressed, but counter still advances.
  now += CHUNK_RELOAD_WINDOW_MS - 1
  assert.equal(recoverFromChunkError('/login?returnTo=/ws', { replace: true, storage, location, now: () => now }), false)
  assert.equal(chunkRecoveryAttemptCount(), 2)
  assert.equal(calls.length, 1)

  // Different returnTo query under /login is also suppressed within the window.
  assert.equal(recoverFromChunkError('/login?returnTo=/other', { replace: true, storage, location, now: () => now }), false)
  assert.equal(chunkRecoveryAttemptCount(), 3)
  assert.equal(calls.length, 1)

  // Different non-login target URL is still allowed.
  assert.equal(recoverFromChunkError('/org-1/ws-1', { storage, location, now: () => now }), true)
  assert.equal(chunkRecoveryAttemptCount(), 4)
  assert.deepEqual(calls[1], ['assign', '/org-1/ws-1'])

  // Once the window expires, the URL can be recovered again.
  now += CHUNK_RELOAD_WINDOW_MS
  assert.equal(recoverFromChunkError('/org-1/ws-1', { storage, location, now: () => now }), true)
  assert.equal(chunkRecoveryAttemptCount(), 5)
  assert.deepEqual(calls[2], ['assign', '/org-1/ws-1'])

  // Missing location or empty URL safely returns false without bumping counter.
  assert.equal(recoverFromChunkError('', { storage, location, now: () => now }), false)
  assert.equal(recoverFromChunkError('/login', { storage, location: null, now: () => now }), false)
  assert.equal(chunkRecoveryAttemptCount(), 5)
})

test('recoverFromChunkError rejects unsafe URLs and does not write storage when nav method is missing', () => {
  resetChunkRecoveryState()
  const storage = memoryStorage()
  const location = {
    assign() {},
    replace() {},
  }

  for (const unsafe of ['//evil.com/login', '/\\evil.com', 'https://evil.com/login', '/login\r\nSet-Cookie: a=1', 'relative/path']) {
    assert.equal(recoverFromChunkError(unsafe, { storage, location }), false, unsafe)
  }
  assert.equal(storage.getItem(CHUNK_RELOAD_STORAGE_KEY), null)
  assert.equal(chunkRecoveryAttemptCount(), 0)

  // Missing assign/replace method must return false before touching storage.
  assert.equal(recoverFromChunkError('/login', { replace: true, storage, location: {} }), false)
  assert.equal(recoverFromChunkError('/login', { replace: false, storage, location: {} }), false)
  assert.equal(storage.getItem(CHUNK_RELOAD_STORAGE_KEY), null)
  assert.equal(chunkRecoveryAttemptCount(), 0)
})

test('recoverFromChunkError performs a real reload or strips hash for same-document fragment URLs', () => {
  resetChunkRecoveryState()
  const storage = memoryStorage()
  const calls = []
  const location = {
    pathname: '/org/ws',
    search: '?tab=1',
    hash: '#sec',
    reload() { calls.push(['reload']) },
    assign(url) { calls.push(['assign', url]) },
    replace(url) { calls.push(['replace', url]) },
  }
  let now = 2_000_000

  // Exact same URL including #hash uses reload() instead of same-document fragment navigation.
  assert.equal(recoverFromChunkError('/org/ws?tab=1#sec', { location, storage, now: () => now }), true)
  assert.deepEqual(calls, [['reload']])

  // Different #hash on the same pathname+search strips the hash so assign/replace triggers a real document load.
  now += CHUNK_RELOAD_WINDOW_MS
  assert.equal(recoverFromChunkError('/org/ws?tab=1#other', { location, storage, now: () => now }), true)
  assert.deepEqual(calls[1], ['assign', '/org/ws?tab=1'])

  now += CHUNK_RELOAD_WINDOW_MS
  assert.equal(recoverFromChunkError('/org/ws?tab=1#third', { replace: true, location, storage, now: () => now }), true)
  assert.deepEqual(calls[2], ['replace', '/org/ws?tab=1'])
})
